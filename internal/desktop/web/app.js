(function () {
  "use strict";

  var STATUS_TEXT = {
    "up-to-date": "Up to date",
    "updating": "Updating…",
    "waiting-for-game": "Waiting for game",
    "needs-modrinth-import": "Needs import",
    "not-installed": "Not on this PC",
    "error": "Problem"
  };
  // Statuses that the "Needs attention" filter shows.
  var ATTENTION = { "waiting-for-game": true, "needs-modrinth-import": true, "error": true, "not-installed": true };

  var LOADERS = ["fabric", "quilt", "forge", "neoforge"];
  var GROUPS = ["curseforge", "modrinth"];
  var LABEL = { curseforge: "CurseForge", modrinth: "Modrinth" };
  var APP_NAME = { curseforge: "CurseForge App", modrinth: "Modrinth App" };
  var PREF_KEYS = {
    synced: { key: "packshare.v2.synced", fields: [["sort", "synced-sort", "name"], ["launcher", "synced-launcher", "all"], ["status", "synced-status", "all"]] },
    local: { key: "packshare.v2.local", fields: [["sort", "local-sort", "played"], ["launcher", "local-launcher", "all"], ["shared", "local-shared", "all"]] }
  };
  var OPEN_KEY = "packshare.openPCs";

  var tileRows = new Map();
  var groupRows = { curseforge: new Map(), modrinth: new Map() };
  var remoteRows = new Map(); // pc_id -> one PC's group, with its per-launcher lists
  var lastState = null;
  var canPublish = false;
  var failedIcons = {};
  var openMenu = null;

  // Routes: #/packs, or #/server/<sub> for the server tabs. The server UI targets the first host.
  var SERVER_SUBS = ["overview", "worlds", "console", "players", "mods", "settings"];
  var ROUTE_KEY = "packshare.route";
  var route = { view: "packs", sub: "", query: "" };
  var needLoad = false;   // the active sub-tab has not loaded its data yet
  var playersCache = {};  // host_id -> {data} or {error}

  // ---- Small helpers

  function $(id) { return document.getElementById(id); }

  function el(tag, props, children) {
    var node = document.createElement(tag);
    if (props) {
      Object.keys(props).forEach(function (k) {
        if (k === "text") node.textContent = props[k];
        else if (k === "class") node.className = props[k];
        else node.setAttribute(k, props[k]);
      });
    }
    (children || []).forEach(function (c) { if (c) node.appendChild(c); });
    return node;
  }

  function api(path, body) {
    var opts = { method: body === undefined ? "GET" : "POST", headers: { "X-PackShare": "1" } };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    return fetch(path, opts).then(function (r) {
      return r.json().then(function (j) {
        if (!r.ok) throw new Error(j.error || ("request failed (" + r.status + ")"));
        return j;
      });
    });
  }

  var toastTimer = null;
  function toast(msg) {
    var t = $("toast");
    t.textContent = msg;
    t.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { t.classList.add("hidden"); }, 4000);
  }

  function launcherName(l) {
    return l === "modrinth" ? "Modrinth App" : l === "curseforge" ? "CurseForge App" : l;
  }

  function time(s) {
    var t = s ? Date.parse(s) : NaN;
    return isNaN(t) ? 0 : t;
  }

  function nameCmp(a, b) {
    a = String(a || "").toLowerCase();
    b = String(b || "").toLowerCase();
    return a < b ? -1 : a > b ? 1 : 0;
  }

  // ago turns a time into "3 days ago", "2 hours ago" and so on.
  function ago(s) {
    var t = time(s);
    if (!t) return "";
    var m = Math.round((Date.now() - t) / 60000);
    if (m < 1) return "just now";
    if (m < 60) return m + " min ago";
    var h = Math.round(m / 60);
    if (h < 48) return h + (h === 1 ? " hour ago" : " hours ago");
    var d = Math.round(h / 24);
    return d + (d === 1 ? " day ago" : " days ago");
  }

  function playedText(s) {
    return time(s) ? "Played " + ago(s) : "Never played";
  }

  function mods(n) {
    return n + (n === 1 ? " mod" : " mods");
  }

  function bytes(n) {
    if (!n) return "0 MB";
    if (n < 1024 * 1024 * 1024) return Math.max(1, Math.round(n / (1024 * 1024))) + " MB";
    return (n / (1024 * 1024 * 1024)).toFixed(1) + " GB";
  }

  function dateText(s) {
    var t = time(s);
    return t ? new Date(t).toLocaleDateString() : "";
  }

  function iconURL(instance) {
    return "/api/icon?instance=" + encodeURIComponent(instance);
  }

  // ---- Generated cover art: a gradient from a hash of the name, initials, and a pixel motif.

  function hash(s) {
    var h = 2166136261;
    for (var i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    // Final avalanche (murmur3 fmix32) so names differing only in the last letter get distant hues.
    h ^= h >>> 16; h = Math.imul(h, 0x85ebca6b);
    h ^= h >>> 13; h = Math.imul(h, 0xc2b2ae35);
    h ^= h >>> 16;
    return h >>> 0;
  }

  function initials(name) {
    var words = String(name || "").trim().split(/[\s\-_.]+/).filter(Boolean);
    var out = "";
    if (words.length > 1) out = words[0].charAt(0) + words[1].charAt(0);
    else if (words.length === 1) out = words[0].slice(0, 2);
    return out.toUpperCase() || "?";
  }

  // motif draws a symmetric 5x5 block pattern (a pixel-art sprite) from a seed.
  function motif(seed) {
    var ns = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(ns, "svg");
    svg.setAttribute("class", "motif");
    svg.setAttribute("viewBox", "0 0 5 5");
    svg.setAttribute("preserveAspectRatio", "xMidYMid meet");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("focusable", "false");
    function cell(x, y) {
      var r = document.createElementNS(ns, "rect");
      r.setAttribute("x", x);
      r.setAttribute("y", y);
      r.setAttribute("width", 1);
      r.setAttribute("height", 1);
      svg.appendChild(r);
    }
    var s = seed || 1;
    for (var y = 0; y < 5; y++) {
      for (var x = 0; x < 3; x++) {
        s = (Math.imul(s, 1103515245) + 12345) >>> 0;
        if ((s >>> 16) & 1) {
          cell(x, y);
          if (x < 2) cell(4 - x, y);
        }
      }
    }
    return svg;
  }

  // paintArt fills a cover with the launcher's icon when there is one, else with
  // the generated art. It does nothing when the picture is already showing.
  function paintArt(cover, name, src) {
    if (src && failedIcons[src]) src = "";
    cover.style.setProperty("--h", String(hash(name) % 360));
    var key = (src || "") + "\n" + name;
    if (cover.getAttribute("data-key") === key) return;
    cover.setAttribute("data-key", key);
    var art = el("div", { class: "art" });
    if (src) {
      var bg = el("img", { class: "art-bg", alt: "", src: src });
      var fg = el("img", { class: "art-fg", alt: "", src: src });
      var onFail = function () {
        failedIcons[src] = true;
        cover.setAttribute("data-key", "");
        paintArt(cover, name, "");
      };
      bg.addEventListener("error", onFail);
      fg.addEventListener("error", onFail);
      art.appendChild(bg);
      art.appendChild(fg);
    } else {
      art.appendChild(motif(hash(name)));
      art.appendChild(el("span", { class: "init", text: initials(name) }));
    }
    var old = cover.querySelector(":scope > .art");
    if (old) old.replaceWith(art);
    else cover.insertBefore(art, cover.firstChild);
  }

  function makeCover(extraClass) {
    return el("div", { class: "cover" + (extraClass ? " " + extraClass : "") });
  }

  // ---- Stored view settings (sort and filters). Storage can be blocked, so every access is guarded.

  function readView(section) {
    var cfg = PREF_KEYS[section];
    var saved = {};
    try {
      var raw = window.localStorage.getItem(cfg.key);
      if (raw) saved = JSON.parse(raw) || {};
    } catch (e) {
      saved = {};
    }
    cfg.fields.forEach(function (f) {
      var select = $(f[1]);
      var v = typeof saved[f[0]] === "string" ? saved[f[0]] : f[2];
      var ok = Array.prototype.some.call(select.options, function (o) { return o.value === v; });
      select.value = ok ? v : f[2];
    });
  }

  function writeView(section) {
    var cfg = PREF_KEYS[section];
    var out = {};
    cfg.fields.forEach(function (f) { out[f[0]] = $(f[1]).value; });
    try {
      window.localStorage.setItem(cfg.key, JSON.stringify(out));
    } catch (e) {
      // Storage is blocked: the choice lasts until the page closes.
    }
  }

  // Which PCs the user opened. Stored as a list of PC IDs.
  var openPCs = {};
  function readOpenPCs() {
    try {
      var list = JSON.parse(window.localStorage.getItem(OPEN_KEY) || "[]");
      if (Array.isArray(list)) list.forEach(function (id) { openPCs[id] = true; });
    } catch (e) {
      openPCs = {};
    }
  }
  function writeOpenPCs() {
    try {
      window.localStorage.setItem(OPEN_KEY, JSON.stringify(Object.keys(openPCs).filter(function (id) { return openPCs[id]; })));
    } catch (e) {
      // Blocked storage: the groups fold again on reload.
    }
  }

  function val(id) { return $(id).value; }
  function query() { return $("q").value.trim().toLowerCase(); }
  function contains(text, q) { return !q || String(text || "").toLowerCase().indexOf(q) !== -1; }

  // ---- Keep focus and caret through a re-render, so a poll never drops what the user is typing.

  function keepFocus(fn) {
    var a = document.activeElement;
    var isText = a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA") && typeof a.selectionStart === "number";
    var start = isText ? a.selectionStart : 0;
    var end = isText ? a.selectionEnd : 0;
    fn();
    if (a && a !== document.body && a !== document.activeElement && a.isConnected && typeof a.focus === "function") {
      a.focus({ preventScroll: true });
      if (isText) {
        try { a.setSelectionRange(start, end); } catch (e) { /* not a text field any more */ }
      }
    }
  }

  // reconcile keeps one persistent row per key. Rows are updated in place, and
  // moved only when the sort order changes, so buttons and focus survive a poll.
  function reconcile(container, rows, entries, make, update) {
    var keep = new Set();
    var ordered = [];
    entries.forEach(function (e) {
      keep.add(e.key);
      var row = rows.get(e.key);
      if (!row) {
        row = make(e.data);
        rows.set(e.key, row);
      }
      row.card.classList.toggle("hidden", !e.visible);
      update(row, e.data);
      ordered.push(row);
    });
    rows.forEach(function (row, key) {
      if (!keep.has(key)) {
        if (openMenu === row) closeMenu();
        row.card.remove();
        rows.delete(key);
      }
    });
    ordered.forEach(function (row, i) {
      if (container.children[i] !== row.card) container.insertBefore(row.card, container.children[i] || null);
    });
  }

  // sortEntries sorts by the chosen order. pick returns the instance record of an entry.
  function sortEntries(entries, sort, pick) {
    entries.sort(function (a, b) {
      var x = pick(a.data);
      var y = pick(b.data);
      if (sort === "played") {
        var p = time(y.last_played) - time(x.last_played);
        if (p) return p;
      }
      if (sort === "modified") {
        var d = time(y.modified) - time(x.modified);
        if (d) return d;
      }
      return nameCmp(x.name, y.name);
    });
  }

  // ---- Overflow menus on tiles: one open at a time, closed by Esc or a click elsewhere.

  function closeMenu() {
    if (!openMenu) return;
    openMenu.menu.classList.add("hidden");
    openMenu.menuBtn.setAttribute("aria-expanded", "false");
    openMenu = null;
  }

  function toggleMenu(row) {
    if (openMenu === row) { closeMenu(); return; }
    closeMenu();
    openMenu = row;
    row.menu.classList.remove("hidden");
    row.menuBtn.setAttribute("aria-expanded", "true");
    var first = row.menu.querySelector("button:not([disabled])");
    if (first) first.focus({ preventScroll: true });
  }

  document.addEventListener("click", function (e) {
    if (!openMenu) return;
    if (openMenu.card.contains(e.target)) return;
    closeMenu();
  });

  // ---- Synced pack tiles

  function buildTile() {
    var cover = makeCover();
    var lb = el("span", { class: "lbadge" });
    var st = el("span", { class: "badge over" });
    cover.appendChild(lb);
    cover.appendChild(st);
    var name = el("h3", { class: "tname" });
    var meta = el("p", { class: "tmeta" });
    var foot = el("p", { class: "tfoot" });
    var open = el("button", { type: "button", class: "tile-open" }, [
      cover,
      el("div", { class: "tbody" }, [name, meta, foot])
    ]);
    var menuBtn = el("button", {
      type: "button", class: "tmenu hidden", "aria-label": "More actions", "aria-haspopup": "true",
      "aria-expanded": "false", title: "More actions", text: "⋯"
    });
    var publishItem = el("button", { type: "button", role: "menuitem", text: "Publish new version…" });
    var showItem = el("button", { type: "button", role: "menuitem", text: "Show import file" });
    var stopItem = el("button", { type: "button", role: "menuitem", class: "danger", text: "Stop sharing…" });
    var menu = el("div", { class: "menu hidden", role: "menu" }, [publishItem, showItem, stopItem]);
    var card = el("article", { class: "tile" }, [open, menuBtn, menu]);
    var row = {
      card: card, cover: cover, lb: lb, st: st, name: name, meta: meta, foot: foot, open: open,
      menuBtn: menuBtn, menu: menu, publishItem: publishItem, showItem: showItem, stopItem: stopItem,
      detailQuery: "", artName: "", artSrc: "", local: null, packId: "", importPath: "", packName: ""
    };
    open.addEventListener("click", function () { openDetails(row.detailQuery, row.artName, row.artSrc); });
    menuBtn.addEventListener("click", function (e) {
      e.stopPropagation();
      toggleMenu(row);
    });
    publishItem.addEventListener("click", function () { closeMenu(); if (row.local) openPublish(row.local); });
    showItem.addEventListener("click", function () { closeMenu(); revealImport(row.importPath); });
    stopItem.addEventListener("click", function () { closeMenu(); confirmUnshare(row.packId, row.packName); });
    menu.addEventListener("keydown", function (e) {
      if (e.key === "Escape") { e.preventDefault(); var b = row.menuBtn; closeMenu(); b.focus(); }
    });
    return row;
  }

  function updateTile(row, p) {
    var local = null;
    if (lastState) {
      lastState.local.some(function (inst) {
        if (inst.pack_id === p.pack_id) { local = inst; return true; }
        return false;
      });
    }
    row.local = local;
    row.packId = p.pack_id;
    row.packName = p.name;
    row.importPath = p.import_path || "";
    row.detailQuery = "?pack_id=" + encodeURIComponent(p.pack_id);
    row.artName = p.name;
    row.artSrc = local && local.icon ? iconURL(local.instance) : "";
    row.card.style.setProperty("--h", String(hash(p.name) % 360));
    paintArt(row.cover, p.name, row.artSrc);

    row.lb.className = "lbadge " + p.launcher;
    row.lb.textContent = launcherName(p.launcher);
    row.st.className = "badge over s-" + p.status;
    row.st.textContent = STATUS_TEXT[p.status] || p.status;
    row.st.title = p.message || "";

    row.name.textContent = p.name;
    row.open.setAttribute("aria-label", p.name + ", " + (STATUS_TEXT[p.status] || p.status));
    row.card.title = p.note ? "What changed: " + p.note : "";
    var parts = [];
    if (p.minecraft) parts.push(p.minecraft);
    if (local && local.loader) parts.push(local.loader.charAt(0).toUpperCase() + local.loader.slice(1));
    parts.push("v" + p.version);
    row.meta.textContent = parts.join(" · ");
    if (local) {
      row.foot.textContent = playedText(local.last_played);
      row.foot.classList.toggle("here", time(local.last_played) > 0);
    } else {
      row.foot.textContent = "Shared by " + (p.published_by || "someone") + (time(p.published_at) ? " · " + ago(p.published_at) : "");
      row.foot.classList.remove("here");
    }

    var showPublish = canPublish && !!local;
    var showShow = p.status === "needs-modrinth-import" && !!row.importPath;
    var showStop = canPublish;
    row.publishItem.classList.toggle("hidden", !showPublish);
    row.showItem.classList.toggle("hidden", !showShow);
    row.stopItem.classList.toggle("hidden", !showStop);
    var any = showPublish || showShow || showStop;
    row.menuBtn.classList.toggle("hidden", !any);
    if (!any && openMenu === row) closeMenu();
  }

  function renderSynced(state) {
    var q = query();
    var sort = val("synced-sort");
    var launcherF = val("synced-launcher");
    var statusF = val("synced-status");
    var entries = state.packs.map(function (p) {
      var statusOk = statusF === "all" ||
        (statusF === "up-to-date" ? p.status === "up-to-date" : !!ATTENTION[p.status]);
      return {
        key: p.pack_id,
        data: p,
        visible: (launcherF === "all" || p.launcher === launcherF) && statusOk &&
          (contains(p.name, q) || contains(p.note, q))
      };
    });
    entries.sort(function (a, b) {
      if (sort === "published") {
        var d = time(b.data.published_at) - time(a.data.published_at);
        if (d) return d;
      }
      return nameCmp(a.data.name, b.data.name);
    });
    reconcile($("tiles"), tileRows, entries, buildTile, updateTile);

    var visible = entries.filter(function (e) { return e.visible; }).length;
    $("synced-count").textContent = String(state.packs.length);
    var msg = "";
    if (!state.packs.length) msg = state.server_ok ? "No shared packs yet. Publish a pack from below to share it with everyone." : "Cannot reach the home server right now.";
    else if (!visible) msg = "No synced packs match your search or filters.";
    var empty = $("tiles-empty");
    empty.textContent = msg;
    empty.classList.toggle("hidden", !msg);
  }

  // ---- Compact rows. A row shows a name, a meta line, a status badge and up to two actions.

  function buildRow() {
    var thumb = makeCover("thumb");
    var nameBtn = el("button", { type: "button", class: "pname" });
    var meta = el("div", { class: "meta pmeta" });
    var badge = el("span", { class: "badge" });
    var act = el("button", { type: "button", class: "secondary act" });
    var extra = el("button", { type: "button", class: "danger act hidden" });
    var pmain = el("div", { class: "pmain" }, [nameBtn, meta]);
    var actions = el("div", { class: "pactions" }, [badge, act, extra]);
    var line = el("div", { class: "prow" }, [thumb, pmain, actions]);
    var card = el("div", { class: "pitem" }, [line]);
    var row = {
      card: card, thumb: thumb, nameBtn: nameBtn, meta: meta, badge: badge, act: act, extra: extra,
      detailQuery: "", artName: "", artSrc: "", onAct: null, onExtra: null
    };
    nameBtn.addEventListener("click", function () { openDetails(row.detailQuery, row.artName, row.artSrc); });
    act.addEventListener("click", function () { if (row.onAct) row.onAct(row); });
    extra.addEventListener("click", function () { if (row.onExtra) row.onExtra(row); });
    return row;
  }

  function setActions(row, actLabel, extraLabel) {
    row.act.textContent = actLabel || "";
    row.act.classList.toggle("hidden", !actLabel);
    row.act.disabled = !!row.busy;
    row.extra.textContent = extraLabel || "";
    row.extra.classList.toggle("hidden", !extraLabel);
  }

  // ---- This PC: local packs that are not synced

  function buildLocalRow() { return buildRow(); }

  function updateLocalRow(row, inst) {
    row.inst = inst;
    row.detailQuery = "?instance=" + encodeURIComponent(inst.instance);
    row.artName = inst.name;
    row.artSrc = inst.icon ? iconURL(inst.instance) : "";
    row.nameBtn.textContent = inst.name;
    row.nameBtn.title = inst.name;
    paintArt(row.thumb, inst.name, row.artSrc);

    var parts = [];
    if (inst.minecraft) parts.push("Minecraft " + inst.minecraft);
    if (inst.loader) parts.push(inst.loader + (inst.loader_version ? " " + inst.loader_version : ""));
    parts.push(mods(inst.mods_count || 0));
    parts.push(playedText(inst.last_played));
    row.meta.textContent = parts.join(" · ");

    if (inst.previous_pack_id) {
      row.badge.className = "badge s-not-installed";
      row.badge.textContent = "No longer shared";
    } else {
      row.badge.className = "badge s-not-installed";
      row.badge.textContent = "Not shared";
    }

    row.onAct = function (r) { openPublish(r.inst); };
    row.onExtra = function (r) { confirmUnshare(r.inst.pack_id, r.inst.name); };
    var stop = !!inst.pack_id && canPublish;
    setActions(row, canPublish ? "Publish" : "", stop ? "Stop sharing…" : "");
  }

  function renderLocal(state) {
    var q = query();
    var sort = val("local-sort");
    var launcherF = val("local-launcher");
    var sharedF = val("local-shared");
    var installed = {};
    (state.launchers || []).forEach(function (l) { installed[l.launcher] = l.installed; });
    var synced = {};
    state.packs.forEach(function (p) { synced[p.pack_id] = true; });

    GROUPS.forEach(function (g) {
      var section = $("group-" + g);
      // Synced packs live in the tiles above, so only the rest are listed here.
      var insts = state.local.filter(function (inst) {
        return inst.launcher === g && !(inst.pack_id && synced[inst.pack_id]);
      });
      var entries = insts.map(function (inst) {
        return {
          key: inst.instance,
          data: inst,
          visible: contains(inst.name, q) && (sharedF === "all" || (sharedF === "shared") === !!inst.pack_id)
        };
      });
      sortEntries(entries, sort, function (d) { return d; });
      reconcile(section.querySelector("[data-rows]"), groupRows[g], entries, buildLocalRow, updateLocalRow);

      section.classList.toggle("hidden", launcherF !== "all" && launcherF !== g);
      section.querySelector("[data-count]").textContent = String(insts.length);
      var visible = entries.filter(function (e) { return e.visible; }).length;
      var msg = "";
      if (installed[g] === false) msg = APP_NAME[g] + " is not installed on this PC.";
      else if (!insts.length) msg = "No " + LABEL[g] + " packs to show here.";
      else if (!visible) msg = "No packs match your search or filters.";
      var empty = section.querySelector("[data-empty]");
      empty.textContent = msg;
      empty.classList.toggle("hidden", !msg);
    });

    $("publish-help").textContent = canPublish
      ? "Publish a pack to share it with everyone, or share one from another PC."
      : "Publishing is off on this PC. Add a publish_token to the Pack Share config file to share packs from here.";
  }

  // ---- Packs on other PCs, one collapsible group per PC

  // latestRequest returns the newest request for one PC's instance (the list is newest first).
  function latestRequest(requests, pcId, instance) {
    var found = null;
    (requests || []).some(function (r) {
      if (r.pc_id === pcId && r.instance === instance) found = r;
      return !!found;
    });
    return found;
  }

  function remoteStatusText(req, pcName) {
    if (!req) return "";
    switch (req.status) {
      case "pending": return "Waiting for " + pcName + "…";
      case "publishing": return "Sharing…";
      case "failed": return "Failed";
      default: return "";
    }
  }

  function buildRemoteRow() { return buildRow(); }

  function updateRemoteRow(row, data) {
    var pc = data.pc;
    var inst = data.inst;
    row.pcId = pc.pc_id;
    row.inst = inst;
    row.pcName = pc.name;
    row.detailQuery = "?pc_id=" + encodeURIComponent(pc.pc_id) + "&instance=" + encodeURIComponent(inst.instance);
    row.artName = inst.name;
    row.artSrc = "";
    row.nameBtn.textContent = inst.name;
    row.nameBtn.title = inst.name;
    paintArt(row.thumb, inst.name, "");

    var parts = [];
    if (inst.minecraft) parts.push("Minecraft " + inst.minecraft);
    if (inst.loader) parts.push(inst.loader + (inst.loader_version ? " " + inst.loader_version : ""));
    parts.push(mods(inst.mods_count || 0));
    parts.push(playedText(inst.last_played));

    var req = latestRequest(data.requests, pc.pc_id, inst.instance);
    var active = !!req && (req.status === "pending" || req.status === "publishing");
    var status = remoteStatusText(req, pc.name);
    if (req && req.status === "failed") parts.push(req.message || "Sharing failed. Try again.");
    var canShare = canPublish && !inst.shared;
    if (!pc.online && canShare) parts.push(pc.name + " is off. It will share this next time it's on.");
    row.meta.textContent = parts.join(" · ");

    if (inst.shared) {
      row.badge.className = "badge s-up-to-date";
      row.badge.textContent = "Shared v" + inst.published_version;
    } else if (active) {
      row.badge.className = "badge s-busy";
      row.badge.textContent = status;
    } else if (req && req.status === "failed") {
      row.badge.className = "badge s-failed";
      row.badge.textContent = "Failed";
    } else {
      row.badge.className = "badge s-not-installed";
      row.badge.textContent = "Not shared";
    }
    row.onAct = function (r) { openShare(pc, r.inst); };
    row.onExtra = null;
    setActions(row, canShare ? "Share" : "", "");
    row.act.disabled = !!row.busy || active;
  }

  function buildPC() {
    var chev = el("span", { class: "chev", "aria-hidden": "true", text: "▸" });
    var dot = el("span", { class: "dot" });
    var name = el("span", { class: "pc-name" });
    var seen = el("span", { class: "meta" });
    var count = el("span", { class: "count" });
    var head = el("button", { type: "button", class: "pc-head", "aria-expanded": "false" }, [chev, dot, name, seen, count]);
    var body = el("div", { class: "pc-body hidden" });
    var subs = {};
    GROUPS.forEach(function (g) {
      var subCount = el("span", { class: "count", text: "0" });
      var empty = el("p", { class: "empty hidden" });
      var list = el("div", { class: "list" });
      var wrap = el("div", { class: "remote-sub" }, [
        el("h4", null, [el("span", { class: "lbadge " + g + " small", text: LABEL[g] }), subCount]),
        empty,
        list
      ]);
      subs[g] = { wrap: wrap, count: subCount, empty: empty, list: list, rows: new Map() };
      body.appendChild(wrap);
    });
    head.addEventListener("click", function () {
      var id = card.getAttribute("data-pc");
      openPCs[id] = !openPCs[id];
      writeOpenPCs();
      render();
    });
    var card = el("section", { class: "pc-group" }, [head, body]);
    return { card: card, head: head, chev: chev, dot: dot, name: name, seen: seen, count: count, body: body, subs: subs };
  }

  function updatePCRow(row, pc, state, q, launcherF, sort) {
    row.card.setAttribute("data-pc", pc.pc_id);
    row.name.textContent = pc.name;
    row.dot.className = "dot" + (pc.online ? "" : " off");
    row.dot.setAttribute("title", pc.online ? "Online" : "Offline");
    row.dot.setAttribute("aria-label", pc.online ? "Online" : "Offline");
    row.seen.textContent = "· last seen " + (time(pc.last_seen) ? ago(pc.last_seen) : "some time ago");
    var shared = pc.instances.filter(function (i) { return i.shared; }).length;
    row.count.textContent = pc.instances.length + (pc.instances.length === 1 ? " pack" : " packs") + " · " + shared + " shared";

    var matches = 0;
    GROUPS.forEach(function (g) {
      var sub = row.subs[g];
      var insts = pc.instances.filter(function (i) { return i.launcher === g; });
      var entries = insts.map(function (inst) {
        var visible = contains(inst.name, q) && (launcherF === "all" || launcherF === g);
        if (visible) matches++;
        return { key: inst.instance, data: { pc: pc, inst: inst, requests: state.requests }, visible: visible };
      });
      sortEntries(entries, sort, function (d) { return d.inst; });
      reconcile(sub.list, sub.rows, entries, buildRemoteRow, updateRemoteRow);

      sub.wrap.classList.toggle("hidden", launcherF !== "all" && launcherF !== g);
      sub.count.textContent = String(insts.length);
      var visibleCount = entries.filter(function (e) { return e.visible; }).length;
      var msg = "";
      if (!insts.length) msg = pc.name + " has no " + LABEL[g] + " packs.";
      else if (!visibleCount) msg = "No packs match your search or filters.";
      sub.empty.textContent = msg;
      sub.empty.classList.toggle("hidden", !msg);
    });

    // Searching opens the groups that have a match; otherwise the user's choice stands.
    var open = !!openPCs[pc.pc_id] || (q !== "" && matches > 0);
    row.body.classList.toggle("hidden", !open);
    row.head.setAttribute("aria-expanded", open ? "true" : "false");
  }

  function renderRemote(state) {
    var q = query();
    var launcherF = val("local-launcher");
    var sort = val("local-sort");
    var pcs = state.pcs || [];
    var entries = pcs.map(function (pc) { return { key: pc.pc_id, data: pc, visible: true }; });
    entries.sort(function (a, b) { return nameCmp(a.data.name, b.data.name); });
    reconcile($("remote-pcs"), remoteRows, entries, buildPC, function (row, pc) {
      updatePCRow(row, pc, state, q, launcherF, sort);
    });

    var msg = "";
    if (!state.server_ok) msg = "Cannot reach the home server, so other PCs cannot be shown right now.";
    else if (!pcs.length) msg = "No other PCs have reported yet. A PC shows up here once it has a publish token and has run Pack Share.";
    var empty = $("remote-empty");
    empty.textContent = msg;
    empty.classList.toggle("hidden", !msg);
  }

  // ---- Sheet: one dialog for publishing, sharing from another PC, and confirming a stop.

  var sheet = $("sheet");
  var sheetCtx = null;

  function openSheet(ctx) {
    sheetCtx = ctx;
    $("sheet-title").textContent = ctx.title;
    $("sheet-lead").textContent = ctx.lead || "";
    $("sheet-lead").classList.toggle("hidden", !ctx.lead);
    var fields = $("sheet-fields");
    fields.replaceChildren.apply(fields, ctx.fields || []);
    fields.classList.toggle("two", !!ctx.two);
    var err = $("sheet-error");
    err.textContent = "";
    err.classList.add("hidden");
    var ok = $("sheet-ok");
    ok.textContent = ctx.ok;
    ok.className = ctx.danger ? "danger" : "";
    ok.disabled = false;
    if (!sheet.open) sheet.showModal();
    var first = fields.querySelector("input, select");
    (first || ok).focus();
  }

  function closeSheet() {
    if (sheet.open) sheet.close();
  }

  function sheetError(msg) {
    var err = $("sheet-error");
    err.textContent = msg;
    err.classList.remove("hidden");
  }

  function sheetBusy(busy, label) {
    var ok = $("sheet-ok");
    ok.disabled = busy;
    if (label) ok.textContent = label;
    if (sheetCtx) sheetCtx.busy = busy;
  }

  sheet.addEventListener("close", function () {
    sheetCtx = null;
    $("sheet-fields").replaceChildren();
  });
  $("sheet-cancel").addEventListener("click", closeSheet);
  $("sheet-form").addEventListener("submit", function (e) {
    e.preventDefault();
    if (sheetCtx && !sheetCtx.busy && sheetCtx.onOk) sheetCtx.onOk(sheetCtx);
  });

  // ---- Confirm dialog: the one in-app question box, in place of window.confirm.
  // confirmDialog({title, body, ok, danger}) resolves true for OK, and false for Cancel, Escape or close.

  var confirmEl = $("confirm");
  var confirmResolve = null;

  function finishConfirm(result) {
    var done = confirmResolve;
    confirmResolve = null;
    if (confirmEl.open) confirmEl.close();
    if (done) done(result);
  }

  function confirmDialog(opts) {
    if (confirmResolve) finishConfirm(false);
    $("confirm-title").textContent = opts.title || "Are you sure?";
    var body = $("confirm-body");
    body.textContent = opts.body || "";
    body.classList.toggle("hidden", !opts.body);
    var ok = $("confirm-ok");
    ok.textContent = opts.ok || "OK";
    ok.className = opts.danger ? "danger" : "";
    return new Promise(function (resolve) {
      confirmResolve = resolve;
      confirmEl.showModal();
      ok.focus();
    });
  }

  confirmEl.addEventListener("cancel", function (e) { e.preventDefault(); finishConfirm(false); });
  // A close that did not come from a button (for example, the browser closing it) counts as Cancel.
  // The check on open keeps a close that is still pending from an earlier dialog from answering a newer one.
  confirmEl.addEventListener("close", function () { if (confirmResolve && !confirmEl.open) finishConfirm(false); });
  $("confirm-cancel").addEventListener("click", function () { finishConfirm(false); });
  $("confirm-form").addEventListener("submit", function (e) { e.preventDefault(); finishConfirm(true); });

  function noteField(placeholder) {
    var input = el("input", { type: "text", maxlength: "300", placeholder: placeholder, "aria-label": "What changed" });
    return { input: input, node: el("label", { class: "field" }, [el("span", { text: "What changed?" }), input]) };
  }

  function openPublish(inst) {
    if (!canPublish) return;
    var needsVersions = inst.launcher === "modrinth" && !inst.minecraft;
    var note = noteField("For example: added Create");
    var mcInput = el("input", { type: "text", placeholder: "1.21.1", "aria-label": "Minecraft version" });
    var loaderSel = el("select", { "aria-label": "Loader" }, LOADERS.map(function (l) { return el("option", { value: l, text: l }); }));
    var loaderVer = el("input", { type: "text", placeholder: "0.16.9", "aria-label": "Loader version" });
    if (inst.loader && LOADERS.indexOf(inst.loader) !== -1) loaderSel.value = inst.loader;
    var extra = [];
    if (needsVersions) {
      extra = [
        el("label", { class: "field" }, [el("span", { text: "Minecraft version" }), mcInput]),
        el("label", { class: "field" }, [el("span", { text: "Loader" }), loaderSel]),
        el("label", { class: "field" }, [el("span", { text: "Loader version" }), loaderVer])
      ];
    }
    openSheet({
      title: "Publish " + inst.name,
      lead: needsVersions
        ? "This Modrinth pack does not say which Minecraft version it uses. Type it in once."
        : "Everyone with this pack gets the new version by themselves when Minecraft is closed.",
      fields: [note.node].concat(extra),
      two: false,
      ok: "Publish",
      onOk: function (ctx) {
        var body = { instance: inst.instance, note: note.input.value.trim() };
        if (needsVersions) {
          body.minecraft = mcInput.value.trim();
          body.loader = loaderSel.value;
          body.loader_version = loaderVer.value.trim();
          if (!body.minecraft) { sheetError("Type the Minecraft version first, for example 1.21.1."); return; }
        }
        sheetBusy(true, "Publishing…");
        api("/api/publish", body).then(function (res) {
          closeSheet();
          toast("Published " + res.name + " as version " + res.version + ".");
          refresh();
        }).catch(function (e) {
          sheetError(e.message);
        }).finally(function () {
          sheetBusy(false, "Publish");
        });
      }
    });
    note.input.focus();
  }

  function openShare(pc, inst) {
    if (!canPublish) return;
    var note = noteField("For example: added Create");
    openSheet({
      title: "Share " + inst.name,
      lead: pc.name + " publishes it for everyone the next time it is on, and everyone gets the update by themselves.",
      fields: [note.node],
      ok: "Share",
      onOk: function (ctx) {
        sheetBusy(true, "Sending…");
        api("/api/request-publish", { pc_id: pc.pc_id, instance: inst.instance, note: note.input.value.trim() }).then(function () {
          closeSheet();
          toast("Asked " + pc.name + " to share " + inst.name + ".");
          refresh();
        }).catch(function (e) {
          sheetError(e.message);
        }).finally(function () {
          sheetBusy(false, "Share");
        });
      }
    });
  }

  function confirmUnshare(packId, name) {
    if (!canPublish || !packId) return;
    openSheet({
      title: "Stop sharing " + name + "?",
      lead: "Other PCs keep their copy but stop getting updates. Your copy stays on this PC.",
      fields: [],
      ok: "Stop sharing",
      danger: true,
      onOk: function () {
        sheetBusy(true, "Stopping…");
        api("/api/unshare", { pack_id: packId }).then(function () {
          closeSheet();
          toast("Stopped sharing " + name + ". Your copy stays on this PC.");
          setTimeout(refresh, 1500);
        }).catch(function (e) {
          sheetError(e.message);
        }).finally(function () {
          sheetBusy(false, "Stop sharing");
        });
      }
    });
  }

  function revealImport(path) {
    if (!path) return;
    api("/api/reveal", { path: path }).catch(function (e) { toast(e.message); });
  }

  // ---- Pack page: one pack at #/pack?<query>. It replaces the old details drawer. The page loads once
  // when it opens and is not rebuilt by the 5-second state poll, so an open editor or a half-typed
  // comment survives. A successful write updates only the part it changed.

  var packArt = { name: "", src: "" };  // the cover of the row that was clicked, used until the details arrive
  var packFromApp = false;              // a pack was opened from a list in this session, so Back can use history
  var packSeq = 0;                      // bumps on each open and when the route leaves, so late responses are ignored

  // openDetails opens a pack's page. q is the query string /api/details takes.
  function openDetails(q, name, src) {
    if (!q) return;
    packArt = { name: name || "", src: src || "" };
    packFromApp = true;
    window.location.hash = "#/pack" + q;
  }

  function openPackPage(query) {
    var seq = ++packSeq;
    var art = packArt;
    packArt = { name: "", src: "" };
    $("pack-page").replaceChildren(el("p", { class: "loading", text: "Loading…" }));
    api("/api/details" + query).then(function (d) {
      if (seq !== packSeq) return;
      if (!d.pack_id) {
        renderPackPage(seq, d, art, null, "");
        return;
      }
      api("/api/pack-page?pack_id=" + encodeURIComponent(d.pack_id)).then(function (pp) {
        if (seq === packSeq) renderPackPage(seq, d, art, pp, "");
      }, function (e) {
        // The details still show; the community sections are left out with a note.
        if (seq === packSeq) renderPackPage(seq, d, art, null, e.message);
      });
    }).catch(function (e) {
      if (seq !== packSeq) return;
      $("pack-page").replaceChildren(el("div", { class: "note-box bad", text: "Could not load this pack: " + e.message }));
    });
  }

  // renderPackPage builds the whole page. pp is null for a pack that is not shared, or when
  // /api/pack-page failed (ppErr says why).
  function renderPackPage(seq, d, art, pp, ppErr) {
    var name = d.name || art.name;
    var src = art.src;
    if (!src && d.pack_id) {
      // A shared pack shows the icon of this PC's copy.
      var mine = lastState && lastState.local.filter(function (i) { return i.pack_id === d.pack_id && i.icon; })[0];
      if (mine) src = iconURL(mine.instance);
    }
    var cover = makeCover("hero-art");
    paintArt(cover, name, src);
    var sub = [d.minecraft ? "Minecraft " + d.minecraft : "", d.loader ? d.loader + (d.loader_version ? " " + d.loader_version : "") : ""].filter(Boolean).join(" · ");
    var hero = el("div", { class: "hero" }, [
      cover,
      el("div", { class: "hero-text" }, [
        el("div", { class: "hero-name", text: name }),
        el("span", { class: "lbadge " + (d.launcher || "plain"), text: launcherName(d.launcher) }),
        sub ? el("div", { class: "hero-sub", text: sub }) : null
      ])
    ]);

    var shared = !!d.pack_id;
    var page = el("div", { class: "pack-page" }, [hero]);
    if (!shared) page.appendChild(el("div", { class: "note-box", text: "Share this pack to add a description, changelog and comments." }));
    if (shared && ppErr) page.appendChild(el("div", { class: "note-box bad", text: "Could not load the description, changelog and comments: " + ppErr }));
    if (d.error) page.appendChild(el("div", { class: "note-box bad", text: d.error }));

    var main = [];
    if (pp) {
      var community = pp.community || {};
      var ctx = {
        seq: seq, packId: d.pack_id, author: pp.author || "",
        desc: community.description || { text: "", by: "", at: null },
        comments: community.comments || []
      };
      main.push(descriptionCard(ctx));
    }
    if (shared) main.push(changelogCard(pp && pp.changelog ? pp.changelog : [], d.versions || []));
    if (pp) main.push(commentsCard(ctx));

    var side = [factsSection(d)];
    if (d.on_pcs && d.on_pcs.length) side.push(onPCsSection(d.on_pcs));
    side.push(modsSection(d));

    var cols = el("div", { class: "pack-cols" + (main.length ? "" : " solo") });
    if (main.length) cols.appendChild(el("div", { class: "pack-main" }, main));
    cols.appendChild(el("div", { class: "pack-side" }, side));
    page.appendChild(cols);
    $("pack-page").replaceChildren(page);
  }

  function factsSection(d) {
    var status = d.status && STATUS_TEXT[d.status] ? STATUS_TEXT[d.status] : "";
    var lastPlayed = time(d.last_played)
      ? ago(d.last_played) + " (" + new Date(time(d.last_played)).toLocaleString() + ")"
      : "Never played";
    var memory = d.memory_mb ? (d.memory_mb >= 1024 ? (d.memory_mb / 1024).toFixed(1) + " GB" : d.memory_mb + " MB") : "";
    var rows = [
      ["Launcher", launcherName(d.launcher)],
      ["Minecraft", d.minecraft || ""],
      ["Loader", d.loader ? d.loader + (d.loader_version ? " " + d.loader_version : "") : ""],
      ["Where", d.where || ""],
      ["Status", status],
      ["Installed", d.installed_version ? "v" + d.installed_version : ""],
      ["Latest", d.published_version ? "v" + d.published_version : ""],
      ["Last played", lastPlayed],
      ["Created", dateText(d.created)],
      ["Worlds", String(d.worlds || 0)],
      ["Size", d.size_bytes ? bytes(d.size_bytes) : ""],
      ["Memory", memory]
    ];
    var flat = [];
    rows.forEach(function (r) {
      if (r[1]) flat.push(el("dt", { text: r[0] }), el("dd", { text: r[1] }));
    });
    return el("dl", { class: "facts pk-facts" }, flat);
  }

  function onPCsSection(pcs) {
    return el("div", { class: "pcard pk-pcs" }, [
      el("h3", { text: "On these PCs" }),
      el("ul", { class: "dlist" }, pcs.map(function (p) {
        var state = !p.unknown_version && p.out_of_date ? "Out of date" : p.unknown_version ? "Version unknown" : "Up to date";
        var line = el("div", null, [
          el("strong", { text: p.name + (p.this_pc ? " (this PC)" : "") }),
          el("span", { class: "tag", text: "v" + (p.version || "?") }),
          el("span", { class: "tag " + (p.out_of_date ? "bad-text" : ""), text: state }),
          p.online ? null : el("span", { class: "tag", text: "off" })
        ]);
        return el("li", null, [line]);
      }))
    ]);
  }

  // shortDate is "Dec 12", with the year when it is not this year.
  function shortDate(s) {
    var t = time(s);
    if (!t) return "";
    var d = new Date(t);
    var opts = { month: "short", day: "numeric" };
    if (d.getFullYear() !== new Date().getFullYear()) opts.year = "numeric";
    return d.toLocaleDateString(undefined, opts);
  }

  // descriptionCard shows the description, with an editor that saves to the server.
  function descriptionCard(ctx) {
    var body = el("div", { class: "pk-body" });
    var edit = el("button", { type: "button", class: "secondary act", text: "Edit" });
    var card = el("section", { class: "pcard pk-desc", "aria-labelledby": "pk-desc-title" }, [
      el("div", { class: "pcard-head" }, [el("h3", { id: "pk-desc-title", text: "Description" }), edit]),
      body
    ]);

    function showText() {
      var desc = ctx.desc || {};
      var nodes = [el("p", { class: desc.text ? "pdesc" : "pdesc empty", text: desc.text || "No description yet." })];
      if (desc.at) nodes.push(el("div", { class: "meta", text: "Edited " + ago(desc.at) + (desc.by ? " by " + desc.by : "") }));
      body.replaceChildren.apply(body, nodes);
      edit.classList.remove("hidden");
    }

    function showEditor() {
      var area = el("textarea", { rows: "6", maxlength: "4000", "aria-label": "Description" });
      area.value = (ctx.desc && ctx.desc.text) || "";
      var cancel = el("button", { type: "button", class: "ghost", text: "Cancel" });
      var save = el("button", { type: "button", text: "Save" });
      cancel.addEventListener("click", showText);
      save.addEventListener("click", function () {
        save.disabled = true;
        save.textContent = "Saving…";
        api("/api/pack-description", { pack_id: ctx.packId, text: area.value.trim() }).then(function (desc) {
          if (ctx.seq !== packSeq) return;
          ctx.desc = desc;
          showText();
        }, function (e) {
          if (ctx.seq !== packSeq) return;
          save.disabled = false;
          save.textContent = "Save";
          toast(e.message);
        });
      });
      edit.classList.add("hidden");
      body.replaceChildren(area, el("div", { class: "pform-actions" }, [cancel, save]));
      area.focus();
    }

    edit.addEventListener("click", showEditor);
    showText();
    return card;
  }

  // changelogCard lists the versions, newest first. Without a changelog it falls back to the version list.
  function changelogCard(entries, versions) {
    var body;
    if (entries.length) {
      body = el("ol", { class: "pk-log" }, entries.map(logEntry));
    } else if (versions.length) {
      body = el("ul", { class: "dlist" }, versions.map(function (v) {
        var who = [dateText(v.published_at), v.published_by ? "by " + v.published_by : "", v.files + (v.files === 1 ? " file" : " files")].filter(Boolean).join(" · ");
        return el("li", null, [
          el("div", null, [el("strong", { text: "v" + v.version }), el("span", { class: "meta", text: "  " + who })]),
          v.note ? el("div", { class: "sub", text: v.note }) : null
        ]);
      }));
    } else {
      body = el("p", { class: "meta", text: "No versions yet." });
    }
    return el("section", { class: "pcard pk-changelog", "aria-labelledby": "pk-log-title" }, [
      el("h3", { id: "pk-log-title", text: "Changelog" }),
      body
    ]);
  }

  function logEntry(e) {
    var head = ["v" + e.version, shortDate(e.published_at), e.published_by ? "by " + e.published_by : ""].filter(Boolean).join(" · ");
    var nodes = [el("div", { class: "pk-log-head" }, [el("strong", { text: head })])];
    if (e.note) nodes.push(el("div", { class: "sub", text: e.note }));
    if (e.initial) {
      nodes.push(el("div", { class: "meta", text: "First version, " + plural(e.total_files || 0, "file") }));
      return el("li", null, nodes);
    }
    var added = (e.added || []).map(function (a) { return [a.name, a.version].filter(Boolean).join(" "); });
    var removed = (e.removed || []).map(function (a) { return [a.name, a.version].filter(Boolean).join(" "); });
    var updated = (e.updated || []).map(function (u) { return u.name + " " + u.from + " → " + u.to; });
    nodes.push(changeList("Added", added, "add"), changeList("Removed", removed, "rem"), changeList("Updated", updated, ""));
    if (e.other_changed) nodes.push(el("div", { class: "meta", text: plural(e.other_changed, "config file") + " changed" }));
    if (!added.length && !removed.length && !updated.length && !e.other_changed) nodes.push(el("div", { class: "meta", text: "No mod changes." }));
    return el("li", null, nodes);
  }

  // changeList shows up to 8 items, and the rest behind a "Show more" toggle.
  function changeList(title, items, cls) {
    if (!items.length) return null;
    var lis = items.map(function (t) { return el("li", { text: t }); });
    var nodes = [el("h4", { class: cls, text: title + " (" + items.length + ")" }), el("ul", { class: "pk-changes" }, lis.slice(0, 8))];
    if (lis.length > 8) {
      nodes.push(el("details", { class: "pk-more" }, [
        el("summary", { text: "Show " + (lis.length - 8) + " more" }),
        el("ul", { class: "pk-changes" }, lis.slice(8))
      ]));
    }
    return el("div", { class: "pk-change" }, nodes);
  }

  function plural(n, word) {
    return n + " " + word + (n === 1 ? "" : "s");
  }

  // commentsCard lists the comments and has a composer. Only the list is rebuilt when comments change,
  // so the composer keeps what was typed.
  function commentsCard(ctx) {
    var list = el("ul", { class: "pk-comments-list" });
    var count = el("span", { class: "pk-count" });
    var empty = el("p", { class: "meta", text: "No comments yet." });
    ctx.list = list;
    ctx.count = count;
    ctx.empty = empty;

    var area = el("textarea", { rows: "3", maxlength: "1000", "aria-label": "Your comment", placeholder: "Write a comment" });
    var post = el("button", { type: "button", text: "Post comment" });
    post.addEventListener("click", function () {
      var text = area.value.trim();
      if (!text) {
        area.focus();
        return;
      }
      post.disabled = true;
      api("/api/pack-comment", { pack_id: ctx.packId, text: text }).then(function (c) {
        if (ctx.seq !== packSeq) return;
        ctx.comments.push(c);
        if (area.value.trim() === text) area.value = "";
        post.disabled = false;
        paintComments(ctx);
      }, function (e) {
        if (ctx.seq !== packSeq) return;
        post.disabled = false;
        toast(e.message);
      });
    });

    paintComments(ctx);
    return el("section", { class: "pcard pk-comments", "aria-labelledby": "pk-comments-title" }, [
      el("div", { class: "pcard-head" }, [el("h3", { id: "pk-comments-title", text: "Comments" }), count]),
      list,
      empty,
      el("div", { class: "pcomposer" }, [area, el("div", { class: "pform-actions" }, [post])])
    ]);
  }

  function paintComments(ctx) {
    var items = ctx.comments.map(function (c) {
      var kids = [
        el("div", { class: "pk-chead" }, [el("strong", { text: c.author || "Someone" }), el("span", { class: "meta", text: ago(c.at) })]),
        el("div", { class: "pk-ctext", text: c.text })
      ];
      // Only this PC's own comments can be deleted.
      if (ctx.author && c.author === ctx.author) {
        var del = el("button", { type: "button", class: "danger act pk-cdel", text: "Delete", "aria-label": "Delete this comment" });
        del.addEventListener("click", function () { deleteComment(ctx, c); });
        kids.push(del);
      }
      return el("li", { class: "pk-comment" }, kids);
    });
    ctx.list.replaceChildren.apply(ctx.list, items);
    ctx.empty.classList.toggle("hidden", items.length > 0);
    ctx.count.textContent = items.length ? String(items.length) : "";
  }

  function deleteComment(ctx, c) {
    confirmDialog({ title: "Delete this comment?", body: "It is removed for everyone.", ok: "Delete", danger: true }).then(function (ok) {
      if (!ok || ctx.seq !== packSeq) return;
      api("/api/pack-comment-delete", { pack_id: ctx.packId, id: c.id }).then(function () {
        if (ctx.seq !== packSeq) return;
        ctx.comments = ctx.comments.filter(function (x) { return x.id !== c.id; });
        paintComments(ctx);
      }, function (e) {
        if (ctx.seq === packSeq) toast(e.message);
      });
    });
  }

  // modsSection builds the mod list: a search box, and mods, resource packs and shader packs
  // in their own groups.
  function modsSection(d) {
    var list = d.mods || [];
    var modList = list.filter(function (m) { return m.kind === "mod"; });
    var packs = list.filter(function (m) { return m.kind === "resourcepack"; });
    var shaders = list.filter(function (m) { return m.kind === "shaderpack"; });
    var disabled = modList.filter(function (m) { return m.disabled; }).length;

    var search = el("input", { type: "search", class: "mod-search", placeholder: "Search mods", "aria-label": "Search mods" });
    var headText = "Mods (" + modList.length + ")" + (disabled ? ", " + disabled + " disabled" : "");
    var groups = el("div", null);
    var note = null;
    if (d.mods_note) note = el("div", { class: "note-box", text: d.mods_note });
    if (d.mods_source === "none") note = el("div", { class: "note-box", text: d.mods_note || "No mod list yet." });
    var sec = el("div", { class: "pcard pk-mods" }, [el("h3", { text: headText }), note, search, groups]);

    function itemsFor(entries, q) {
      return entries.filter(function (m) {
        return contains(m.name, q) || contains(m.file, q) || contains(m.version, q);
      }).sort(function (a, b) { return nameCmp(a.name, b.name); }).map(function (m) {
        var subText = [m.version ? "v" + m.version : "", m.file].filter(Boolean).join(" · ");
        return el("li", null, [
          el("div", null, [el("strong", { text: m.name }), m.disabled ? el("span", { class: "tag", text: "disabled" }) : null]),
          el("div", { class: "sub", text: subText })
        ]);
      });
    }

    function paint() {
      var q = search.value.trim().toLowerCase();
      var parts = [];
      var items = itemsFor(modList, q);
      var first = el("ul", { class: "dlist" }, items);
      if (!items.length && (modList.length || q)) first.replaceChildren(el("li", { class: "meta", text: q ? "No mods match." : "No mods." }));
      parts.push(first);
      if (packs.length) {
        parts.push(el("details", { class: "dsec", open: "" }, [
          el("summary", { text: "Resource packs (" + packs.length + ")" }),
          el("ul", { class: "dlist" }, itemsFor(packs, q))
        ]));
      }
      if (shaders.length) {
        parts.push(el("details", { class: "dsec" }, [
          el("summary", { text: "Shader packs (" + shaders.length + ")" }),
          el("ul", { class: "dlist" }, itemsFor(shaders, q))
        ]));
      }
      groups.replaceChildren.apply(groups, parts);
    }
    search.addEventListener("input", paint);
    paint();
    return sec;
  }

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
      if (openMenu) closeMenu();
      return;
    }
    if (e.key === "/" && !e.ctrlKey && !e.metaKey && !e.altKey) {
      var a = document.activeElement;
      var typing = a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA" || a.tagName === "SELECT" || a.isContentEditable);
      if (!typing && !sheet.open && !confirmEl.open && route.view === "packs") {
        e.preventDefault();
        $("q").focus();
      }
    }
  });

  // Back goes back in history when the pack was opened from a list here; otherwise it goes to the Packs list.
  $("pack-back").addEventListener("click", function (e) {
    if (!packFromApp) return;
    e.preventDefault();
    packFromApp = false;
    history.back();
  });

  // ---- Page

  function renderBanner(state) {
    var b = $("banner");
    if (state.error) {
      b.textContent = state.error + ". Shared packs will show up again when it is back.";
      b.classList.remove("hidden");
    } else {
      b.classList.add("hidden");
    }
    var conn = $("conn");
    var text, cls, title;
    if (!state.server_ok) {
      text = "Offline"; cls = "bad"; title = "The home server is not reachable";
    } else if (state.on_fallback) {
      text = "Backup server"; cls = "warn"; title = "Connected through the backup route";
    } else {
      text = "Connected"; cls = "ok"; title = "Connected to the home server";
    }
    conn.textContent = text;
    conn.className = "conn " + cls;
    conn.title = title;
  }

  // ---- Overview: recent activity, from the host's event log (newest first, up to 20 rows).

  var activitySig = "";
  var activityWhen = [];   // the time element of each row, so "3 min ago" stays current without a rebuild

  function eventClass(kind) {
    return String(kind || "").replace(/[^a-z-]/g, "") || "other";
  }

  function renderActivity(state) {
    var host = primaryHost(state);
    var events = ((host && host.events) || []).slice(0, 20);
    var list = $("activity-list");
    // Rebuild only when the events change, so the 5-second refresh does not flicker the list.
    var sig = JSON.stringify(events);
    if (sig !== activitySig) {
      activitySig = sig;
      list.textContent = "";
      activityWhen = events.map(function (ev) {
        var when = el("time", { class: "ev-when", datetime: ev.at || "" });
        if (time(ev.at)) when.title = new Date(time(ev.at)).toLocaleString();
        list.appendChild(el("li", { class: "event" }, [
          el("span", { class: "ev-dot ev-" + eventClass(ev.kind), "aria-hidden": "true" }),
          el("span", { class: "ev-text", text: ev.text || "" }),
          when
        ]));
        return when;
      });
    }
    activityWhen.forEach(function (when, i) { when.textContent = ago(events[i].at); });
    $("activity-empty").classList.toggle("hidden", events.length > 0);
  }

  // ---- Activity tab: one log of who did what, from the pack store and every Minecraft host.

  var ACT_FILTER_KEY = "packshare.activityFilter";
  var ACT_FILTERS = ["all", "packs", "server", "players"];
  var ACT_PACK_KINDS = { published: true, unshared: true, synced: true, described: true, commented: true };
  var ACT_PLAYER_KINDS = { joined: true, left: true };
  var actFilter = "all";
  var actSig = "";
  var actRows = new Map();   // key -> one row's nodes, kept across rebuilds so expanded rows and focus survive
  var actOpen = {};          // key -> true when that row's mod list is expanded

  function readActFilter() {
    try {
      var v = window.localStorage.getItem(ACT_FILTER_KEY);
      if (ACT_FILTERS.indexOf(v) !== -1) actFilter = v;
    } catch (e) {
      // Blocked storage: the filter resets on reload.
    }
    paintActFilter();
  }

  function writeActFilter() {
    try {
      window.localStorage.setItem(ACT_FILTER_KEY, actFilter);
    } catch (e) {
      // Blocked storage: the filter resets on reload.
    }
  }

  function paintActFilter() {
    Array.prototype.forEach.call(document.querySelectorAll("#act-filter [data-filter]"), function (b) {
      b.setAttribute("aria-pressed", b.dataset.filter === actFilter ? "true" : "false");
    });
  }

  function setActFilter(f) {
    if (f === actFilter) return;
    actFilter = f;
    writeActFilter();
    paintActFilter();
    render();
  }

  function actCategory(kind) {
    if (ACT_PACK_KINDS[kind]) return "packs";
    if (ACT_PLAYER_KINDS[kind]) return "players";
    return "server";
  }

  // actEntries merges the pack store's log and each host's events, newest first. Each entry has a
  // key made of its source and id, so the same event keeps the same row across refreshes.
  function actEntries(state) {
    var out = [];
    (state.activity || []).forEach(function (a, i) {
      out.push({
        key: "pack:" + (a.id != null ? a.id : i), kind: a.kind || "", at: a.at || "", t: time(a.at),
        actor: a.actor || "", text: a.text || "", version: a.version || 0,
        added: a.added || [], removed: a.removed || []
      });
    });
    (state.hosts || []).forEach(function (h) {
      (h.events || []).forEach(function (ev, i) {
        out.push({
          key: "host:" + h.host_id + ":" + (ev.id != null ? ev.id : i), kind: ev.kind || "", at: ev.at || "", t: time(ev.at),
          actor: ev.actor || "", text: ev.text || "", version: 0, added: [], removed: []
        });
      });
    });
    out.sort(function (a, b) {
      if (b.t !== a.t) return b.t - a.t;
      return a.key < b.key ? -1 : a.key > b.key ? 1 : 0;
    });
    return out;
  }

  function dayKey(d) { return d.getFullYear() + "-" + (d.getMonth() + 1) + "-" + d.getDate(); }

  // dayHeading names a day: "Today", "Yesterday", or "Mon, Dec 14" (with the year when it is not this year).
  function dayHeading(t, now) {
    if (!t) return "Unknown date";
    var d = new Date(t);
    var k = dayKey(d);
    if (k === dayKey(now)) return "Today";
    if (k === dayKey(new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1))) return "Yesterday";
    var opts = { weekday: "short", month: "short", day: "numeric" };
    if (d.getFullYear() !== now.getFullYear()) opts.year = "numeric";
    return d.toLocaleDateString(undefined, opts);
  }

  function modList(title, names, cls) {
    return el("div", null, [
      el("h4", { class: cls, text: title + " (" + names.length + ")" }),
      el("ul", null, names.map(function (n) { return el("li", { text: n }); }))
    ]);
  }

  function makeActRow(key) {
    var dot = el("span", { class: "act-dot", "aria-hidden": "true" });
    var text = el("div", { class: "act-text" });
    var sum = el("span", { class: "act-sum" });
    var toggle = el("button", { type: "button", class: "secondary act-toggle", "aria-expanded": "false", text: "Show mods" });
    var sumLine = el("div", { class: "act-sumline hidden" }, [sum, toggle]);
    var modsBox = el("div", { class: "act-mods hidden" });
    var when = el("time", { class: "act-when" });
    var main = el("div", { class: "act-main" }, [text, sumLine, modsBox]);
    var node = el("li", { class: "act-item" }, [dot, main, when]);
    var row = {
      key: key, node: node, dot: dot, text: text, sumLine: sumLine, sum: sum, toggle: toggle,
      mods: modsBox, when: when, textKey: null, modsKey: null, at: ""
    };
    toggle.addEventListener("click", function () {
      actOpen[key] = !actOpen[key];
      paintActOpen(row);
    });
    return row;
  }

  function paintActOpen(row) {
    var open = !!actOpen[row.key];
    row.mods.classList.toggle("hidden", !open);
    row.toggle.textContent = open ? "Hide mods" : "Show mods";
    row.toggle.setAttribute("aria-expanded", open ? "true" : "false");
  }

  // updateActRow sets one row from its entry. It runs on each rebuild, so it only touches what changed.
  function updateActRow(row, e) {
    row.dot.className = "act-dot k-" + eventClass(e.kind);
    row.at = e.at;
    row.when.setAttribute("datetime", e.at);
    if (time(e.at)) row.when.title = new Date(time(e.at)).toLocaleString();

    var textKey = e.actor + "\n" + e.text;
    if (row.textKey !== textKey) {
      row.textKey = textKey;
      row.text.textContent = "";
      var rest = e.text;
      // The actor's name is bold when the sentence starts with it, as in "Colby added Create".
      if (e.actor && e.text.indexOf(e.actor) === 0) {
        var after = e.text.charAt(e.actor.length);
        if (!after || !/[A-Za-z0-9]/.test(after)) {
          row.text.appendChild(el("strong", { text: e.actor }));
          rest = e.text.slice(e.actor.length);
        }
      }
      row.text.appendChild(document.createTextNode(rest));
    }

    var hasMods = e.added.length > 0 || e.removed.length > 0;
    row.sumLine.classList.toggle("hidden", !hasMods);
    if (!hasMods) {
      row.modsKey = null;
      row.mods.textContent = "";
    } else {
      var sumText;
      if (e.version === 1 && !e.removed.length) {
        // A pack's first version lists every jar as added, so it is a count, not a change.
        sumText = mods(e.added.length);
      } else {
        var parts = [];
        if (e.added.length) parts.push("+" + mods(e.added.length));
        if (e.removed.length) parts.push("−" + mods(e.removed.length));
        sumText = parts.join(", ");
      }
      row.sum.textContent = sumText;
      var mk = JSON.stringify([e.added, e.removed]);
      if (row.modsKey !== mk) {
        row.modsKey = mk;
        row.mods.textContent = "";
        if (e.added.length) row.mods.appendChild(modList("Added", e.added, "add"));
        if (e.removed.length) row.mods.appendChild(modList("Removed", e.removed, "rem"));
      }
    }
    paintActOpen(row);
  }

  // rebuildActLog lays the visible entries out under day headings. Rows are reused by key.
  function rebuildActLog(all, visible, now) {
    var keep = {};
    all.forEach(function (e) { keep[e.key] = true; });
    actRows.forEach(function (row, key) {
      if (!keep[key]) {
        actRows.delete(key);
        delete actOpen[key];
      }
    });

    var groups = [];
    var cur = null;
    var curDay = null;
    visible.forEach(function (e) {
      var day = e.t ? dayKey(new Date(e.t)) : "";
      if (!cur || day !== curDay) {
        cur = el("ul", { class: "act-ul" });
        curDay = day;
        groups.push(el("section", { class: "act-day-group" }, [
          el("h3", { class: "act-day", text: dayHeading(e.t, now) }),
          cur
        ]));
      }
      var row = actRows.get(e.key);
      if (!row) {
        row = makeActRow(e.key);
        actRows.set(e.key, row);
      }
      updateActRow(row, e);
      cur.appendChild(row.node);
    });
    $("act-log").replaceChildren.apply($("act-log"), groups);
  }

  function renderActivityLog(state) {
    var all = actEntries(state);
    var visible = all.filter(function (e) { return actFilter === "all" || actCategory(e.kind) === actFilter; });
    var now = new Date();
    // Rebuild only when the merged data, the filter or the day changes, so scrolling and open rows stay put.
    var sig = dayKey(now) + "|" + actFilter + "|" + JSON.stringify(all);
    if (sig !== actSig) {
      actSig = sig;
      rebuildActLog(all, visible, now);
    }
    // The "3 min ago" text is current on every refresh without a rebuild.
    actRows.forEach(function (row) { row.when.textContent = ago(row.at); });

    var msg = !all.length ? "Nothing has happened yet." : !visible.length ? "Nothing in this category yet." : "";
    var empty = $("act-empty");
    empty.textContent = msg;
    empty.classList.toggle("hidden", !msg);
  }

  // ---- Minecraft server panel

  var hostLabels = { start: "Start", stop: "Stop", restart: "Restart" };

  function hostStatus(h) {
    if (!h.online) return { text: "Offline", cls: "bad" };
    if (h.state === "running" && h.metrics && h.metrics.paused) return { text: "Asleep (wakes when someone joins)", cls: "ok" };
    if (h.state === "running") return { text: "Running", cls: "ok" };
    if (h.state === "absent") return { text: "Not set up", cls: "warn" };
    return { text: "Stopped", cls: "warn" };
  }

  // hostCard: the header has the name, status and Start / Stop / Restart. The details are label and value pairs.
  function hostCard(h, canAct) {
    var st = hostStatus(h);
    var rows = [
      ["Pack", [el("span", { text: h.pack_name ? (h.pack_name + " · v" + h.version) : "No pack yet" })]],
      ["World", [el("span", { text: h.world || "world" })]],
      ["Updates", updateNodes(h, canAct)]
    ];
    var connect = connectAddress(h.url);
    if (connect) rows.push(["Connect address", [connectLine(connect)]]);
    var gauges = gaugeLine(h.metrics);
    if (gauges) rows.push(["Gauges", [gauges]]);
    var grid = el("dl", { class: "host-kv" });
    rows.forEach(function (r) {
      grid.appendChild(el("dt", { text: r[0] }));
      grid.appendChild(el("dd", null, r[1]));
    });

    var tail = [];
    if (h.busy) tail.push(el("div", { class: "host-busy", text: "Working: " + h.busy + "…" }));
    if (h.last_error) tail.push(el("div", { class: "host-error", text: "Last error: " + h.last_error }));
    if (!h.online) tail.push(el("div", { class: "host-busy", text: "Last seen " + ago(h.last_seen) }));

    var btns = ["start", "stop", "restart"].map(function (op) {
      var cls = { start: "", stop: "danger", restart: "secondary" }[op];
      var b = el("button", { type: "button", class: cls, text: hostLabels[op] });
      // Start is only useful when the server is down; Stop and Restart only when it is up.
      b.disabled = !canAct || (op === "start" && h.state === "running") || (op !== "start" && h.state !== "running");
      b.addEventListener("click", function () {
        if (op === "start") { hostAction(h.host_id, op, "", 0); return; }
        var q = op === "stop" ? "Stop the server?" : "Restart the server?";
        var opts = op === "stop" ? { danger: true, ok: "Stop" } : { ok: "Restart" };
        confirmWithPlayers(h.host_id, q, opts).then(function (ok) { if (ok) hostAction(h.host_id, op, "", 0); });
      });
      return b;
    });

    var head = el("div", { class: "host-head" }, [
      el("div", { class: "host-id" }, [
        el("div", { class: "host-title", text: h.name }),
        el("span", { class: "conn " + st.cls, text: st.text })
      ]),
      el("div", { class: "host-btns" }, btns)
    ]);
    return el("div", { class: "host-card card" }, [head, grid].concat(tail));
  }

  // updateNodes fills the Updates row: whether the server follows new versions, the button that
  // changes it, and a line when a newer version of the pack is out.
  function updateNodes(h, canAct) {
    var follow = h.metrics ? h.metrics.follow_updates : true;
    var followBtn = el("button", { type: "button", class: "secondary", text: follow ? "Pin this version" : "Follow updates" });
    followBtn.disabled = !canAct;
    followBtn.addEventListener("click", function () {
      var want = !follow;
      var go = function () {
        api("/api/host/follow", { host_id: h.host_id, follow: want }).then(function () {
          toast(want ? "The server will follow new versions." : "The server is pinned to this version.");
          setTimeout(refresh, 500);
        }).catch(function (e) { toast(e.message); });
      };
      if (want) { go(); return; }
      confirmDialog({
        title: "Pin the server to v" + h.version + "?",
        body: "It will not update when new versions are published.",
        ok: "Pin version"
      }).then(function (ok) { if (ok) go(); });
    });
    var nodes = [el("span", { text: follow ? "Follows new versions" : "Pinned to v" + h.version }), followBtn];
    var newer = newerPack(h);
    if (newer) {
      var updateBtn = el("button", { type: "button", text: "Update server to v" + newer.version });
      updateBtn.disabled = !canAct || !h.online || !!h.busy;
      updateBtn.addEventListener("click", function () {
        confirmWithPlayers(h.host_id, "Update the server to v" + newer.version + " and restart it?").then(function (ok) {
          if (ok) hostAction(h.host_id, "sync", h.pack_id, newer.version);
        });
      });
      nodes.push(el("div", { class: "host-update" }, [
        el("span", { text: "Version " + newer.version + " of " + newer.name + " is out (the server runs v" + h.version + ")." }),
        updateBtn
      ]));
    }
    return nodes;
  }

  // primaryHost is the one Minecraft server the UI manages (the first host), or null.
  function primaryHost(state) {
    return ((state && state.hosts) || [])[0] || null;
  }

  // confirmWithPlayers asks before an action that restarts or stops the server,
  // and says who is online, since they will be disconnected. opts: {ok, danger}.
  function confirmWithPlayers(hostId, question, opts) {
    opts = opts || {};
    var ask = function (body) {
      return confirmDialog({ title: question, body: body, ok: opts.ok, danger: !!opts.danger });
    };
    return api("/api/host/players?host_id=" + encodeURIComponent(hostId)).then(function (p) {
      if (p.count > 0) {
        return ask(p.count + (p.count === 1 ? " player is" : " players are") + " online (" + p.players.join(", ") + ") and will be disconnected.");
      }
      return ask("Nobody is online right now.");
    }, function () {
      return ask("Could not check who is online.");
    });
  }

  // ---- mods: which mods the server runs. Changes take effect when the pack is applied.

  var modsCache = {};   // host_id -> {data} or {error}
  var modsSig = "";     // last rendered list, so the periodic refresh does not rebuild it

  function loadMods(hostId) {
    return api("/api/host/mods?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      modsCache[hostId] = { data: d };
      renderServer(lastState);
    }).catch(function (e) {
      modsCache[hostId] = { error: e.message };
      renderServer(lastState);
    });
  }

  function setExcluded(hostId, path, excluded) {
    return api("/api/host/mods/exclude", { host_id: hostId, path: path, excluded: excluded }).then(function () {
      return loadMods(hostId);
    }).catch(function (e) {
      toast(e.message);
      return loadMods(hostId);
    });
  }

  function renderMods(state) {
    var host = primaryHost(state);
    if (!host) return;
    var c = modsCache[host.host_id];
    var canAct = !!state.can_publish;
    var head = $("hm-head");
    var list = $("hm-list");
    if (!c) {
      head.textContent = "Loading…";
      list.textContent = "";
      modsSig = "";
      $("hm-apply").disabled = true;
      return;
    }
    if (c.error) {
      head.textContent = "Cannot load mods: " + c.error;
      list.textContent = "";
      modsSig = "";
      $("hm-apply").disabled = true;
      return;
    }
    var d = c.data;
    head.textContent = d.pack_id ? (host ? host.pack_name : "Pack") + " · v" + d.version + " · " + d.mods.length + " mods" : "No pack running yet.";
    var sig = JSON.stringify(d.mods) + canAct;
    if (sig !== modsSig) {
      modsSig = sig;
      list.textContent = "";
      d.mods.forEach(function (m) {
        var cb = el("input", { type: "checkbox", "aria-label": m.name });
        cb.checked = !m.excluded;
        cb.disabled = !canAct || !(host && host.online);
        cb.addEventListener("change", function () { setExcluded(host.host_id, m.path, !cb.checked); });
        list.appendChild(el("label", { class: "host-mod" + (m.excluded ? " off" : "") }, [cb, el("span", { text: m.name })]));
      });
      if (!d.mods.length) list.textContent = "No mods in this pack.";
    }
    var apply = $("hm-apply");
    apply.disabled = !canAct || !host || !host.online || !d.pack_id;
  }

  $("hm-apply").addEventListener("click", function () {
    var host = primaryHost(lastState);
    if (!host) return;
    confirmWithPlayers(host.host_id, "Apply the mod list and restart the server?").then(function (ok) {
      if (!ok) return;
      api("/api/host/action", { host_id: host.host_id, op: "sync", pack_id: host.pack_id, version: host.version }).then(function () {
        toast("Applying the mod list…");
        setTimeout(function () { loadMods(host.host_id); }, 4000);
      }).catch(function (e) { toast(e.message); });
    });
  });

  // ---- settings: the form is built when opened, so typing is not interrupted by refreshes.

  var settingsOpen = "";   // host_id whose settings form is loaded (empty when the load failed)
  var settingsSpecs = [];

  function loadSettings(hostId) {
    settingsOpen = hostId;
    loadSchedule(hostId);
    api("/api/host/properties?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      settingsSpecs = d.specs || [];
      var box = $("hs-fields");
      box.textContent = "";
      settingsSpecs.forEach(function (sp) {
        var v = (d.values || {})[sp.key];
        var control;
        var label;
        if (sp.kind === "bool") {
          control = el("input", { type: "checkbox", "data-key": sp.key });
          control.checked = v === "true";
          label = el("label", { class: "check" }, [control, el("span", { text: sp.label })]);
        } else {
          if (sp.kind === "choice") {
            control = el("select", { "data-key": sp.key });
            sp.choices.forEach(function (c) { control.appendChild(el("option", { value: c, text: c })); });
          } else if (sp.kind === "int") {
            control = el("input", { type: "number", "data-key": sp.key, min: String(sp.min), max: String(sp.max) });
          } else {
            control = el("input", { type: "text", "data-key": sp.key, maxlength: "100" });
          }
          control.value = v !== undefined ? v : "";
          label = el("label", null, [el("span", { text: sp.label }), control]);
        }
        box.appendChild(label);
      });
      if (!settingsSpecs.length) box.appendChild(el("div", { class: "host-busy", text: "No settings to show." }));
    }).catch(function (e) {
      toast(e.message);
      settingsOpen = "";
    });
  }

  $("hs-save").addEventListener("click", function () {
    var hostId = settingsOpen;
    if (!hostId) return;
    var values = {};
    $("hs-fields").querySelectorAll("[data-key]").forEach(function (c) {
      values[c.dataset.key] = c.type === "checkbox" ? (c.checked ? "true" : "false") : c.value;
    });
    confirmDialog({ title: "Save these settings?", body: "They take effect the next time the server starts.", ok: "Save" }).then(function (ok) {
      if (!ok) return;
      api("/api/host/properties", { host_id: hostId, values: values }).then(function () {
        toast("Saved. They apply at the next start.");
      }).catch(function (e) { toast(e.message); });
    });
  });

  // Daily restart: loaded with the settings form, saved on its own.
  function loadSchedule(hostId) {
    api("/api/host/schedule?host_id=" + encodeURIComponent(hostId)).then(function (sc) {
      $("hsch-on").checked = !!sc.enabled;
      $("hsch-at").value = sc.at || "04:00";
    }).catch(function (e) { toast(e.message); });
  }

  $("hsch-save").addEventListener("click", function () {
    var hostId = settingsOpen;
    if (!hostId) return;
    var on = $("hsch-on").checked, at = $("hsch-at").value || "04:00";
    var ask = on
      ? { title: "Restart the server every day at " + at + "?", body: "Players are disconnected at restart time (the restart waits up to 2 hours for players to leave).", ok: "Save schedule" }
      : { title: "Turn off the daily restart?", ok: "Turn off" };
    confirmDialog(ask).then(function (ok) {
      if (!ok) return;
      api("/api/host/schedule", { host_id: hostId, enabled: on, at: at }).then(function () {
        toast("Restart schedule saved.");
      }).catch(function (e) { toast(e.message); });
    });
  });

  // ---- crash reports: read-only. Each report is the server's own text.

  function loadCrashes(hostId) {
    api("/api/host/crash-reports?host_id=" + encodeURIComponent(hostId)).then(function (list) {
      var box = $("hcr-list");
      box.textContent = "";
      if (!list.length) box.appendChild(el("div", { class: "host-busy", text: "No crash reports. Good." }));
      list.forEach(function (r) {
        var b = el("button", { type: "button", class: "secondary", text: r.name });
        b.addEventListener("click", function () {
          api("/api/host/crash-report?host_id=" + encodeURIComponent(hostId) + "&name=" + encodeURIComponent(r.name)).then(function (d) {
            var pre = $("hcr-text");
            pre.textContent = d.text;
            pre.hidden = false;
          }).catch(function (e) { toast(e.message); });
        });
        box.appendChild(el("div", { class: "access-row" }, [b, el("span", { class: "host-busy", text: fmtBytes(r.size_bytes) + " · " + ago(r.modified) })]));
      });
    }).catch(function (e) { toast(e.message); });
  }

  // ---- access: whitelist, operators and bans. Changes go through the running server.

  var accessCache = {};   // host_id -> {data} or {error}
  var accessSig = "";

  function loadAccess(hostId) {
    return api("/api/host/access?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      accessCache[hostId] = { data: d };
      renderServer(lastState);
    }).catch(function (e) {
      accessCache[hostId] = { error: e.message };
      renderServer(lastState);
    });
  }

  function accessChange(action, name) {
    var host = primaryHost(lastState);
    if (!host) return;
    var hostId = host.host_id;
    name = (name || "").trim();
    if (!name) { toast("Type a Minecraft name first."); return; }
    var asks = {
      whitelist_add: { title: "Add " + name + " to the whitelist?", ok: "Add" },
      op: { title: "Make " + name + " an operator?", body: "They can run any command.", ok: "Make operator" },
      ban: { title: "Ban " + name + "?", body: "They are removed from the server.", ok: "Ban", danger: true }
    };
    var go = function () {
      api("/api/host/access", { host_id: hostId, action: action, name: name }).then(function () {
        if (action === "ban" || action === "op") $("ha-name").value = "";
        loadAccess(hostId);
      }).catch(function (e) { toast(e.message); });
    };
    if (asks[action]) {
      confirmDialog(asks[action]).then(function (ok) { if (ok) go(); });
    } else {
      go();
    }
  }

  function accessRow(name, label, action, hostId, danger) {
    var b = el("button", { type: "button", class: danger ? "danger" : "secondary", text: label });
    b.addEventListener("click", function () {
      api("/api/host/access", { host_id: hostId, action: action, name: name }).then(function () { loadAccess(hostId); }).catch(function (e) { toast(e.message); });
    });
    return el("div", { class: "access-row" }, [el("span", { text: name }), b]);
  }

  function renderAccess(state) {
    var host = primaryHost(state);
    if (!host) return;
    var c = accessCache[host.host_id];
    var canAct = !!state.can_publish && host.online;
    $("ha-head").textContent = !c ? "Loading…" : c.error ? "Cannot load access lists: " + c.error : host.name + " · changes apply to the running server";
    var sig = JSON.stringify((c && c.data) || {}) + canAct;
    if (c && sig !== accessSig && c.data) {
      accessSig = sig;
      var fill = function (id, names, label, action, danger) {
        var list = $(id);
        list.textContent = "";
        if (!names.length) { list.appendChild(el("div", { class: "host-busy", text: "None" })); return; }
        names.forEach(function (n) {
          var row = accessRow(n, label, action, host.host_id, danger);
          row.querySelector("button").disabled = !canAct;
          list.appendChild(row);
        });
      };
      fill("ha-whitelist", c.data.whitelist || [], "Remove", "whitelist_remove", true);
      fill("ha-ops", c.data.ops || [], "Remove op", "deop", true);
      fill("ha-banned", c.data.banned || [], "Unban", "pardon", false);
    }
    var disabled = !canAct;
    $("ha-add-white").disabled = disabled;
    $("ha-add-op").disabled = disabled;
    $("ha-add-ban").disabled = disabled;
    $("ha-name").disabled = disabled;
  }

  $("ha-add-white").addEventListener("click", function () { accessChange("whitelist_add", $("ha-name").value); });
  $("ha-add-op").addEventListener("click", function () { accessChange("op", $("ha-name").value); });
  $("ha-add-ban").addEventListener("click", function () { accessChange("ban", $("ha-name").value); });

  // ---- players: who is online. Loaded when the Players tab opens, and again on each refresh while it is open.

  function loadPlayers(hostId) {
    return api("/api/host/players?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      playersCache[hostId] = { data: d };
      renderServer(lastState);
    }).catch(function (e) {
      playersCache[hostId] = { error: e.message };
      renderServer(lastState);
    });
  }

  function renderPlayers(state) {
    var host = primaryHost(state);
    if (!host) return;
    var c = playersCache[host.host_id];
    var text;
    if (!c) text = "Loading…";
    else if (c.error) text = c.error;
    else if (!c.data.count) text = "Nobody online.";
    else text = "Online (" + c.data.count + "): " + c.data.players.join(", ");
    $("pl-who").textContent = text;
  }

  // ---- console: the server log and commands. The Console tab refreshes with the page while it is open.

  var consoleCache = {};   // host_id -> {text, players, error, reply}
  var consoleDraft = {};   // host_id -> text typed in the command box, kept across redraws

  var consoleQuery = {};   // host_id -> search text for the log

  function loadConsole(hostId) {
    var prev = consoleCache[hostId] || {};
    consoleCache[hostId] = { text: prev.text || "", players: prev.players, error: "", reply: prev.reply || "" };
    var q = consoleQuery[hostId] ? "&q=" + encodeURIComponent(consoleQuery[hostId]) : "";
    return Promise.all([
      api("/api/host/console?host_id=" + encodeURIComponent(hostId) + "&lines=300" + q),
      api("/api/host/players?host_id=" + encodeURIComponent(hostId))
    ]).then(function (res) {
      var c = consoleCache[hostId];
      if (!c) return;
      c.text = res[0].text;
      c.players = res[1];
      c.error = "";
      renderServer(lastState);
    }).catch(function (e) {
      var c = consoleCache[hostId];
      if (!c) return;
      c.error = e.message;
      renderServer(lastState);
    });
  }

  function sendCommand(h, cmd) {
    cmd = cmd.trim();
    if (!cmd) return;
    if (/^stop\b/i.test(cmd)) {
      confirmWithPlayers(h.host_id, "Stop the server? It stays down until you start it again.", { danger: true, ok: "Stop" }).then(function (ok) {
        if (ok) sendCommandNow(h, cmd);
      });
      return;
    }
    sendCommandNow(h, cmd);
  }

  function sendCommandNow(h, cmd) {
    consoleDraft[h.host_id] = "";
    $("hc-input").value = "";
    api("/api/host/command", { host_id: h.host_id, command: cmd }).then(function (res) {
      var c = consoleCache[h.host_id];
      if (c) c.reply = "> " + cmd + "\n" + (res.output || "(no reply)");
      loadConsole(h.host_id);
    }).catch(function (e) {
      toast(e.message);
    });
  }

  // renderConsole updates the one console section in place. Its command box is
  // never rebuilt, so typing is not interrupted by the periodic refresh.
  function renderConsole(state) {
    var host = primaryHost(state);
    if (!host) return;
    var c = consoleCache[host.host_id] || {};
    var canAct = !!state.can_publish && host.online;
    var p = c.players;
    var who = !p ? "Players: …" : p.count === 0 ? "Nobody online." : "Online (" + p.count + "): " + p.players.join(", ");
    $("hc-players").textContent = c.error ? "Cannot reach the server: " + c.error : who;
    var log = $("hc-log");
    var atBottom = log.scrollTop + log.clientHeight >= log.scrollHeight - 8;
    var text = (c.reply ? c.reply + "\n\n" : "") + (c.text || "");
    if (log.textContent !== text) {
      log.textContent = text;
      if (atBottom || !log.dataset.shown) log.scrollTop = log.scrollHeight;
      log.dataset.shown = "1";
    }
    var input = $("hc-input");
    if (input.dataset.host !== host.host_id) {
      input.dataset.host = host.host_id;
      input.value = consoleDraft[host.host_id] || "";
    }
    input.disabled = !canAct;
    $("hc-send").disabled = !canAct;
  }

  $("hc-search").addEventListener("keydown", function (e) {
    var id = $("hc-input").dataset.host;
    if (e.key === "Enter" && id) {
      consoleQuery[id] = this.value.trim();
      loadConsole(id);
    }
  });
  $("hc-search-clear").addEventListener("click", function () {
    var id = $("hc-input").dataset.host;
    if (!id) return;
    $("hc-search").value = "";
    consoleQuery[id] = "";
    loadConsole(id);
  });

  $("hc-input").addEventListener("input", function () {
    var id = this.dataset.host;
    if (id) consoleDraft[id] = this.value;
  });
  $("hc-input").addEventListener("keydown", function (e) {
    if (e.key === "Enter" && this.dataset.host) {
      sendCommand({ host_id: this.dataset.host }, this.value);
    }
  });
  $("hc-send").addEventListener("click", function () {
    var input = $("hc-input");
    if (input.dataset.host) sendCommand({ host_id: input.dataset.host }, input.value);
  });

  // ---- worlds on the host. The list is fetched when opened and after each change, not on every refresh.

  var hostWorldCache = {};

  function fmtBytes(n) {
    if (!n) return "0 B";
    var units = ["B", "KB", "MB", "GB", "TB"], i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return (i === 0 || n >= 10 ? Math.round(n) : n.toFixed(1)) + " " + units[i];
  }

  function loadWorlds(hostId) {
    hostWorldCache[hostId] = { loading: true };
    renderServer(lastState);
    return api("/api/host/worlds?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      hostWorldCache[hostId] = { data: d };
      renderServer(lastState);
    }).catch(function (e) {
      hostWorldCache[hostId] = { error: e.message };
      renderServer(lastState);
    });
  }

  // renderWorlds fills the Worlds tab with the cached list for the primary host.
  function renderWorlds(state) {
    var host = primaryHost(state);
    var box = $("host-worlds");
    box.textContent = "";
    if (!host || !hostWorldCache[host.host_id]) return;
    box.appendChild(worldsPanel(host, !!state.can_publish && host.online && !host.busy));
  }

  // Backup file names: "<stamp>__<pack>__<kind>__<world>.tar.gz" (new) or "<stamp>-<kind>-<world>.tar.gz" (old).
  // The stamp is UTC, YYYYMMDD-HHMMSS.
  var BACKUP_NEW = /^(\d{8})-(\d{6})__(.+?)__(scheduled|before-swap)__(.+)\.tar\.gz$/;
  var BACKUP_OLD = /^(\d{8})-(\d{6})-(scheduled|before-swap)-(.+)\.tar\.gz$/;

  // backupLabel turns a backup file name into "Dec 15, 2:55 PM · Daily backup · world · Pack name".
  // Names it does not recognise are shown as they are.
  function backupLabel(name) {
    var m = BACKUP_NEW.exec(name), pack = "", kind, world;
    if (m) {
      pack = m[3]; kind = m[4]; world = m[5];
    } else {
      m = BACKUP_OLD.exec(name);
      if (!m) return name;
      kind = m[3]; world = m[4];
    }
    var d = m[1], t = m[2];
    var ms = Date.UTC(+d.slice(0, 4), +d.slice(4, 6) - 1, +d.slice(6, 8), +t.slice(0, 2), +t.slice(2, 4), +t.slice(4, 6));
    if (isNaN(ms)) return name;
    var parts = [
      new Date(ms).toLocaleString(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }),
      kind === "scheduled" ? "Daily backup" : "Before a switch",
      world
    ];
    var p = pack ? (lastState && lastState.packs || []).filter(function (x) { return x.pack_id === pack; })[0] : null;
    if (p && p.name) parts.push(p.name);
    return parts.join(" · ");
  }

  function worldsPanel(h, canAct) {
    var c = hostWorldCache[h.host_id];
    var box = el("div", { class: "host-worlds" });
    if (c.loading) { box.appendChild(el("div", { class: "host-busy", text: "Loading worlds…" })); return box; }
    if (c.error) { box.appendChild(el("div", { class: "host-error", text: "Cannot load worlds: " + c.error })); return box; }

    box.appendChild(el("h3", { class: "sub", text: "Saved worlds" }));
    var worlds = c.data.worlds || [];
    if (!worlds.length) {
      box.appendChild(el("div", { class: "host-busy", text: "No saved worlds for this pack yet. The running world is saved when the server stops or switches." }));
    }
    worlds.forEach(function (w) {
      var b = el("button", { type: "button", class: "secondary", text: w.active ? "Running" : "Switch to" });
      b.disabled = !canAct || w.active;
      b.addEventListener("click", function () { activateWorld(h, w.name); });
      var actions = [b];
      if (canAct && !w.active) {
        var del = el("button", { type: "button", class: "danger", text: "Delete" });
        del.addEventListener("click", function () { deleteWorld(h, w.name); });
        actions.push(del);
      }
      box.appendChild(el("div", { class: "host-world" }, [
        el("span", null, [el("span", { class: "host-world-name", text: w.name }), el("span", { class: "host-busy", text: "  " + fmtBytes(w.size_bytes) })]),
        el("span", { class: "host-world-actions" }, actions)
      ]));
    });

    var backupNow = el("button", { type: "button", class: "secondary", text: "Back up now" });
    backupNow.disabled = !canAct;
    backupNow.addEventListener("click", function () {
      api("/api/host/backup", { host_id: h.host_id }).then(function () {
        toast("Backing up the running world…");
        setTimeout(function () { loadWorlds(h.host_id); }, 6000);
      }).catch(function (e) { toast(e.message); });
    });
    box.appendChild(el("div", { class: "host-world" }, [el("h3", { class: "sub", text: "Backups" }), backupNow]));
    box.appendChild(el("p", { class: "lead", text: "Restoring makes a new saved world. It does not change the running one." }));
    var backups = c.data.backups || [];
    if (!backups.length) box.appendChild(el("div", { class: "host-busy", text: "No backups yet." }));
    backups.forEach(function (b) {
      var label = backupLabel(b.name);
      var r = el("button", { type: "button", class: "secondary", text: "Restore as new world" });
      r.disabled = !canAct;
      r.addEventListener("click", function () {
        confirmDialog({
          title: "Restore " + label + " as a new saved world?",
          body: "Nothing is changed on the running server.",
          ok: "Restore"
        }).then(function (ok) {
          if (!ok) return;
          api("/api/host/restore", { host_id: h.host_id, name: b.name }).then(function () {
            toast("Restored as a new world.");
            loadWorlds(h.host_id);
          }).catch(function (e) { toast(e.message); });
        });
      });
      box.appendChild(el("div", { class: "host-world" }, [
        el("span", null, [
          el("span", { class: "host-world-name", text: label, title: b.name }),
          el("span", { class: "host-busy", text: "  " + fmtBytes(b.size_bytes) })
        ]),
        r
      ]));
    });
    return box;
  }

  function activateWorld(h, name) {
    confirmWithPlayers(h.host_id, "Switch the server to " + name + "? The server restarts. The running world is saved first.", { ok: "Switch" }).then(function (ok) {
      if (!ok) return;
      api("/api/host/activate", { host_id: h.host_id, world: name }).then(function () {
        toast("Switching to " + name + "…");
        setTimeout(function () { loadWorlds(h.host_id); }, 4000);
      }).catch(function (e) { toast(e.message); });
    });
  }

  // deleteWorld removes a saved world. The host backs it up first, so Backups can restore it.
  function deleteWorld(h, name) {
    confirmDialog({
      title: "Delete the world " + name + "?",
      body: "A backup is saved first, so you can bring it back from Backups with Restore as new world.",
      ok: "Delete",
      danger: true
    }).then(function (ok) {
      if (!ok) return;
      api("/api/host/delete-world", { host_id: h.host_id, world: name }).then(function () {
        toast("Deleted " + name + ".");
        loadWorlds(h.host_id);
      }).catch(function (e) { toast(e.message); });
    });
  }

  // Upload: a world folder from one of this PC's instances goes to the server.
  var uploading = false;
  var upLoadedFor = null;   // the instance whose worlds are in the dropdown

  function fillUploadInstances(state) {
    var sel = $("up-instance");
    var prev = sel.value;
    sel.textContent = "";
    (state.local || []).forEach(function (l) {
      sel.appendChild(el("option", { value: l.instance, text: l.name }));
    });
    if (prev) sel.value = prev;
    // Load the worlds only when the chosen instance changes, not on every refresh.
    if (sel.value !== upLoadedFor) {
      upLoadedFor = sel.value;
      loadLocalWorlds();
    }
  }

  function loadLocalWorlds() {
    var inst = $("up-instance").value;
    var sel = $("up-world");
    sel.textContent = "";
    if (!inst) return;
    api("/api/local-worlds?instance=" + encodeURIComponent(inst)).then(function (list) {
      sel.textContent = "";
      if (!list.length) {
        sel.appendChild(el("option", { value: "", text: "No worlds in this instance" }));
        return;
      }
      list.forEach(function (w) { sel.appendChild(el("option", { value: w, text: w })); });
      $("up-name").value = list[0];
    }).catch(function (e) { toast(e.message); });
  }

  $("up-instance").addEventListener("change", loadLocalWorlds);
  $("up-world").addEventListener("change", function () { $("up-name").value = $("up-world").value; });

  $("up-btn").addEventListener("click", function () {
    var hosts = (lastState && lastState.hosts) || [];
    if (!hosts.length || uploading) return;
    var world = $("up-world").value, name = $("up-name").value.trim();
    if (!world || !name) { toast("Pick a world and give it a name."); return; }
    confirmDialog({
      title: "Upload " + world + " to the server as " + name + "?",
      body: "This can take several minutes for a large world. Minecraft must be closed on this PC.",
      ok: "Upload"
    }).then(function (ok) {
      if (!ok) return;
      uploading = true;
      $("up-btn").disabled = true;
      toast("Uploading " + world + "…");
      api("/api/host/upload", { host_id: hosts[0].host_id, instance: $("up-instance").value, world: world, name: name }).then(function () {
        toast("Saved " + name + " on the server.");
        loadWorlds(hosts[0].host_id);
      }).catch(function (e) { toast(e.message); }).then(function () {
        uploading = false;
        $("up-btn").disabled = false;
      });
    });
  });

  // ---- New world: a fresh world made on the server, which then switches to it.
  // The form is built from the host's options, so game rules are not listed here.

  var NW_DIFFICULTIES = ["peaceful", "easy", "normal", "hard"];
  var NW_MODES = ["survival", "creative", "adventure", "spectator"];
  var NW_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9 _.-]{0,39}$/;
  var NW_OTHER = "__other";

  var newWorldCache = {};   // host_id -> {loading} or {data} or {error}
  var nwHostId = "";        // the host the form is for
  var nwForm = null;        // controls, built from the options
  var creatingWorld = false;

  function setNewWorldStatus(text, bad) {
    var s = $("nw-status");
    s.textContent = text || "";
    s.className = bad ? "host-error" : "host-busy";
    s.classList.toggle("hidden", !text);
  }

  // loadNewWorldOptions fetches the host's choices once; an error is retried on the next open.
  function loadNewWorldOptions(hostId) {
    var c = newWorldCache[hostId];
    if (c && (c.loading || c.data)) return;
    newWorldCache[hostId] = { loading: true };
    buildNewWorldForm();
    api("/api/host/new-world-options?host_id=" + encodeURIComponent(hostId)).then(function (d) {
      newWorldCache[hostId] = { data: d };
    }, function (e) {
      newWorldCache[hostId] = { error: e.message };
    }).then(buildNewWorldForm);
  }

  // ruleRow is one game rule: a 3-way select for true/false rules, a number for int rules.
  function ruleRow(r) {
    var control;
    if (r.kind === "bool") {
      var on = r.default === true || r.default === "true";
      control = el("select", { "data-rule": r.key });
      control.appendChild(el("option", { value: "", text: "Default (" + (on ? "on" : "off") + ")" }));
      control.appendChild(el("option", { value: "true", text: "On" }));
      control.appendChild(el("option", { value: "false", text: "Off" }));
    } else {
      var props = { type: "number", "data-rule": r.key, placeholder: String(r.default) };
      if (typeof r.min === "number") props.min = String(r.min);
      if (typeof r.max === "number") props.max = String(r.max);
      control = el("input", props);
    }
    return { rule: r, control: control, row: el("label", null, [el("span", { text: r.label }), control]) };
  }

  // buildNewWorldForm draws the form for nwHostId from its cached options.
  function buildNewWorldForm() {
    var box = $("nw-fields");
    box.textContent = "";
    nwForm = null;
    $("nw-create").disabled = true;
    var c = nwHostId ? newWorldCache[nwHostId] : null;
    if (!c) { setNewWorldStatus("", false); return; }
    if (c.loading) { setNewWorldStatus("Loading the options…", false); return; }
    if (c.error) { setNewWorldStatus("Cannot load the options: " + c.error, true); return; }
    setNewWorldStatus("", false);
    var o = c.data, f = {};

    f.name = el("input", { type: "text", maxlength: "40", autocomplete: "off" });
    box.appendChild(el("label", { class: "nw-wide" }, [el("span", { text: "World name" }), f.name]));

    f.seed = el("input", { type: "text", maxlength: "100", autocomplete: "off", placeholder: "Leave blank for a random seed" });
    box.appendChild(el("label", null, [el("span", { text: "Seed" }), f.seed, el("span", { class: "nw-help", text: "Use the same seed to get the same terrain again." })]));

    f.type = el("select");
    var types = o.level_types || [];
    types.forEach(function (t) { f.type.appendChild(el("option", { value: t.id, text: t.label })); });
    f.type.appendChild(el("option", { value: NW_OTHER, text: "Other…" }));
    var hasNormal = types.some(function (t) { return t.id === "minecraft:normal"; });
    f.type.value = hasNormal ? "minecraft:normal" : (types[0] ? types[0].id : NW_OTHER);
    box.appendChild(el("label", null, [el("span", { text: "World type" }), f.type]));

    f.typeOther = el("input", { type: "text", maxlength: "200", autocomplete: "off", placeholder: "for example mymod:world_type" });
    f.typeLabel = el("label", null, [el("span", { text: "Custom world type ID" }), f.typeOther, el("span", { class: "nw-help", text: "The ID of a world type from a mod or data pack." })]);
    box.appendChild(f.typeLabel);

    f.gen = el("textarea", { rows: "3", maxlength: "4000", autocomplete: "off" });
    f.genLabel = el("label", { class: "nw-wide" }, [el("span", { text: "Superflat / generator settings" }), f.gen, el("span", { class: "nw-help", text: "Optional preset JSON" })]);
    box.appendChild(f.genLabel);

    f.structures = el("input", { type: "checkbox" });
    f.structures.checked = true;
    box.appendChild(el("label", { class: "check" }, [f.structures, el("span", { text: "Generate structures" })]));
    f.hardcore = el("input", { type: "checkbox" });
    box.appendChild(el("label", { class: "check" }, [f.hardcore, el("span", { text: "Hardcore" })]));
    f.bonus = el("input", { type: "checkbox" });
    box.appendChild(el("label", { class: "check" }, [f.bonus, el("span", { text: "Bonus chest" }), el("span", { class: "nw-help", text: "Places a chest with starter loot at the world spawn." })]));

    f.difficulty = el("select");
    NW_DIFFICULTIES.forEach(function (d) { f.difficulty.appendChild(el("option", { value: d, text: d })); });
    f.difficulty.value = "normal";
    // Hardcore locks difficulty to hard; unchecking gives back the choice that was there before.
    var difficultyBeforeHardcore = "normal";
    f.hardcore.addEventListener("change", function () {
      if (f.hardcore.checked) {
        difficultyBeforeHardcore = f.difficulty.value;
        f.difficulty.value = "hard";
        f.difficulty.disabled = true;
      } else {
        f.difficulty.disabled = false;
        f.difficulty.value = difficultyBeforeHardcore;
      }
    });
    box.appendChild(el("label", null, [el("span", { text: "Difficulty" }), f.difficulty]));

    f.gamemode = el("select");
    NW_MODES.forEach(function (m) { f.gamemode.appendChild(el("option", { value: m, text: m })); });
    f.gamemode.value = o.gamemode || "survival";
    box.appendChild(el("label", null, [el("span", { text: "Default game mode" }), f.gamemode]));
    box.appendChild(el("p", { class: "nw-help nw-wide", text: "These two are server settings and stay as set after the world is made." }));

    f.size = el("input", { type: "number", min: "1", max: "29999984", placeholder: "Blank leaves it as it is" });
    box.appendChild(el("label", null, [el("span", { text: "Max world size (blocks)" }), f.size, el("span", { class: "nw-help", text: "Radius from spawn, from 1 to 29999984." })]));

    // Game rules: keepInventory first, the rest under "More game rules".
    var rules = o.game_rules || [];
    var common = rules.filter(function (r) { return r.key === "keepInventory"; });
    var others = rules.filter(function (r) { return r.key !== "keepInventory"; });
    var group = el("div", { class: "nw-wide" });
    var ruleControls = [];
    if (common.length) {
      group.appendChild(el("h3", { class: "sub", text: "Common rules" }));
      var top = el("div", { class: "settings-grid" });
      common.forEach(function (r) { var x = ruleRow(r); ruleControls.push(x); top.appendChild(x.row); });
      group.appendChild(top);
    }
    if (others.length) {
      var more = el("details", { class: "nw-more" }, [el("summary", { text: "More game rules" })]);
      var grid = el("div", { class: "settings-grid" });
      others.forEach(function (r) { var x = ruleRow(r); ruleControls.push(x); grid.appendChild(x.row); });
      more.appendChild(grid);
      group.appendChild(more);
    }
    if (common.length || others.length) box.appendChild(group);

    var maxPacks = o.max_datapacks || 10;
    f.packs = el("textarea", { rows: "3", autocomplete: "off", placeholder: "https://…/pack.zip" });
    box.appendChild(el("label", { class: "nw-wide" }, [el("span", { text: "Data packs" }), f.packs, el("span", { class: "nw-help", text: "Direct download links to data pack zips, for example from Modrinth." })]));

    f.type.addEventListener("change", syncWorldType);
    syncWorldType();
    nwForm = { f: f, rules: ruleControls, maxPacks: maxPacks };
    $("nw-create").disabled = creatingWorld || !nwHostOk();

    function syncWorldType() {
      var other = f.type.value === NW_OTHER;
      f.typeLabel.classList.toggle("hidden", !other);
      f.genLabel.classList.toggle("hidden", !(other || f.type.value === "minecraft:flat"));
    }
  }

  // nwHostOk is true when the form's host is online and not busy.
  function nwHostOk() {
    var h = (lastState && lastState.hosts || []).filter(function (x) { return x.host_id === nwHostId; })[0];
    return !!h && h.online && !h.busy;
  }

  // readNewWorld checks the form and returns the spec for the host, or null after a toast.
  function readNewWorld() {
    var f = nwForm.f, name = f.name.value.trim();
    if (!name) { toast("Give the world a name."); return null; }
    if (!NW_NAME_RE.test(name)) { toast("World names are 1 to 40 letters, digits, spaces, _, . or -, and start with a letter or digit."); return null; }
    var type = f.type.value === NW_OTHER ? f.typeOther.value.trim() : f.type.value;
    if (!type) { toast("Enter the ID of the world type."); return null; }
    var maxSize = 0;
    var size = f.size.value.trim();
    if (size !== "") {
      maxSize = Number(size);
      if (!Number.isInteger(maxSize) || maxSize < 1 || maxSize > 29999984) { toast("Max world size must be a whole number from 1 to 29999984."); return null; }
    }
    var game = {};
    for (var i = 0; i < nwForm.rules.length; i++) {
      var r = nwForm.rules[i].rule, v = nwForm.rules[i].control.value.trim();
      if (v === "") continue;
      if (r.kind === "bool") { game[r.key] = v; continue; }
      var n = Number(v);
      if (!Number.isInteger(n) || (typeof r.min === "number" && n < r.min) || (typeof r.max === "number" && n > r.max)) {
        toast(r.label + " must be a whole number" + (typeof r.min === "number" && typeof r.max === "number" ? " from " + r.min + " to " + r.max : "") + ".");
        return null;
      }
      game[r.key] = String(n);
    }
    var packs = f.packs.value.split("\n").map(function (x) { return x.trim(); }).filter(Boolean);
    if (packs.length > nwForm.maxPacks) { toast("Up to " + nwForm.maxPacks + " data packs."); return null; }
    for (var j = 0; j < packs.length; j++) {
      if (!/^https:\/\/\S+$/.test(packs[j])) { toast("Data pack links must start with https://"); return null; }
    }
    var flat = f.type.value === NW_OTHER || f.type.value === "minecraft:flat";
    return {
      name: name,
      seed: f.seed.value.trim(),
      level_type: type,
      generator_settings: flat ? f.gen.value.trim() : "",
      generate_structures: f.structures.checked,
      hardcore: f.hardcore.checked,
      bonus_chest: f.bonus.checked,
      difficulty: f.hardcore.checked ? "hard" : f.difficulty.value,
      gamemode: f.gamemode.value,
      max_world_size: maxSize,
      game_rules: game,
      datapacks: packs
    };
  }

  function resetNewWorld() {
    $("new-world").open = false;
    buildNewWorldForm();
  }

  $("new-world").addEventListener("toggle", function () {
    if (!this.open || !nwHostId) return;
    var c = newWorldCache[nwHostId];
    if (!c || c.error) loadNewWorldOptions(nwHostId);
  });

  $("nw-create").addEventListener("click", function () {
    var hostId = nwHostId;
    if (!nwForm || !hostId || creatingWorld) return;
    var spec = readNewWorld();
    if (!spec) return;
    confirmWithPlayers(hostId, "Create the world " + spec.name + " and switch the server to it? The server restarts. The running world is saved first.", { ok: "Create" }).then(function (ok) {
      if (!ok) return;
      creatingWorld = true;
      $("nw-create").disabled = true;
      api("/api/host/new-world", { host_id: hostId, spec: spec }).then(function () {
        toast("Creating the world… the server restarts and this can take a few minutes.");
        resetNewWorld();
        setTimeout(function () { loadWorlds(hostId); }, 4000);
        setTimeout(function () { loadWorlds(hostId); }, 60000);
      }).catch(function (e) { toast(e.message); }).then(function () {
        creatingWorld = false;
        $("nw-create").disabled = !nwForm || !nwHostOk();
      });
    });
  });

  // newerPack returns the published version of the server's pack when it is ahead of the server.
  function newerPack(h) {
    if (!h.pack_id || !lastState) return null;
    var p = (lastState.packs || []).filter(function (x) { return x.pack_id === h.pack_id; })[0];
    if (!p || !(p.version > (h.version || 0))) return null;
    return p;
  }

  // connectAddress is the Minecraft address players type: the host's machine on the Minecraft port.
  function connectAddress(url) {
    try { return new URL(url).hostname + ":25565"; } catch (e) { return ""; }
  }

  function connectLine(addr) {
    var code = el("code", { text: addr });
    var copy = el("button", { type: "button", class: "secondary", text: "Copy" });
    copy.addEventListener("click", function () {
      var done = function () { toast("Copied " + addr); };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(addr).then(done, function () { window.prompt("Copy the address:", addr); });
      } else {
        window.prompt("Copy the address:", addr);
      }
    });
    return el("span", { class: "connect" }, [code, copy]);
  }

  // gaugeLine shows the server's TPS and the machine's load, RAM, disk and temperature.
  function gaugeLine(m) {
    if (!m) return null;
    var parts = [];
    if (m.container === "running" && !m.paused) {
      parts.push({ text: "TPS " + (m.tps ? m.tps.toFixed(1) : "–"), cls: m.tps && m.tps < 18 ? "warn" : "" });
      if (m.container_mem_bytes) parts.push({ text: "Server RAM " + fmtBytes(m.container_mem_bytes) });
    }
    if (m.mem_total_bytes) {
      var used = m.mem_total_bytes - m.mem_avail_bytes;
      var pct = used / m.mem_total_bytes;
      parts.push({ text: "Machine RAM " + fmtBytes(used) + " of " + fmtBytes(m.mem_total_bytes), cls: pct > 0.9 ? "bad" : pct > 0.8 ? "warn" : "" });
    }
    if (m.disk_total_bytes) {
      parts.push({ text: fmtBytes(m.disk_free_bytes) + " disk free", cls: m.disk_free_bytes < 10e9 ? "bad" : m.disk_free_bytes < 30e9 ? "warn" : "" });
    }
    if (m.load1) parts.push({ text: "Load " + m.load1.toFixed(2) });
    if (m.temp_c) parts.push({ text: Math.round(m.temp_c) + " °C", cls: m.temp_c >= 85 ? "bad" : m.temp_c >= 75 ? "warn" : "" });
    if (!parts.length) return null;
    return el("div", { class: "host-gauges" }, parts.map(function (p) { return el("span", { class: "gauge " + (p.cls || ""), text: p.text }); }));
  }

  function hostAction(hostId, op, packID, version) {
    var body = { host_id: hostId, op: op };
    if (packID) { body.pack_id = packID; body.version = version; }
    return api("/api/host/action", body).then(function () {
      toast(op === "sync" ? "Starting the pack on the server…" : "Sent " + op + " to the server.");
      setTimeout(refresh, 1500);
    }).catch(function (e) { toast(e.message); });
  }

  // serverPill sets the header status for the primary host. It is hidden when there is no host.
  function serverPill(state) {
    var pill = $("srv-pill");
    var h = primaryHost(state);
    if (!h) { pill.classList.add("hidden"); return; }
    var st = hostStatus(h);
    var text;
    if (!h.online) text = "Offline";
    else if (h.state === "running" && h.metrics && h.metrics.paused) text = "Asleep";
    else if (h.state === "running") {
      var players = h.metrics && h.metrics.players;
      text = "Running" + (Array.isArray(players) ? " · " + players.length + " online" : "");
    } else if (h.state === "absent") text = "Not set up";
    else text = "Stopped";
    pill.textContent = "Server: " + text;
    pill.title = st.text;
    pill.className = "conn srv-pill " + st.cls;
    pill.classList.remove("hidden");
  }

  function renderServer(state) {
    var hosts = state.hosts || [];
    var host = primaryHost(state);
    var canAct = !!state.can_publish;
    var box = $("host-list");
    box.textContent = "";
    if (host) box.appendChild(hostCard(host, canAct && host.online && !host.busy));

    var msg = "";
    if (!state.server_ok) msg = "Cannot reach the Pack Share server, so the Minecraft server cannot be managed right now.";
    else if (!hosts.length) msg = "No Minecraft server has reported yet.";
    var empty = $("host-empty");
    empty.textContent = msg;
    empty.classList.toggle("hidden", !msg);

    var sel = $("host-pack");
    var prev = sel.value;
    sel.textContent = "";
    (state.packs || []).forEach(function (p) {
      sel.appendChild(el("option", { value: p.pack_id + "|" + p.version, text: p.name + " · v" + p.version }));
    });
    if (prev) sel.value = prev;
    var show = canAct && !!host && (state.packs || []).length > 0;
    $("host-run").classList.toggle("hidden", !show);
    $("host-run-btn").disabled = !show || !!host.busy;
    renderActivity(state);
    renderWorlds(state);
    renderConsole(state);
    renderPlayers(state);
    renderMods(state);
    renderAccess(state);
    var up = canAct && !!host;
    $("host-upload").classList.toggle("hidden", !up);
    var nw = canAct && !!host;
    $("new-world").classList.toggle("hidden", !nw);
    if (nw && nwHostId !== host.host_id) {
      nwHostId = host.host_id;
      buildNewWorldForm();
    }
    if (nw && nwForm) $("nw-create").disabled = creatingWorld || !nwHostOk();
    if (up) {
      fillUploadInstances(state);
      $("up-btn").disabled = uploading || !$("up-world").value;
    }
    serverPill(state);
    applyView();
  }

  $("host-run-btn").addEventListener("click", function () {
    var parts = $("host-pack").value.split("|");
    var label = $("host-pack").options[$("host-pack").selectedIndex].text;
    var hosts = (lastState && lastState.hosts) || [];
    if (!hosts.length) return;
    confirmWithPlayers(hosts[0].host_id, "Run " + label + " on the server? The server restarts with that pack.").then(function (ok) {
      if (ok) hostAction(hosts[0].host_id, "sync", parts[0], parseInt(parts[1], 10) || 0);
    });
  });

  // render redraws from the last state. It reads the sort, filter and search controls, so
  // changing a control or typing needs no request.
  function render() {
    if (!lastState) return;
    keepFocus(function () {
      renderSynced(lastState);
      renderLocal(lastState);
      renderRemote(lastState);
      renderServer(lastState);
      renderActivityLog(lastState);
    });
  }

  // ---- Routing: #/packs, #/pack?<query> for one pack, and #/server/<sub> for the server tabs. The last
  // route is remembered for the next open, except the pack page.

  function parseRoute(hash) {
    var raw = String(hash || "").replace(/^#/, "");
    var cut = raw.indexOf("?");
    var parts = (cut === -1 ? raw : raw.slice(0, cut)).split("/").filter(Boolean);
    var query = cut === -1 ? "" : raw.slice(cut);
    if (parts[0] === "pack" && /^\?(pack_id|instance|pc_id)=/.test(query)) {
      return { view: "pack", sub: "", query: query };
    }
    if (parts[0] === "server") {
      return { view: "server", sub: SERVER_SUBS.indexOf(parts[1]) !== -1 ? parts[1] : "overview", query: "" };
    }
    if (parts[0] === "activity") return { view: "activity", sub: "", query: "" };
    return { view: "packs", sub: "", query: "" };
  }

  function routeHash(r) {
    if (r.view === "pack") return "#/pack" + r.query;
    if (r.view === "server") return "#/server/" + r.sub;
    return r.view === "activity" ? "#/activity" : "#/packs";
  }

  function readRoute() {
    try { return window.localStorage.getItem(ROUTE_KEY) || ""; } catch (e) { return ""; }
  }

  function writeRoute(hash) {
    try { window.localStorage.setItem(ROUTE_KEY, hash); } catch (e) { /* Blocked storage: the route is not remembered. */ }
  }

  function markCurrent(a, on) {
    if (on) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }

  // applyView shows the active view, sub-tab and pane, and the header controls that belong to the Packs view.
  function applyView() {
    var server = route.view === "server";
    var activity = route.view === "activity";
    var packs = route.view === "packs";
    var pack = route.view === "pack";
    var host = primaryHost(lastState);
    $("view-packs").classList.toggle("hidden", !packs);
    $("view-pack").classList.toggle("hidden", !pack);
    $("view-server").classList.toggle("hidden", !server);
    $("view-activity").classList.toggle("hidden", !activity);
    $("search-wrap").classList.toggle("hidden", !packs);
    $("check-now").classList.toggle("hidden", !packs);
    markCurrent($("tab-packs"), packs || pack);
    markCurrent($("tab-server"), server);
    markCurrent($("tab-activity"), activity);
    Array.prototype.forEach.call(document.querySelectorAll("#sub-tabs a"), function (a) {
      markCurrent(a, server && a.dataset.sub === route.sub);
    });
    Array.prototype.forEach.call(document.querySelectorAll("#view-server [data-pane]"), function (p) {
      p.classList.toggle("hidden", !server || !host || p.dataset.pane !== route.sub);
    });
    var empty = $("host-empty");
    if (server && !lastState) {
      empty.textContent = "Loading…";
      empty.classList.remove("hidden");
    }
  }

  // Each server tab loads its own data once, when it opens (or when the first state arrives).
  var SUB_LOADERS = {
    overview: null,
    worlds: loadWorlds,
    console: function (hostId) { loadConsole(hostId); loadCrashes(hostId); },
    players: function (hostId) { loadPlayers(hostId); loadAccess(hostId); },
    mods: loadMods,
    settings: loadSettings
  };

  function maybeLoad() {
    if (!needLoad || !lastState) return;
    needLoad = false;
    var host = primaryHost(lastState);
    if (route.view !== "server" || !host) return;
    var loader = SUB_LOADERS[route.sub];
    if (loader) loader(host.host_id);
  }

  // refreshActive keeps the open tab current: the console and the players list poll.
  function refreshActive() {
    var host = primaryHost(lastState);
    if (route.view !== "server" || !host) return;
    if (route.sub === "console") loadConsole(host.host_id);
    else if (route.sub === "players") loadPlayers(host.host_id);
  }

  function showRoute(hash) {
    var r = parseRoute(hash);
    var canon = routeHash(r);
    var changed = route.view !== r.view || route.sub !== r.sub || route.query !== r.query;
    route = r;
    if (window.location.hash !== canon) history.replaceState(null, "", canon);
    // The pack page is not remembered as the last route, so a later open does not land on one pack.
    if (r.view !== "pack") writeRoute(canon);
    applyView();
    if (!changed) return;
    if (r.view === "pack") {
      openPackPage(r.query);
      return;
    }
    packSeq++;  // leaving the pack page drops any response still on its way
    needLoad = true;
    maybeLoad();
  }

  function refresh() {
    return api("/api/state").then(function (state) {
      lastState = state;
      canPublish = !!state.can_publish;
      renderBanner(state);
      render();
      if (needLoad) maybeLoad();
      else refreshActive();
    }).catch(function (e) {
      var conn = $("conn");
      conn.textContent = "Offline";
      conn.className = "conn bad";
      conn.title = "Cannot reach Pack Share: " + e.message;
    });
  }

  readOpenPCs();
  readView("synced");
  readView("local");
  PREF_KEYS.synced.fields.forEach(function (f) {
    $(f[1]).addEventListener("change", function () { writeView("synced"); render(); });
  });
  PREF_KEYS.local.fields.forEach(function (f) {
    $(f[1]).addEventListener("change", function () { writeView("local"); render(); });
  });
  $("q").addEventListener("input", render);

  readActFilter();
  Array.prototype.forEach.call(document.querySelectorAll("#act-filter [data-filter]"), function (b) {
    b.addEventListener("click", function () { setActFilter(b.dataset.filter); });
  });

  $("check-now").addEventListener("click", function () {
    api("/api/sync-now", {}).then(function () {
      toast("Checking for updates…");
      setTimeout(refresh, 1500);
    }).catch(function (e) { toast(e.message); });
  });

  // A page opened with no hash goes back to the last route, or to Packs.
  window.addEventListener("hashchange", function () { showRoute(window.location.hash); });
  var startHash = window.location.hash && window.location.hash !== "#" ? window.location.hash : (readRoute() || "#/packs");
  showRoute(startHash);

  refresh();
  setInterval(refresh, 5000);
})();

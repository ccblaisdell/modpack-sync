package desktop

import (
	"embed"
	"encoding/json"
	"errors"
	"github.com/ccblaisdell/modpack-sync/internal/icon"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// webFiles holds the UI: web/index.html, web/app.css and web/app.js.
//
//go:embed web
var webFiles embed.FS

// staticTypes maps the file extensions /static/ serves to their Content-Type.
var staticTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
}

// indexHTML is the page served at /.
var indexHTML = mustReadWeb("index.html")

func mustReadWeb(name string) []byte {
	b, err := fs.ReadFile(webFiles, "web/"+name)
	if err != nil {
		panic(err) // embedded at build time, so it cannot be missing
	}
	return b
}

// WebFS returns the UI folder (index.html, app.css, app.js) for the preview tool.
func WebFS() fs.FS {
	sub, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err) // "web" is embedded above, so this cannot fail
	}
	return sub
}

// Addr is where the UI listens. It is loopback only, so only this PC can reach it.
const Addr = "127.0.0.1:47800"

// DefaultHosts are the Host header values the real UI accepts.
func DefaultHosts() []string {
	return []string{"127.0.0.1:47800", "localhost:47800"}
}

// maxBodyBytes caps the JSON body of a POST.
const maxBodyBytes = 64 << 10

// requestHeader must be sent on every POST. A browser cannot send it cross-site
// without a CORS preflight, which this server never grants.
const requestHeader = "X-PackShare"

type uiHandler struct {
	svc     *Service
	hosts   map[string]bool
	origins map[string]bool
	mux     *http.ServeMux
}

// Handler serves the UI page and its JSON API. hosts are the Host header values
// it accepts, such as "127.0.0.1:47800". Requests with any other Host (DNS
// rebinding) are refused. POSTs must carry the X-PackShare: 1 header, and an
// Origin header, if sent, must be one of hosts' own origins.
func Handler(svc *Service, hosts ...string) http.Handler {
	h := &uiHandler{svc: svc, hosts: map[string]bool{}, origins: map[string]bool{}, mux: http.NewServeMux()}
	for _, host := range hosts {
		h.hosts[host] = true
		h.origins["http://"+host] = true
	}
	h.mux.HandleFunc("GET /{$}", h.index)
	h.mux.HandleFunc("GET /static/{name}", h.static)
	h.mux.HandleFunc("GET /favicon.png", favicon)
	h.mux.HandleFunc("GET /api/state", h.state)
	h.mux.HandleFunc("GET /api/details", h.details)
	h.mux.HandleFunc("GET /api/icon", h.icon)
	h.mux.HandleFunc("POST /api/publish", h.guard(h.publish))
	h.mux.HandleFunc("POST /api/unshare", h.guard(h.unshare))
	h.mux.HandleFunc("POST /api/reveal", h.guard(h.reveal))
	h.mux.HandleFunc("POST /api/sync-now", h.guard(h.syncNow))
	h.mux.HandleFunc("POST /api/request-publish", h.guard(h.requestPublish))
	h.mux.HandleFunc("POST /api/host/action", h.guard(h.hostAction))
	h.mux.HandleFunc("GET /api/host/worlds", h.hostWorlds)
	h.mux.HandleFunc("POST /api/host/activate", h.guard(h.hostActivate))
	h.mux.HandleFunc("POST /api/host/delete-world", h.guard(h.hostDeleteWorld))
	h.mux.HandleFunc("POST /api/host/upload", h.guard(h.hostUpload))
	h.mux.HandleFunc("GET /api/local-worlds", h.localWorlds)
	h.mux.HandleFunc("POST /api/host/command", h.guard(h.hostCommand))
	h.mux.HandleFunc("GET /api/host/console", h.hostConsole)
	h.mux.HandleFunc("GET /api/host/players", h.hostPlayers)
	h.mux.HandleFunc("GET /api/host/mods", h.hostMods)
	h.mux.HandleFunc("POST /api/host/mods/exclude", h.guard(h.hostSetExcluded))
	h.mux.HandleFunc("GET /api/host/access", h.hostAccess)
	h.mux.HandleFunc("POST /api/host/access", h.guard(h.hostAccessChange))
	h.mux.HandleFunc("POST /api/host/backup", h.guard(h.hostBackup))
	h.mux.HandleFunc("POST /api/host/restore", h.guard(h.hostRestore))
	h.mux.HandleFunc("GET /api/host/crash-reports", h.hostCrashList)
	h.mux.HandleFunc("GET /api/host/crash-report", h.hostCrashRead)
	h.mux.HandleFunc("GET /api/host/properties", h.hostPropertiesGet)
	h.mux.HandleFunc("POST /api/host/properties", h.guard(h.hostPropertiesSet))
	h.mux.HandleFunc("GET /api/host/schedule", h.hostScheduleGet)
	h.mux.HandleFunc("POST /api/host/schedule", h.guard(h.hostScheduleSet))
	h.mux.HandleFunc("POST /api/host/follow", h.guard(h.hostFollowSet))
	h.mux.HandleFunc("GET /api/host/new-world-options", h.hostNewWorldOptions)
	h.mux.HandleFunc("POST /api/host/new-world", h.guard(h.hostNewWorld))
	h.mux.HandleFunc("GET /api/pack-page", h.packPage)
	h.mux.HandleFunc("POST /api/pack-description", h.guard(h.packDescription))
	h.mux.HandleFunc("POST /api/pack-comment", h.guard(h.packComment))
	h.mux.HandleFunc("POST /api/pack-comment-delete", h.guard(h.packCommentDelete))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.hosts[r.Host] {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		h.mux.ServeHTTP(w, r)
	})
}

// guard refuses POSTs that a web page on another site could have sent.
func (h *uiHandler) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(requestHeader) != "1" {
			writeError(w, http.StatusForbidden, "missing "+requestHeader+" header")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !h.origins[origin] {
			writeError(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		next(w, r)
	}
}

func (h *uiHandler) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(indexHTML)
}

// static serves app.css and app.js from web/. Other names, and any name with a
// path separator or "..", get a 404.
func (h *uiHandler) static(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ct, ok := staticTypes[path.Ext(name)]
	if !ok || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(webFiles, "web/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

func (h *uiHandler) state(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.svc.State(r.Context()))
}

// details describes one pack: ?instance=<launcher/name> for this PC, ?pc_id=&instance=
// for another PC, or ?pack_id= for a shared pack.
func (h *uiHandler) details(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dq := DetailQuery{Instance: q.Get("instance"), PCID: q.Get("pc_id"), PackID: q.Get("pack_id")}
	if dq.Instance == "" && dq.PackID == "" {
		writeError(w, http.StatusBadRequest, "instance or pack_id is required")
		return
	}
	d, err := h.svc.Details(r.Context(), dq)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// icon serves one local instance's icon image. The UI asks only for instances
// whose state says they have one; anything else gets a 404.
func (h *uiHandler) icon(w http.ResponseWriter, r *http.Request) {
	instance := r.URL.Query().Get("instance")
	if instance == "" {
		http.Error(w, "instance is required", http.StatusBadRequest)
		return
	}
	b, ct, err := h.svc.Icon(instance)
	if err != nil {
		http.Error(w, "no icon", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

func (h *uiHandler) publish(w http.ResponseWriter, r *http.Request) {
	var req PublishRequest
	if !decodeBody(w, r, &req) {
		return
	}
	res, err := h.svc.Publish(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) unshare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID string `json:"pack_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	u, err := h.svc.Unshare(r.Context(), req.PackID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": u.Name})
}

func (h *uiHandler) reveal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.Reveal(req.Path); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostWorlds(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostWorldList(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostActivate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
		World  string `json:"world"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostActivate(r.Context(), req.HostID, req.World); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (h *uiHandler) hostDeleteWorld(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
		World  string `json:"world"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostDeleteWorld(r.Context(), req.HostID, req.World); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostNewWorldOptions(w http.ResponseWriter, r *http.Request) {
	raw, err := h.svc.HostNewWorldOptions(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, raw)
}

func (h *uiHandler) hostNewWorld(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string          `json:"host_id"`
		Spec   json.RawMessage `json:"spec"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostCreateWorld(r.Context(), req.HostID, req.Spec); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (h *uiHandler) hostUpload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID   string `json:"host_id"`
		Instance string `json:"instance"`
		World    string `json:"world"`
		Name     string `json:"name"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostUploadWorld(r.Context(), req.HostID, req.Instance, req.World, req.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (h *uiHandler) hostCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID  string `json:"host_id"`
		Command string `json:"command"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	out, err := h.svc.HostCommand(r.Context(), req.HostID, req.Command)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": out})
}

func (h *uiHandler) hostConsole(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if lines <= 0 {
		lines = 200
	}
	text, err := h.svc.HostConsole(r.Context(), r.URL.Query().Get("host_id"), lines, r.URL.Query().Get("q"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (h *uiHandler) hostPlayers(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostPlayerList(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostMods(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostMods(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostSetExcluded(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID   string `json:"host_id"`
		Path     string `json:"path"`
		Excluded bool   `json:"excluded"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostSetExcluded(r.Context(), req.HostID, req.Path, req.Excluded); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostAccess(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostAccess(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostAccessChange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostAccessChange(r.Context(), req.HostID, req.Action, req.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostBackupNow(r.Context(), req.HostID); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (h *uiHandler) hostRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
		Name   string `json:"name"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostRestoreBackup(r.Context(), req.HostID, req.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (h *uiHandler) hostCrashList(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.HostCrashList(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *uiHandler) hostCrashRead(w http.ResponseWriter, r *http.Request) {
	text, err := h.svc.HostCrashRead(r.Context(), r.URL.Query().Get("host_id"), r.URL.Query().Get("name"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (h *uiHandler) hostPropertiesGet(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostPropertiesGet(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostPropertiesSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string            `json:"host_id"`
		Values map[string]string `json:"values"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostPropertiesSet(r.Context(), req.HostID, req.Values); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostScheduleGet(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.HostScheduleGet(r.Context(), r.URL.Query().Get("host_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *uiHandler) hostScheduleSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID  string `json:"host_id"`
		Enabled bool   `json:"enabled"`
		At      string `json:"at"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostScheduleSet(r.Context(), req.HostID, HostSchedule{Enabled: req.Enabled, At: req.At}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) hostFollowSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID string `json:"host_id"`
		Follow bool   `json:"follow"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostSetFollow(r.Context(), req.HostID, req.Follow); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *uiHandler) localWorlds(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.LocalWorlds(r.URL.Query().Get("instance"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *uiHandler) hostAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HostID  string `json:"host_id"`
		Op      string `json:"op"`
		PackID  string `json:"pack_id"`
		Version int    `json:"version"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.HostAction(r.Context(), req.HostID, req.Op, req.PackID, req.Version); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (h *uiHandler) requestPublish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PCID     string `json:"pc_id"`
		Instance string `json:"instance"`
		Note     string `json:"note"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	res, err := h.svc.RequestPublish(r.Context(), req.PCID, req.Instance, req.Note)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (h *uiHandler) syncNow(w http.ResponseWriter, r *http.Request) {
	h.svc.SyncNow()
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// packPage loads a shared pack's description, comments and changelog for the pack page.
func (h *uiHandler) packPage(w http.ResponseWriter, r *http.Request) {
	page, err := h.svc.PackPage(r.Context(), r.URL.Query().Get("pack_id"))
	if err != nil {
		writePackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *uiHandler) packDescription(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID string `json:"pack_id"`
		Text   string `json:"text"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	d, err := h.svc.SetPackDescription(r.Context(), req.PackID, req.Text)
	if err != nil {
		writePackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *uiHandler) packComment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID string `json:"pack_id"`
		Text   string `json:"text"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	c, err := h.svc.AddPackComment(r.Context(), req.PackID, req.Text)
	if err != nil {
		writePackError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *uiHandler) packCommentDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID string `json:"pack_id"`
		ID     int64  `json:"id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if err := h.svc.DeletePackComment(r.Context(), req.PackID, req.ID); err != nil {
		writePackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// writePackError answers a pack page error: 400 for a bad request, 502 when the
// Pack Share server could not do what was asked.
func writePackError(w http.ResponseWriter, err error) {
	var in *inputError
	if errors.As(err, &in) {
		writeError(w, http.StatusBadRequest, in.msg)
		return
	}
	writeError(w, http.StatusBadGateway, err.Error())
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad JSON body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// favicon serves the Pack Share logo, which the app window uses as its icon.
func favicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(icon.PNG(256))
}

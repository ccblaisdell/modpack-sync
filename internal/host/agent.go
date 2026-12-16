package host

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// Reporter sends host status to the Pack Share server. *client.Pool implements it.
type Reporter interface {
	PutHost(ctx context.Context, hostID string, rep client.HostReport) (client.HostRecord, error)
}

// operationTimeout bounds one sync, start, stop or restart.
const operationTimeout = 20 * time.Minute

// Agent serves the host API and reports status. It runs one operation at a
// time, because each one stops, swaps or starts the same server.
type Agent struct {
	Host   *Host
	HostID string // name on the Pack Share server, e.g. "mbp2015"
	Name   string // display name, e.g. "Minecraft (MBP)"
	URL    string // where PC apps reach this API
	Token  string // publish token; required for every write
	Report Reporter
	Log    *slog.Logger

	mu      sync.Mutex
	busy    string
	lastErr string
	wg      sync.WaitGroup

	metrics   Metrics
	watch     watch
	eventOnce sync.Once      // loads the saved event feed once; see OpenEventLog
	pending   *pendingUpdate // a newer version waiting to be applied
}

// Handler returns the HTTP API:
//
//	GET  /api/status                  host state, busy operation, last error (open)
//	POST /api/sync {pack_id, version} run a pack (token)
//	POST /api/start                   start the server (token)
//	POST /api/stop                    stop the server (token)
//	POST /api/restart                 restart the server (token)
//	GET  /api/worlds                  saved worlds of the running pack (open)
//	PUT  /api/worlds/{name}           upload a world zip; ?overwrite=1 replaces (token)
//	POST /api/worlds/{name}/activate  switch to a saved world (token)
//	DELETE /api/worlds/{name}         back up and delete a saved world (token)
//	GET  /api/worlds/new-options      choices for the New world form (open)
//	POST /api/worlds {NewWorldSpec}   create a new world and switch to it (token)
//	GET  /api/worlds/{name}/download  zip of a saved world (open)
//	GET  /api/backups                 backup archives (open)
//	POST /api/command {command}       run a server console command, returns the reply (token)
//	GET  /api/console?lines=N         recent server log (token)
//	GET  /api/players                 players online (open)
//	POST /api/backups/now            back up the running world now (token)
//	POST /api/backups/{name}/restore unpack a backup as a new saved world (token)
//	GET  /api/crash-reports           server crash reports (token)
//	GET  /api/crash-reports/{name}    one crash report's text (token)
//	GET  /api/properties              editable server settings and their rules (open)
//	PUT  /api/properties {values}     change them; applies at the next start (token)
//	GET  /api/follow                  whether the pack follows new versions (open)
//	PUT  /api/follow {follow}         follow new versions or pin the version (token)
//	GET  /api/schedule                daily restart settings (open)
//	PUT  /api/schedule {enabled, at} change them (token)
//	GET  /api/metrics                 latest server and machine sample (open)
//	GET  /api/events?since=ID         alerts after ID (open)
//	GET  /api/access                  whitelist, ops and bans (open)
//	POST /api/access {action, name}   whitelist_add, whitelist_remove, op, deop, ban, pardon (token)
//	GET  /api/mods                    mods of the running pack and whether they are excluded (open)
//	POST /api/mods/exclude {path, excluded}  change the server copy at the next sync (token)
//
// Writes return 202 while the operation runs in the background, or 409 if another is running.
func (a *Agent) Handler() http.Handler {
	a.OpenEventLog()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", a.handleStatus)
	mux.HandleFunc("POST /api/sync", a.write(a.handleSync))
	mux.HandleFunc("POST /api/start", a.write(a.simple("start", "started the server", a.Host.Start)))
	mux.HandleFunc("POST /api/stop", a.write(a.simple("stop", "stopped the server", a.Host.Stop)))
	mux.HandleFunc("POST /api/restart", a.write(a.simple("restart", "restarted the server", a.restart)))
	mux.HandleFunc("GET /api/worlds", a.handleWorlds)
	mux.HandleFunc("PUT /api/worlds/{name}", a.write(a.handleUpload))
	mux.HandleFunc("POST /api/worlds/{name}/activate", a.write(a.handleActivate))
	mux.HandleFunc("DELETE /api/worlds/{name}", a.write(a.handleWorldDelete))
	mux.HandleFunc("GET /api/worlds/new-options", a.handleNewWorldOptions)
	mux.HandleFunc("POST /api/worlds", a.write(a.handleNewWorld))
	mux.HandleFunc("GET /api/worlds/{name}/download", a.handleDownload)
	mux.HandleFunc("GET /api/backups", a.handleBackups)
	mux.HandleFunc("POST /api/command", a.write(a.handleCommand))
	mux.HandleFunc("GET /api/console", a.write(a.handleConsole))
	mux.HandleFunc("GET /api/players", a.handlePlayers)
	mux.HandleFunc("POST /api/backups/now", a.write(func(w http.ResponseWriter, r *http.Request) {
		a.start("backup", requestActor(r), fixed("backed up the running world", func(ctx context.Context) error {
			_, err := a.Host.ScheduledBackup(ctx)
			return err
		}), w)
	}))
	mux.HandleFunc("POST /api/backups/{name}/restore", a.write(a.handleRestore))
	mux.HandleFunc("GET /api/crash-reports", a.write(a.handleCrashList))
	mux.HandleFunc("GET /api/crash-reports/{name}", a.write(a.handleCrashRead))
	mux.HandleFunc("GET /api/properties", a.handleProperties)
	mux.HandleFunc("PUT /api/properties", a.write(a.handlePropertiesPut))
	mux.HandleFunc("GET /api/follow", a.handleFollowGet)
	mux.HandleFunc("PUT /api/follow", a.write(a.handleFollowPut))
	mux.HandleFunc("GET /api/schedule", a.handleScheduleGet)
	mux.HandleFunc("PUT /api/schedule", a.write(a.handleSchedulePut))
	mux.HandleFunc("GET /api/metrics", a.handleMetrics)
	mux.HandleFunc("GET /api/events", a.handleEvents)
	mux.HandleFunc("GET /api/access", a.handleAccess)
	mux.HandleFunc("POST /api/access", a.write(a.handleAccessChange))
	mux.HandleFunc("GET /api/mods", a.handleMods)
	mux.HandleFunc("POST /api/mods/exclude", a.write(a.handleExclude))
	return mux
}

// Wait blocks until background operations finish. Used by tests and shutdown.
func (a *Agent) Wait() { a.wg.Wait() }

type statusBody struct {
	HostID    string `json:"host_id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	State     State  `json:"state"`
	Container string `json:"container"`
}

func (a *Agent) current(r *http.Request) (statusBody, error) {
	a.mu.Lock()
	busy, lastErr := a.busy, a.lastErr
	a.mu.Unlock()
	st, err := a.Host.Status(r.Context())
	if err != nil {
		return statusBody{}, err
	}
	return statusBody{
		HostID: a.HostID, Name: a.Name, URL: a.URL,
		Busy: busy, LastError: lastErr,
		State: st.State, Container: st.Container,
	}, nil
}

func (a *Agent) handleStatus(w http.ResponseWriter, r *http.Request) {
	body, err := a.current(r)
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, body)
}

// write checks the token, then runs the handler.
func (a *Agent) write(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="packshare-host"`)
			writeHostError(w, http.StatusUnauthorized, "missing or wrong token")
			return
		}
		next(w, r)
	}
}

func (a *Agent) authorized(r *http.Request) bool {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) || a.Token == "" {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimPrefix(h, prefix)))
	want := sha256.Sum256([]byte(a.Token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

type syncRequest struct {
	PackID  string `json:"pack_id"`
	Version int    `json:"version"`
}

func (a *Agent) handleSync(w http.ResponseWriter, r *http.Request) {
	var req syncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if !manifest.ValidPackID(req.PackID) {
		writeHostError(w, http.StatusBadRequest, "pack_id is not valid")
		return
	}
	if req.Version < 0 {
		writeHostError(w, http.StatusBadRequest, "version must not be negative")
		return
	}
	a.start("sync "+req.PackID, requestActor(r), func(ctx context.Context) (string, error) {
		s, err := a.Host.Sync(ctx, req.PackID, req.Version)
		return syncText(req.PackID, s), err
	}, w)
}

// simple wraps a Host method that takes no arguments. text is the event text, after the actor's name.
func (a *Agent) simple(name, text string, fn func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.start(name, requestActor(r), fixed(text, fn), w)
	}
}

func (a *Agent) restart(ctx context.Context) error {
	if err := a.Host.Stop(ctx); err != nil {
		return err
	}
	return a.Host.Start(ctx)
}

// claim takes the single operation slot. It returns false if another operation is running.
func (a *Agent) claim(op string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy != "" {
		return false
	}
	a.busy = op
	a.lastErr = ""
	return true
}

// finish releases the slot and reports the outcome.
func (a *Agent) finish(op string, err error) {
	a.mu.Lock()
	a.busy = ""
	if err != nil {
		a.lastErr = err.Error()
	}
	a.mu.Unlock()
	if err != nil {
		a.logger().Error("operation failed", "op", op, "err", err)
	} else {
		a.logger().Info("operation done", "op", op)
	}
	a.ReportNow(context.Background())
}

// start runs fn in the background if no other operation is running. fn returns
// the event text for actor, which is recorded when the operation finishes.
func (a *Agent) start(op, actor string, fn func(context.Context) (string, error), w http.ResponseWriter) {
	if !a.claim(op) {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
		defer cancel()
		text, err := fn(ctx)
		a.watch.noteOp(a.now())
		a.recordAction(actor, text, err)
		a.finish(op, err)
	}()
	writeHostJSON(w, http.StatusAccepted, map[string]string{"started": op})
}

func (a *Agent) handleWorlds(w http.ResponseWriter, r *http.Request) {
	s, worlds, err := a.Host.ListWorlds()
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{
		"pack_id": s.PackID,
		"active":  activeLevel(s),
		"worlds":  worlds,
	})
}

// handleUpload saves a world zip. It runs in the request, under the operation
// slot, because the file is stored before the answer goes back.
func (a *Agent) handleUpload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := ValidWorldName(name); err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	overwrite := r.URL.Query().Get("overwrite") == "1"
	op := "upload " + name
	if !a.claim(op) {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	err := a.saveUpload(w, r, name, overwrite)
	a.recordAction(requestActor(r), "uploaded world "+name, err)
	a.finish(op, err)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrWorldExists), errors.Is(err, ErrWorldActive):
			status = http.StatusConflict
		case errors.Is(err, ErrNotWorld), errors.Is(err, ErrBadZip), errors.Is(err, ErrNoPack):
			status = http.StatusUnprocessableEntity
		case errors.Is(err, errTooLarge):
			status = http.StatusRequestEntityTooLarge
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusCreated, map[string]string{"name": name})
}

var errTooLarge = errors.New("the upload is larger than 4 GiB")

// saveUpload stores the request body in the incoming folder and imports it.
func (a *Agent) saveUpload(w http.ResponseWriter, r *http.Request, name string, overwrite bool) error {
	if err := os.MkdirAll(a.Host.incomingDir(), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(a.Host.incomingDir(), "upload-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	body := http.MaxBytesReader(w, r.Body, maxUploadBytes)
	_, err = io.Copy(tmp, body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errTooLarge
		}
		return err
	}
	return a.Host.ImportWorld(name, tmp.Name(), overwrite)
}

func (a *Agent) handleActivate(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := ValidWorldName(name); err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.start("activate "+name, requestActor(r), fixed("switched the server to world "+name, func(ctx context.Context) error {
		return a.Host.Activate(ctx, name)
	}), w)
}

// handleWorldDelete deletes a saved world. Like handleUpload, it runs in the request
// under the operation slot, so the answer says whether the delete happened.
func (a *Agent) handleWorldDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := ValidWorldName(name); err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	op := "delete " + name
	if !a.claim(op) {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	err := a.Host.DeleteWorld(name)
	a.recordAction(requestActor(r), "deleted world "+name, err)
	a.finish(op, err)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrNoWorld):
			status = http.StatusNotFound
		case errors.Is(err, ErrWorldActive):
			status = http.StatusConflict
		case errors.Is(err, ErrNoPack):
			status = http.StatusUnprocessableEntity
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

// handleNewWorldOptions lists what the New world form offers. It changes nothing.
func (a *Agent) handleNewWorldOptions(w http.ResponseWriter, r *http.Request) {
	writeHostJSON(w, http.StatusOK, a.Host.NewWorldOptions())
}

// handleNewWorld checks the spec in the request, then creates the world in the background.
// Conflicts are answered now, so the caller does not have to read the activity log.
func (a *Agent) handleNewWorld(w http.ResponseWriter, r *http.Request) {
	var spec NewWorldSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&spec); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if err := spec.Validate(); err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.Host.CheckNewWorld(spec); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrWorldExists), errors.Is(err, ErrWorldActive):
			status = http.StatusConflict
		case errors.Is(err, ErrNoPack), errors.Is(err, errNoSettings):
			status = http.StatusUnprocessableEntity
		}
		writeHostError(w, status, err.Error())
		return
	}
	a.start("create world "+spec.Name, requestActor(r), func(ctx context.Context) (string, error) {
		text, err := a.Host.CreateWorld(ctx, spec)
		if text == "" {
			// Failed before the world was made; the log reads "tried to create", not "created".
			text = "tried to create world " + spec.Name
		}
		return text, err
	}, w)
}

// handleDownload streams a saved world as a zip. Downloading the running world
// saves its live files first, so it takes the operation slot for the download.
// Errors that come before any bytes are sent get a proper status code.
func (a *Agent) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := ValidWorldName(name); err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	s, err := LoadState(a.Host.stateFile())
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if name != activeLevel(s) {
		a.sendDownload(w, r, name)
		return
	}
	op := "download " + name
	if !a.claim(op) {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	a.finish(op, a.sendDownload(w, r, name))
}

// sendDownload writes the zip for name to w and returns the download's error.
func (a *Agent) sendDownload(w http.ResponseWriter, r *http.Request, name string) error {
	cw := &countingWriter{w: w}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.zip"`)
	err := a.Host.DownloadWorld(r.Context(), name, cw)
	if err == nil {
		return nil
	}
	if cw.n == 0 {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNoWorld) || errors.Is(err, ErrNoPack) {
			status = http.StatusNotFound
		}
		writeHostError(w, status, err.Error())
		return err
	}
	a.logger().Error("download interrupted", "world", name, "err", err)
	return err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (a *Agent) handleBackups(w http.ResponseWriter, r *http.Request) {
	list, err := a.Host.ListBackups()
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, list)
}

// ReportNow sends the current status to the Pack Share server, if one is set.
func (a *Agent) ReportNow(ctx context.Context) {
	if a.Report == nil {
		return
	}
	a.mu.Lock()
	busy, lastErr := a.busy, a.lastErr
	a.mu.Unlock()
	st, err := a.Host.Status(ctx)
	if err != nil {
		a.logger().Warn("status for report failed", "err", err)
		return
	}
	rep := client.HostReport{
		Name:      a.Name,
		URL:       a.URL,
		State:     st.Container,
		Busy:      busy,
		LastError: lastErr,
		PackID:    st.State.PackID,
		Version:   st.State.Version,
		PackName:  st.State.Name,
		World:     activeLevel(st.State),
	}
	if _, err := a.Report.PutHost(ctx, a.HostID, rep); err != nil {
		a.logger().Warn("report to Pack Share server failed", "err", err)
	}
}

// ReportLoop reports status every interval until ctx is done.
func (a *Agent) ReportLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	a.ReportNow(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.ReportNow(ctx)
		}
	}
}

func (a *Agent) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func writeHostJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeHostError(w http.ResponseWriter, status int, msg string) {
	writeHostJSON(w, status, map[string]string{"error": msg})
}

// ErrNoToken is returned when an agent is started without a token.
var ErrNoToken = errors.New("packshare-host needs a publish token to accept commands")

// CheckToken reports an error if the agent could not authorize any write.
func (a *Agent) CheckToken() error {
	if a.Token == "" {
		return ErrNoToken
	}
	return nil
}

func (a *Agent) handleCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	out, err := a.Host.Command(r.Context(), req.Command)
	a.recordAction(requestActor(r), commandText(req.Command), err)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotRunning) {
			status = http.StatusConflict
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]string{"output": out})
}

func (a *Agent) handleConsole(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	text, err := a.Host.Console(r.Context(), lines)
	if err != nil {
		writeHostError(w, http.StatusConflict, err.Error())
		return
	}
	if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q"))); q != "" {
		var keep []string
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(strings.ToLower(line), q) {
				keep = append(keep, line)
			}
		}
		text = strings.Join(keep, "\n")
	}
	writeHostJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (a *Agent) handlePlayers(w http.ResponseWriter, r *http.Request) {
	names, err := a.Host.Players(r.Context())
	if err != nil {
		writeHostError(w, http.StatusConflict, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"count": len(names), "players": names})
}

func (a *Agent) handleMods(w http.ResponseWriter, r *http.Request) {
	s, mods, err := a.Host.ListMods()
	if err != nil {
		writeHostError(w, http.StatusConflict, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"pack_id": s.PackID, "version": s.Version, "mods": mods})
}

func (a *Agent) handleExclude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path     string `json:"path"`
		Excluded bool   `json:"excluded"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	err := a.Host.SetExcluded(req.Path, req.Excluded)
	a.recordAction(requestActor(r), excludeText(req.Path, req.Excluded), err)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNoPack) {
			status = http.StatusConflict
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *Agent) handleAccess(w http.ResponseWriter, r *http.Request) {
	acc, err := a.Host.ListAccess()
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, acc)
}

func (a *Agent) handleAccessChange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	out, err := a.Host.ChangeAccess(r.Context(), req.Action, req.Name)
	a.recordAction(requestActor(r), accessText(req.Action, cleanText(req.Name, maxNameChars)), err)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotRunning) {
			status = http.StatusConflict
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]string{"output": out})
}

func (a *Agent) handleMetrics(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	m := a.metrics
	a.mu.Unlock()
	writeHostJSON(w, http.StatusOK, m)
}

func (a *Agent) handleEvents(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.Atoi(r.URL.Query().Get("since"))
	writeHostJSON(w, http.StatusOK, a.watch.since(since))
}

func (a *Agent) now() time.Time {
	if a.Host.Now != nil {
		return a.Host.Now()
	}
	return time.Now().UTC()
}

func (a *Agent) handleRestore(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	op := "restore " + name
	if !a.claim(op) {
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	world, err := a.Host.RestoreBackup(name)
	if err != nil {
		a.recordAction(requestActor(r), "restored backup "+cleanText(name, maxNameChars), err)
	} else {
		a.recordAction(requestActor(r), "restored a backup as world "+cleanText(world, maxNameChars), nil)
	}
	a.finish(op, err)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrNoBackup):
			status = http.StatusNotFound
		case errors.Is(err, ErrBadArchive), errors.Is(err, ErrNotWorld), errors.Is(err, ErrNoPack):
			status = http.StatusUnprocessableEntity
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusCreated, map[string]string{"world": world})
}

// BackupLoop takes a scheduled backup when the newest one is older than ScheduledEvery.
// It checks every hour and skips while another operation is running.
func (a *Agent) BackupLoop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if a.Host.BackupDue(ScheduledEvery) {
			a.mu.Lock()
			idle := a.busy == ""
			a.mu.Unlock()
			if idle {
				op := "scheduled backup"
				if a.claim(op) {
					_, err := a.Host.ScheduledBackup(ctx)
					if err != nil && errors.Is(err, ErrNoWorldYet) {
						err = nil // nothing to back up yet is not a failure
					}
					a.finish(op, err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Agent) handleCrashList(w http.ResponseWriter, r *http.Request) {
	list, err := a.Host.ListCrashReports()
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, list)
}

func (a *Agent) handleCrashRead(w http.ResponseWriter, r *http.Request) {
	text, err := a.Host.ReadCrashReport(r.PathValue("name"))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNoCrashReport) {
			status = http.StatusNotFound
		}
		writeHostError(w, status, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]string{"text": text})
}

func (a *Agent) handleProperties(w http.ResponseWriter, r *http.Request) {
	values, err := a.Host.ReadProperties()
	if err != nil {
		writeHostError(w, http.StatusConflict, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"specs": EditableProperties, "values": values})
}

func (a *Agent) handlePropertiesPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Values map[string]string `json:"values"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	err := a.Host.SetProperties(req.Values)
	a.recordAction(requestActor(r), propertiesText(req.Values), err)
	if err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"ok": true, "applies": "at the next start"})
}

func (a *Agent) handleScheduleGet(w http.ResponseWriter, r *http.Request) {
	s, err := a.Host.LoadSchedule()
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, s)
}

func (a *Agent) handleSchedulePut(w http.ResponseWriter, r *http.Request) {
	var req Schedule
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	err := a.Host.SaveSchedule(req)
	a.recordAction(requestActor(r), scheduleText(req), err)
	if err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, req)
}

func (a *Agent) handleFollowGet(w http.ResponseWriter, r *http.Request) {
	s, err := LoadState(a.Host.stateFile())
	if err != nil {
		writeHostError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"pack_id": s.PackID, "follow": s.PackID == "" || a.Host.FollowEnabled(s.PackID)})
}

func (a *Agent) handleFollowPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Follow bool `json:"follow"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeHostError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	s, err := LoadState(a.Host.stateFile())
	if err != nil || s.PackID == "" {
		writeHostError(w, http.StatusConflict, "no pack is running yet")
		return
	}
	err = a.Host.SetFollow(s.PackID, req.Follow)
	a.recordAction(requestActor(r), followText(req.Follow), err)
	if err != nil {
		writeHostError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeHostJSON(w, http.StatusOK, map[string]any{"pack_id": s.PackID, "follow": req.Follow})
}

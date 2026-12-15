package host

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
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
}

// Handler returns the HTTP API:
//
//	GET  /api/status                  host state, busy operation, last error (open)
//	POST /api/sync {pack_id, version} run a pack (token)
//	POST /api/start                   start the server (token)
//	POST /api/stop                    stop the server (token)
//	POST /api/restart                 restart the server (token)
//
// Writes return 202 while the operation runs in the background, or 409 if another is running.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", a.handleStatus)
	mux.HandleFunc("POST /api/sync", a.write(a.handleSync))
	mux.HandleFunc("POST /api/start", a.write(a.simple("start", a.Host.Start)))
	mux.HandleFunc("POST /api/stop", a.write(a.simple("stop", a.Host.Stop)))
	mux.HandleFunc("POST /api/restart", a.write(a.simple("restart", a.restart)))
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
	a.start("sync "+req.PackID, func(ctx context.Context) error {
		_, err := a.Host.Sync(ctx, req.PackID, req.Version)
		return err
	}, w)
}

// simple wraps a Host method that takes no arguments.
func (a *Agent) simple(name string, fn func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a.start(name, fn, w)
	}
}

func (a *Agent) restart(ctx context.Context) error {
	if err := a.Host.Stop(ctx); err != nil {
		return err
	}
	return a.Host.Start(ctx)
}

// start runs fn in the background if no other operation is running.
func (a *Agent) start(op string, fn func(context.Context) error, w http.ResponseWriter) {
	a.mu.Lock()
	if a.busy != "" {
		busy := a.busy
		a.mu.Unlock()
		writeHostError(w, http.StatusConflict, "busy: "+busy)
		return
	}
	a.busy = op
	a.lastErr = ""
	a.mu.Unlock()

	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
		defer cancel()
		err := fn(ctx)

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
	}()

	writeHostJSON(w, http.StatusAccepted, map[string]string{"started": op})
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

package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// hostOnlineFor is how recent a host's report must be to count as online. Hosts
// report about once a minute.
const hostOnlineFor = 5 * time.Minute

// hostHTTP calls a host's API. Syncs answer at once and run in the background,
// so this only waits for the request to be accepted.
var hostHTTP = &http.Client{Timeout: 15 * time.Second}

// HostView is one Minecraft host, for the Server panel.
type HostView struct {
	HostID    string    `json:"host_id"`
	Name      string    `json:"name"`
	Online    bool      `json:"online"`
	LastSeen  time.Time `json:"last_seen"`
	State     string    `json:"state"` // docker state: running, exited, absent
	Busy      string    `json:"busy,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	PackID    string    `json:"pack_id,omitempty"`
	PackName  string    `json:"pack_name,omitempty"`
	Version   int       `json:"version,omitempty"`
}

func hostViews(recs []client.HostRecord, now time.Time) []HostView {
	out := []HostView{}
	for _, r := range recs {
		out = append(out, HostView{
			HostID:    r.HostID,
			Name:      r.Name,
			Online:    now.Sub(r.LastSeen) < hostOnlineFor,
			LastSeen:  r.LastSeen,
			State:     r.State,
			Busy:      r.Busy,
			LastError: r.LastError,
			PackID:    r.PackID,
			PackName:  r.PackName,
			Version:   r.Version,
		})
	}
	return out
}

// HostAction sends one command to a host that the Pack Share server lists. The
// UI names the host by ID; the URL and the publish token are never taken from
// the request. op is "sync", "start", "stop" or "restart".
func (s *Service) HostAction(ctx context.Context, hostID, op, packID string, version int) error {
	if s.opts.Config.PublishToken == "" {
		return errors.New("this PC has no publish token; add publish_token to config.json")
	}
	if !manifest.ValidPackID(hostID) {
		return errors.New("host ID is not valid")
	}
	var path string
	var body []byte
	switch op {
	case "sync":
		if !manifest.ValidPackID(packID) {
			return errors.New("pack ID is not valid")
		}
		if version < 0 {
			return errors.New("version must not be negative")
		}
		path = "/api/sync"
		body, _ = json.Marshal(map[string]any{"pack_id": packID, "version": version})
	case "start", "stop", "restart":
		path = "/api/" + op
	default:
		return fmt.Errorf("unknown host action %q", op)
	}

	recs, err := s.cli.ListHosts(ctx)
	if err != nil {
		return errors.New("cannot reach the Pack Share server")
	}
	var rec *client.HostRecord
	for i := range recs {
		if recs[i].HostID == hostID {
			rec = &recs[i]
		}
	}
	if rec == nil {
		return fmt.Errorf("no host named %q", hostID)
	}
	if time.Since(rec.LastSeen) >= hostOnlineFor {
		return fmt.Errorf("%s is offline", rec.Name)
	}
	if !strings.HasPrefix(rec.URL, "http://") && !strings.HasPrefix(rec.URL, "https://") {
		return fmt.Errorf("%s has a bad address", rec.Name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(rec.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.opts.Config.PublishToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hostHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s did not answer: %v", rec.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	var msg struct {
		Error string `json:"error"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if json.Unmarshal(data, &msg) != nil || msg.Error == "" {
		msg.Error = fmt.Sprintf("status %d", resp.StatusCode)
	}
	return fmt.Errorf("%s: %s", rec.Name, msg.Error)
}

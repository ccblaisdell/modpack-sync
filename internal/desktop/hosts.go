package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// hostOnlineFor is how recent a host's report must be to count as online. Hosts
// report about once a minute.
const hostOnlineFor = 5 * time.Minute

// hostHTTP calls a host's API. Commands answer at once and run in the background,
// so these calls only wait for the request to be accepted.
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
	World     string    `json:"world,omitempty"`
	URL       string    `json:"url"`
	// Metrics is the latest sample from the host, when it has been read.
	Metrics *HostMetrics `json:"metrics,omitempty"`
	// Events is the host's recent events, newest first, including joins and leaves.
	Events []HostEvent `json:"events,omitempty"`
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
			World:     r.World,
			URL:       r.URL,
		})
	}
	return out
}

// HostWorld is one saved world on a host.
type HostWorld struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size_bytes"`
	Modified time.Time `json:"modified"`
	Active   bool      `json:"active"`
}

// HostWorlds is a host's saved worlds and its backup archives.
type HostWorlds struct {
	PackID  string      `json:"pack_id"`
	Active  string      `json:"active"`
	Worlds  []HostWorld `json:"worlds"`
	Backups []HostWorld `json:"backups"`
}

// hostTarget finds an online host that the Pack Share server lists. The UI names
// the host by ID; its URL is never taken from the request.
func (s *Service) hostTarget(ctx context.Context, hostID string) (client.HostRecord, error) {
	if !manifest.ValidPackID(hostID) {
		return client.HostRecord{}, errors.New("host ID is not valid")
	}
	recs, err := s.cli.ListHosts(ctx)
	if err != nil {
		return client.HostRecord{}, errors.New("cannot reach the Pack Share server")
	}
	for _, r := range recs {
		if r.HostID != hostID {
			continue
		}
		if time.Since(r.LastSeen) >= hostOnlineFor {
			return r, fmt.Errorf("%s is offline", r.Name)
		}
		if !strings.HasPrefix(r.URL, "http://") && !strings.HasPrefix(r.URL, "https://") {
			return r, fmt.Errorf("%s has a bad address", r.Name)
		}
		if err := s.checkHostURL(hostID, r); err != nil {
			return client.HostRecord{}, err
		}
		return r, nil
	}
	return client.HostRecord{}, fmt.Errorf("no host named %q", hostID)
}

// checkHostURL enforces trust on first use for a host's address. The host token
// must only go to the address this PC first saw, so a registry change to a new
// address is refused until host_urls in config.json is updated by hand. A host
// with no pinned address gets the one the registry gives now, saved to disk when
// SaveConfig is set.
func (s *Service) checkHostURL(hostID string, rec client.HostRecord) error {
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if pinned, ok := s.opts.Config.HostURLs[hostID]; ok {
		if pinned != rec.URL {
			return fmt.Errorf("%s moved from %s to %s; if that is expected, update host_urls in config.json", rec.Name, pinned, rec.URL)
		}
		return nil
	}
	// Copy the map so the caller's Config is not changed under it.
	pins := make(map[string]string, len(s.opts.Config.HostURLs)+1)
	for id, u := range s.opts.Config.HostURLs {
		pins[id] = u
	}
	pins[hostID] = rec.URL
	if s.opts.SaveConfig != nil {
		cfg := s.opts.Config
		cfg.HostURLs = pins
		if err := s.opts.SaveConfig(cfg); err != nil {
			return fmt.Errorf("cannot save the pinned address for %s: %w", rec.Name, err)
		}
	}
	// Only this field is written: other goroutines read the rest of the config.
	s.opts.Config.HostURLs = pins
	return nil
}

// callHost sends one request to a host and returns its response. Writes carry the
// publish token; reads do not. The caller closes the response body.
func (s *Service) callHost(ctx context.Context, rec client.HostRecord, method, path string, body io.Reader, contentType string, write bool, cli *http.Client) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(rec.URL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if write {
		if s.opts.Config.HostToken == "" {
			return nil, errors.New("this PC has no host token; add host_token to config.json")
		}
		req.Header.Set("Authorization", "Bearer "+s.opts.Config.HostToken)
	}
	if name := client.CleanName(s.opts.Config.PCName); name != "" {
		req.Header.Set(client.PCHeader, name)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s did not answer: %v", rec.Name, err)
	}
	return resp, nil
}

// hostError turns a non-2xx host response into an error with the host's message.
func hostError(rec client.HostRecord, resp *http.Response) error {
	var msg struct {
		Error string `json:"error"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if json.Unmarshal(data, &msg) != nil || msg.Error == "" {
		msg.Error = fmt.Sprintf("status %d", resp.StatusCode)
	}
	return fmt.Errorf("%s: %s", rec.Name, msg.Error)
}

// HostAction sends one command to a host. op is "sync", "start", "stop", "restart"
// or "activate". "sync" runs packID at version; "activate" switches to world.
func (s *Service) HostAction(ctx context.Context, hostID, op, packID string, version int) error {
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
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	resp, err := s.callHost(ctx, rec, http.MethodPost, path, bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	return hostError(rec, resp)
}

// HostActivate switches the host to a saved world of its running pack.
func (s *Service) HostActivate(ctx context.Context, hostID, world string) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	resp, err := s.callHost(ctx, rec, http.MethodPost, "/api/worlds/"+url.PathEscape(world)+"/activate", nil, "", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	return hostError(rec, resp)
}

// HostWorldList returns a host's saved worlds.
func (s *Service) HostWorldList(ctx context.Context, hostID string) (HostWorlds, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostWorlds{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/worlds", nil, "", false, hostHTTP)
	if err != nil {
		return HostWorlds{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostWorlds{}, hostError(rec, resp)
	}
	var out HostWorlds
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HostWorlds{}, err
	}
	if out.Worlds == nil {
		out.Worlds = []HostWorld{}
	}
	out.Backups = s.hostBackups(ctx, rec)
	return out, nil
}

// hostBackups lists a host's backup archives. A failure just gives an empty list.
func (s *Service) hostBackups(ctx context.Context, rec client.HostRecord) []HostWorld {
	out := []HostWorld{}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/backups", nil, "", false, hostHTTP)
	if err != nil {
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var list []struct {
			Name     string    `json:"name"`
			Size     int64     `json:"size_bytes"`
			Modified time.Time `json:"modified"`
		}
		if json.NewDecoder(resp.Body).Decode(&list) == nil {
			for _, b := range list {
				out = append(out, HostWorld{Name: b.Name, Size: b.Size, Modified: b.Modified})
			}
		}
	}
	return out
}

// HostBackupNow starts a backup of the running world on a host.
func (s *Service) HostBackupNow(ctx context.Context, hostID string) error {
	return s.hostPost(ctx, hostID, "/api/backups/now", nil, http.StatusAccepted)
}

// HostRestoreBackup unpacks a backup on a host as a new saved world.
func (s *Service) HostRestoreBackup(ctx context.Context, hostID, name string) error {
	return s.hostPost(ctx, hostID, "/api/backups/"+url.PathEscape(name)+"/restore", nil, http.StatusCreated)
}

// hostPost sends an authorized POST to a host and expects one status.
func (s *Service) hostPost(ctx context.Context, hostID, path string, body []byte, want int) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	resp, err := s.callHost(ctx, rec, http.MethodPost, path, rd, "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == want {
		return nil
	}
	return hostError(rec, resp)
}

// hostDelete sends an authorized DELETE to a host and expects one status.
func (s *Service) hostDelete(ctx context.Context, hostID, path string, want int) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	resp, err := s.callHost(ctx, rec, http.MethodDelete, path, nil, "", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == want {
		return nil
	}
	return hostError(rec, resp)
}

// HostDeleteWorld deletes a saved world on a host. The host saves a backup first, so
// the world can be restored from Backups. The host refuses the running world (409).
func (s *Service) HostDeleteWorld(ctx context.Context, hostID, name string) error {
	if !newWorldNameRE.MatchString(name) {
		return errors.New("world names are 1 to 40 letters, digits, spaces, _, . or -, and start with a letter or digit")
	}
	return s.hostDelete(ctx, hostID, "/api/worlds/"+url.PathEscape(name), http.StatusOK)
}

// newWorldNameRE is the world name rule the host enforces (internal/host worldNameRE).
var newWorldNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,39}$`)

// HostNewWorldOptions returns the host's choices for a new world: level types,
// game rules and defaults. The body is passed through as the host sent it.
func (s *Service) HostNewWorldOptions(ctx context.Context, hostID string) (json.RawMessage, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return nil, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/worlds/new-options", nil, "", false, hostHTTP)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, hostError(rec, resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("%s sent a bad world options reply", rec.Name)
	}
	return json.RawMessage(data), nil
}

// HostCreateWorld asks a host to generate a new world and switch to it. spec is
// the JSON object the host expects; its name is checked here before anything is sent.
func (s *Service) HostCreateWorld(ctx context.Context, hostID string, spec json.RawMessage) error {
	var head struct {
		Name *string `json:"name"`
	}
	if err := json.Unmarshal(spec, &head); err != nil || head.Name == nil {
		return errors.New("the new world needs a name")
	}
	if !newWorldNameRE.MatchString(*head.Name) {
		return errors.New("world names are 1 to 40 letters, digits, spaces, _, . or -, and start with a letter or digit")
	}
	return s.hostPost(ctx, hostID, "/api/worlds", spec, http.StatusAccepted)
}

// LocalWorlds lists the worlds in an instance's saves folder: folders with a level.dat.
func (s *Service) LocalWorlds(instanceKey string) ([]string, error) {
	inst, err := launcher.Find(s.opts.Launchers(), instanceKey)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(inst.Dir, "saves"))
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(inst.Dir, "saves", e.Name(), "level.dat")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// HostUploadWorld sends a world from one of this PC's instances to a host. The
// world is zipped as it streams, so nothing is written to disk on this PC. The
// host saves it under name; an existing world of that name is not replaced.
func (s *Service) HostUploadWorld(ctx context.Context, hostID, instanceKey, world, name string) error {
	if s.opts.Config.HostToken == "" {
		return errors.New("this PC has no host token; add host_token to config.json")
	}
	inst, err := launcher.Find(s.opts.Launchers(), instanceKey)
	if err != nil {
		return err
	}
	if running, err := s.opts.Running(inst.Dir); err == nil && running {
		return errors.New("close Minecraft before uploading a world from it")
	}
	src := filepath.Join(inst.Dir, "saves", world)
	if _, err := os.Stat(filepath.Join(src, "level.dat")); err != nil {
		return fmt.Errorf("%s is not a world in %s", world, inst.Name)
	}
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}

	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(zipWorldTo(pw, src, name)) }()
	// Uploads can be large, so this client has no timeout; the request context still applies.
	resp, err := s.callHost(ctx, rec, http.MethodPut, "/api/worlds/"+url.PathEscape(name), pr, "application/zip", true, &http.Client{})
	if err != nil {
		pr.CloseWithError(err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated {
		return nil
	}
	return hostError(rec, resp)
}

// zipWorldTo writes the world folder src to w as a zip, with entries under prefix/.
// Symlinks are skipped.
func zipWorldTo(w io.Writer, src, prefix string) error {
	zw := zip.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			_, err := zw.Create(path.Join(prefix, filepath.ToSlash(rel)) + "/")
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = path.Join(prefix, filepath.ToSlash(rel))
		hdr.Method = zip.Deflate
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(fw, in)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	return err
}

// HostPlayers is who is online on a host.
type HostPlayers struct {
	Count   int      `json:"count"`
	Players []string `json:"players"`
}

// HostCommand runs one server console command on a host and returns the reply.
func (s *Service) HostCommand(ctx context.Context, hostID, command string) (string, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]string{"command": command})
	resp, err := s.callHost(ctx, rec, http.MethodPost, "/api/command", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", hostError(rec, resp)
	}
	var out struct {
		Output string `json:"output"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Output, nil
}

// HostConsole returns the last lines of a host's server log.
func (s *Service) HostConsole(ctx context.Context, hostID string, lines int, query string) (string, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return "", err
	}
	path := fmt.Sprintf("/api/console?lines=%d&q=%s", lines, url.QueryEscape(query))
	resp, err := s.callHost(ctx, rec, http.MethodGet, path, nil, "", true, hostHTTP)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", hostError(rec, resp)
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Text, nil
}

// HostPlayerList returns who is online on a host.
func (s *Service) HostPlayerList(ctx context.Context, hostID string) (HostPlayers, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostPlayers{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/players", nil, "", false, hostHTTP)
	if err != nil {
		return HostPlayers{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostPlayers{}, hostError(rec, resp)
	}
	var out HostPlayers
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HostPlayers{}, err
	}
	if out.Players == nil {
		out.Players = []string{}
	}
	return out, nil
}

// HostMod is one mod of a host's running pack.
type HostMod struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Excluded bool   `json:"excluded"`
}

// HostModList is the mod list of a host's running pack.
type HostModList struct {
	PackID  string    `json:"pack_id"`
	Version int       `json:"version"`
	Mods    []HostMod `json:"mods"`
}

// HostMods returns the running pack's mods on a host.
func (s *Service) HostMods(ctx context.Context, hostID string) (HostModList, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostModList{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/mods", nil, "", false, hostHTTP)
	if err != nil {
		return HostModList{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostModList{}, hostError(rec, resp)
	}
	var out HostModList
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HostModList{}, err
	}
	if out.Mods == nil {
		out.Mods = []HostMod{}
	}
	return out, nil
}

// HostSetExcluded marks one mod as left out of (or back in) the server copy. The
// change takes effect when the pack is applied.
func (s *Service) HostSetExcluded(ctx context.Context, hostID, path string, excluded bool) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"path": path, "excluded": excluded})
	resp, err := s.callHost(ctx, rec, http.MethodPost, "/api/mods/exclude", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return hostError(rec, resp)
}

// HostAccessList is who is whitelisted, opped and banned on a host.
type HostAccessList struct {
	Whitelist []string `json:"whitelist"`
	Ops       []string `json:"ops"`
	Banned    []string `json:"banned"`
}

// HostAccess returns a host's whitelist, ops and bans.
func (s *Service) HostAccess(ctx context.Context, hostID string) (HostAccessList, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostAccessList{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/access", nil, "", false, hostHTTP)
	if err != nil {
		return HostAccessList{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostAccessList{}, hostError(rec, resp)
	}
	var out HostAccessList
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HostAccessList{}, err
	}
	return out, nil
}

// HostAccessChange runs a whitelist, op or ban change on a host's running server.
func (s *Service) HostAccessChange(ctx context.Context, hostID, action, name string) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"action": action, "name": name})
	resp, err := s.callHost(ctx, rec, http.MethodPost, "/api/access", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return hostError(rec, resp)
}

// HostCrashReport is one crash report on a host.
type HostCrashReport struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size_bytes"`
	Modified time.Time `json:"modified"`
}

// HostCrashList lists a host's crash reports.
func (s *Service) HostCrashList(ctx context.Context, hostID string) ([]HostCrashReport, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return nil, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/crash-reports", nil, "", true, hostHTTP)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, hostError(rec, resp)
	}
	var out []HostCrashReport
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []HostCrashReport{}
	}
	return out, nil
}

// HostCrashRead returns the text of one crash report on a host.
func (s *Service) HostCrashRead(ctx context.Context, hostID, name string) (string, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return "", err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/crash-reports/"+url.PathEscape(name), nil, "", true, hostHTTP)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", hostError(rec, resp)
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Text, nil
}

// HostPropertySpec is one editable server setting.
type HostPropertySpec struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind"`
	Choices []string `json:"choices,omitempty"`
	Min     int      `json:"min,omitempty"`
	Max     int      `json:"max,omitempty"`
}

// HostProperties is the editable settings of a host, with their current values.
type HostProperties struct {
	Specs  []HostPropertySpec `json:"specs"`
	Values map[string]string  `json:"values"`
}

// HostPropertiesGet returns a host's editable settings.
func (s *Service) HostPropertiesGet(ctx context.Context, hostID string) (HostProperties, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostProperties{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/properties", nil, "", false, hostHTTP)
	if err != nil {
		return HostProperties{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostProperties{}, hostError(rec, resp)
	}
	var out HostProperties
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HostProperties{}, err
	}
	return out, nil
}

// HostPropertiesSet changes a host's editable settings. They apply at the next start.
func (s *Service) HostPropertiesSet(ctx context.Context, hostID string, values map[string]string) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"values": values})
	resp, err := s.callHost(ctx, rec, http.MethodPut, "/api/properties", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return hostError(rec, resp)
}

// HostSchedule is a host's daily restart setting.
type HostSchedule struct {
	Enabled bool   `json:"enabled"`
	At      string `json:"at"`
	LastRun string `json:"last_run"`
}

// HostScheduleGet returns a host's daily restart setting.
func (s *Service) HostScheduleGet(ctx context.Context, hostID string) (HostSchedule, error) {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return HostSchedule{}, err
	}
	resp, err := s.callHost(ctx, rec, http.MethodGet, "/api/schedule", nil, "", false, hostHTTP)
	if err != nil {
		return HostSchedule{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HostSchedule{}, hostError(rec, resp)
	}
	var out HostSchedule
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

// HostScheduleSet changes a host's daily restart setting.
func (s *Service) HostScheduleSet(ctx context.Context, hostID string, sch HostSchedule) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"enabled": sch.Enabled, "at": sch.At})
	resp, err := s.callHost(ctx, rec, http.MethodPut, "/api/schedule", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return hostError(rec, resp)
}

// HostSetFollow pins or unpins a host's pack for new versions.
func (s *Service) HostSetFollow(ctx context.Context, hostID string, follow bool) error {
	rec, err := s.hostTarget(ctx, hostID)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]bool{"follow": follow})
	resp, err := s.callHost(ctx, rec, http.MethodPut, "/api/follow", bytes.NewReader(body), "application/json", true, hostHTTP)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	return hostError(rec, resp)
}

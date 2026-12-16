// Package desktop runs the Pack Share app: the background sync loop with its
// desktop notifications and Modrinth file-watcher pokes, and the local web UI.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/config"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/modinfo"
	"github.com/ccblaisdell/modpack-sync/internal/notify"
	"github.com/ccblaisdell/modpack-sync/internal/pack"
)

// NotifyTitle is the title of every desktop notification.
const NotifyTitle = "Pack Share"

// Status values for a published pack on this PC.
const (
	StatusUpToDate     = "up-to-date"
	StatusUpdating     = "updating"
	StatusWaiting      = "waiting-for-game"
	StatusNeedsImport  = "needs-modrinth-import"
	StatusNotInstalled = "not-installed"
	StatusError        = "error"
)

// Options configures a Service. Nil function fields get the real implementations.
type Options struct {
	Config     config.Config
	Launchers  func() []launcher.Launcher
	ImportsDir string
	Notifier   notify.Notifier
	Running    func(instDir string) (bool, error)
	AppRunning func() (bool, error)
	Logger     *slog.Logger
	// SaveConfig writes the config to disk, for settings the app records itself,
	// such as a host's pinned address. Nil keeps those in memory only.
	SaveConfig func(config.Config) error
}

// Service is the background loop plus the state the UI reads.
type Service struct {
	opts    Options
	cli     *client.Pool
	poker   *pack.Poker
	trigger chan struct{}

	mu       sync.Mutex
	results  []pack.SyncResult
	notified map[string]bool // "pack|version|instance" waiting notices already shown

	// scans is the latest local scan (mod lists and instance facts), keyed by
	// "<launcher>/<name>". The sync pass replaces it.
	scanMu sync.Mutex
	scans  map[string]scanned

	// publishMu runs one publish at a time: the UI's Publish and a publish
	// requested from another PC both take it.
	publishMu sync.Mutex

	notifyWG sync.WaitGroup // notifications in flight (tests wait on it)

	// hw holds each Minecraft host's latest metrics and the alerts already shown.
	hw hostWatch

	// pinMu guards opts.Config.HostURLs, the host addresses pinned on first use.
	pinMu sync.Mutex

	// hsErrs is the last error logged for each instance folder when adding the
	// Minecraft hosts to its server list, guarded by hsMu. It keeps a persistent
	// error from being logged on every pass.
	hsMu   sync.Mutex
	hsErrs map[string]string
}

// New returns a Service. It does not start the loop; call Run.
func New(opts Options) *Service {
	if opts.Launchers == nil {
		opts.Launchers = defaultLaunchers
	}
	if opts.Notifier == nil {
		opts.Notifier = notify.System()
	}
	if opts.Running == nil {
		opts.Running = pack.MinecraftRunning
	}
	if opts.AppRunning == nil {
		opts.AppRunning = pack.ModrinthAppRunning
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	pool := client.NewPool(serverList(opts.Config), opts.Config.PublishToken)
	pool.SetPCName(opts.Config.PCName)
	return &Service{
		opts:     opts,
		cli:      pool,
		poker:    &pack.Poker{AppRunning: opts.AppRunning},
		trigger:  make(chan struct{}, 1),
		hw:       hostWatch{metrics: map[string]HostMetrics{}, seen: map[string]int{}, online: map[string]bool{}, events: map[string][]HostEvent{}},
		notified: map[string]bool{},
		hsErrs:   map[string]string{},
	}
}

// serverList is the primary server followed by the fallbacks, in the order to try them.
func serverList(cfg config.Config) []string {
	return append([]string{cfg.Server}, cfg.FallbackServers...)
}

func defaultLaunchers() []launcher.Launcher {
	ls, err := launcher.Defaults()
	if err != nil {
		slog.Warn("some launchers could not be located", "err", err)
	}
	return ls
}

// DefaultImportsDir is where shell .mrpack files for Modrinth imports are written.
func DefaultImportsDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "packshare", "imports"), nil
}

// Run syncs once, then every poll interval, and whenever SyncNow is called,
// until ctx is done.
func (s *Service) Run(ctx context.Context) {
	poll := time.Duration(s.opts.Config.PollSeconds) * time.Second
	if poll <= 0 {
		poll = time.Duration(config.DefaultPollSeconds) * time.Second
	}
	go s.requestLoop(ctx)
	go s.watchHosts(ctx)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		s.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.trigger:
		}
	}
}

// SyncNow asks the loop to run a pass as soon as it can. It does not wait.
func (s *Service) SyncNow() {
	select {
	case s.trigger <- struct{}{}:
	default: // a pass is already queued
	}
}

// pass runs one sync, shows notifications for what it did, and flushes pokes.
func (s *Service) pass(ctx context.Context) {
	start := time.Now()
	defer func() { s.opts.Logger.Info("sync pass", "took", time.Since(start).Round(time.Millisecond)) }()
	results, err := pack.Sync(ctx, s.cli, s.opts.Launchers(), pack.SyncOptions{
		ImportsDir: s.opts.ImportsDir,
		Running:    s.opts.Running,
	})
	if err != nil {
		s.opts.Logger.Warn("sync failed", "err", err)
	} else {
		s.mu.Lock()
		s.results = results
		s.mu.Unlock()
		for _, r := range results {
			s.handle(r)
		}
	}
	if n, err := s.poker.Flush(); err != nil {
		s.opts.Logger.Warn("cannot poke the Modrinth App", "err", err)
	} else if n > 0 {
		s.opts.Logger.Info("poked Modrinth instances", "count", n)
	}
	s.scanLocal(s.opts.Launchers())
	if ctx.Err() == nil {
		s.pushInventory(ctx)
		s.ensureHostServers(ctx)
	}
}

// handle decides what one result means for the user: a notification, and for
// Modrinth updates, a poke once the app is running.
func (s *Service) handle(r pack.SyncResult) {
	switch r.Outcome {
	case pack.OutcomeInstalled:
		s.notify(installedBody(r))
	case pack.OutcomeUpdated:
		s.notify(installedBody(r))
		if r.Launcher == launcher.NameModrinth && r.Dir != "" {
			running, err := s.opts.AppRunning()
			switch {
			case err != nil:
				s.opts.Logger.Warn("cannot check the Modrinth App", "err", err)
			case !running:
				s.poker.Add(r.Dir)
			}
		}
	case pack.OutcomeWaiting:
		key := fmt.Sprintf("%s|%d|%s", r.PackID, r.Version, r.Instance)
		s.mu.Lock()
		seen := s.notified[key]
		s.notified[key] = true
		s.mu.Unlock()
		if !seen {
			s.notify(fmt.Sprintf("%s v%d will install after you close Minecraft", r.Name, r.Version))
		}
	case pack.OutcomeNeedsImport:
		if r.Created {
			s.notify(fmt.Sprintf("%s is ready to add to Modrinth: open Pack Share", r.Name))
		}
	case pack.OutcomeUnshared:
		// The marker no longer names the pack, so this runs once per instance.
		s.notify(fmt.Sprintf("%s is no longer shared. Your copy stays on this PC", r.Name))
	case pack.OutcomeFailed:
		s.opts.Logger.Warn("sync problem", "detail", r.Line())
	}
}

func installedBody(r pack.SyncResult) string {
	body := fmt.Sprintf("%s v%d installed", r.Name, r.Version)
	if r.Note != "" {
		body += ": " + r.Note
	}
	return body
}

// notify shows a notification without holding up the sync loop: on Windows the
// toast runs through PowerShell, which can take many seconds or hang.
// Notify shows a desktop notification, without blocking.
func (s *Service) Notify(body string) { s.notify(body) }

func (s *Service) notify(body string) {
	s.opts.Logger.Info("notify", "body", body)
	s.notifyWG.Add(1)
	go func() {
		defer s.notifyWG.Done()
		done := make(chan error, 1)
		go func() { done <- s.opts.Notifier.Notify(NotifyTitle, body) }()
		select {
		case err := <-done:
			if err != nil {
				s.opts.Logger.Warn("cannot show notification", "err", err)
			}
		case <-time.After(time.Minute):
			s.opts.Logger.Warn("notification timed out", "body", body)
		}
	}()
}

// State is what GET /api/state returns.
type State struct {
	Server       string         `json:"server"`        // the primary server from config.json
	ActiveServer string         `json:"active_server"` // the server in use now, which may be a fallback
	OnFallback   bool           `json:"on_fallback"`   // true while ActiveServer is a fallback
	ServerOK     bool           `json:"server_ok"`
	CanPublish   bool           `json:"can_publish"`
	Error        string         `json:"error,omitempty"`
	Packs        []PackView     `json:"packs"`
	Local        []LocalView    `json:"local"`
	Launchers    []LauncherView `json:"launchers"`
	// PCs are the other PCs that have reported, with their instances.
	PCs []PCView `json:"pcs"`
	// Requests are recent publish requests, made by or for any PC.
	Requests []client.ShareRequest `json:"requests"`
	// Hosts are the Minecraft servers that have reported to the Pack Share server.
	Hosts []HostView `json:"hosts"`
	// Activity is the newest entries of the server's activity log, newest first.
	// It is empty when the server cannot be reached.
	Activity []client.Activity `json:"activity"`
}

// activityLimit is how many activity entries State asks the server for.
const activityLimit = 200

// LauncherView says whether one launcher is installed on this PC.
type LauncherView struct {
	Launcher  string `json:"launcher"` // NameModrinth or NameCurseForge
	Name      string `json:"name"`     // display name
	Installed bool   `json:"installed"`
}

// PackView is one published pack and its status on this PC.
type PackView struct {
	PackID      string    `json:"pack_id"`
	Name        string    `json:"name"`
	Launcher    string    `json:"launcher"`
	Version     int       `json:"version"`
	Note        string    `json:"note"`
	PublishedBy string    `json:"published_by"`
	PublishedAt time.Time `json:"published_at"`
	Minecraft   string    `json:"minecraft"`
	Status      string    `json:"status"`
	Message     string    `json:"message,omitempty"`
	ImportPath  string    `json:"import_path,omitempty"`
}

// LocalView is one instance in either launcher on this PC.
type LocalView struct {
	Launcher         string     `json:"launcher"`
	Name             string     `json:"name"`
	Instance         string     `json:"instance"` // "<launcher>/<name>"
	PackID           string     `json:"pack_id,omitempty"`
	InstalledVersion int        `json:"installed_version,omitempty"`
	PublishedVersion int        `json:"published_version,omitempty"`
	Minecraft        string     `json:"minecraft"`
	LoaderType       string     `json:"loader"`
	LoaderVersion    string     `json:"loader_version"`
	Modified         time.Time  `json:"modified"`                   // the instance folder's modification time
	PreviousPackID   string     `json:"previous_pack_id,omitempty"` // set once the pack was unshared
	UnsharedAt       *time.Time `json:"unshared_at,omitempty"`

	// From the last sync pass's scan, so they can be a pass behind.
	ModsCount  int        `json:"mods_count"`
	Created    *time.Time `json:"created,omitempty"`
	LastPlayed *time.Time `json:"last_played,omitempty"`
	Worlds     int        `json:"worlds"`
	SizeBytes  int64      `json:"size_bytes"`
	MemoryMB   int        `json:"memory_mb,omitempty"`
	// Icon is true when GET /api/icon can serve this instance's icon.
	Icon bool `json:"icon,omitempty"`
}

// State reads the server's pack list and this PC's instances.
func (s *Service) State(ctx context.Context) State {
	st := State{
		Server:     s.opts.Config.Server,
		CanPublish: s.opts.Config.PublishToken != "",
		Packs:      []PackView{},
		Local:      []LocalView{},
		PCs:        []PCView{},
		Requests:   []client.ShareRequest{},
		Hosts:      []HostView{},
		Activity:   []client.Activity{},
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	packs, err := s.cli.ListPacks(lctx)
	st.ServerOK = err == nil
	if err != nil {
		st.Error = "cannot reach the Pack Share server"
	} else if acts, err := s.cli.ListActivity(lctx, activityLimit); err == nil {
		st.Activity = acts
	}
	active, fallback := s.cli.Active()
	st.ActiveServer = active
	st.OnFallback = st.ServerOK && fallback

	latest := map[string]client.PackSummary{}
	for _, p := range packs {
		latest[p.PackID] = p
	}

	s.mu.Lock()
	results := s.results
	s.mu.Unlock()
	statuses := statusByPack(results)

	// Without the server there is nothing to show from it, so skip the calls
	// rather than wait on each one in turn.
	if st.ServerOK {
		if hosts, err := s.cli.ListHosts(lctx); err == nil {
			st.Hosts = hostViews(hosts, time.Now())
			for i := range st.Hosts {
				st.Hosts[i].Metrics = s.hostMetricsFor(st.Hosts[i].HostID)
				st.Hosts[i].Events = s.hostEventsFor(st.Hosts[i].HostID)
			}
		}
	}
	if st.ServerOK {
		if pcs, err := s.cli.ListPCs(lctx); err == nil {
			st.PCs = s.pcViews(pcs, latest, time.Now())
		}
		if reqs, err := s.cli.ListRequests(lctx, ""); err == nil {
			st.Requests = reqs
		}
	}

	for _, p := range packs {
		v := PackView{
			PackID: p.PackID, Name: p.Name, Launcher: p.Launcher, Version: p.LatestVersion,
			Note: p.Note, PublishedBy: p.PublishedBy, PublishedAt: p.PublishedAt, Minecraft: p.Minecraft,
		}
		ps, ok := statuses[p.PackID]
		if !ok {
			ps = packStatus{status: StatusUpdating} // no result yet: the first pass has not reached it
		}
		v.Status, v.Message, v.ImportPath = ps.status, ps.message, ps.importPath
		st.Packs = append(st.Packs, v)
	}
	launchers := s.opts.Launchers()
	st.Launchers = launcherViews(launchers)
	st.Local = s.localInstances(launchers, latest)
	return st
}

// launcherViews reports the two launchers and whether each is installed here.
// A Modrinth or CurseForge launcher counts as installed when its folder exists.
func launcherViews(ls []launcher.Launcher) []LauncherView {
	present := map[string]bool{}
	for _, l := range ls {
		switch v := l.(type) {
		case launcher.Modrinth:
			present[l.Name()] = isDir(v.DataDir)
		case launcher.CurseForge:
			present[l.Name()] = isDir(v.InstancesDir)
		default:
			present[l.Name()] = true
		}
	}
	return []LauncherView{
		{Launcher: launcher.NameModrinth, Name: "Modrinth App", Installed: present[launcher.NameModrinth]},
		{Launcher: launcher.NameCurseForge, Name: "CurseForge App", Installed: present[launcher.NameCurseForge]},
	}
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// localInstances lists every instance of both launchers, with its pack marker if any.
func (s *Service) localInstances(launchers []launcher.Launcher, latest map[string]client.PackSummary) []LocalView {
	out := []LocalView{}
	scans := s.scanSnapshot()
	for _, l := range launchers {
		insts, err := l.Instances()
		if err != nil {
			s.opts.Logger.Warn("cannot list instances", "launcher", l.Name(), "err", err)
			continue
		}
		for _, inst := range insts {
			v := LocalView{Launcher: inst.Launcher, Name: inst.Name, Instance: inst.Launcher + "/" + inst.Name}
			if fi, err := os.Stat(inst.Dir); err == nil {
				v.Modified = fi.ModTime()
			}
			if sc, ok := scans[v.Instance]; ok {
				v.ModsCount = modinfo.Count(sc.mods)
				v.Worlds = sc.facts.Worlds
				v.SizeBytes = sc.facts.SizeBytes
				v.MemoryMB = sc.facts.MemoryMB
				v.Created = timePtr(sc.facts.Created)
				v.LastPlayed = timePtr(sc.facts.LastPlayed)
			}
			if st, ok, err := pack.ReadState(inst.Dir); err == nil && ok {
				if st.PackID != "" {
					v.PackID = st.PackID
					v.InstalledVersion = st.Version
					if p, ok := latest[st.PackID]; ok {
						v.PublishedVersion = p.LatestVersion
					}
				} else if st.PreviousPackID != "" {
					v.PreviousPackID = st.PreviousPackID
					v.UnsharedAt = st.UnsharedAt
				}
			}
			v.Icon = HasIcon(inst)
			mc, loader := pack.KnownVersions(inst)
			v.Minecraft = mc
			v.LoaderType = loader.Type
			v.LoaderVersion = loader.Version
			out = append(out, v)
		}
	}
	return out
}

type packStatus struct {
	status     string
	message    string
	importPath string
}

// statusByPack reduces the results of one pass to one status per pack. The most
// urgent result wins: error, then waiting, import, not installed, up to date.
func statusByPack(results []pack.SyncResult) map[string]packStatus {
	rank := map[string]int{StatusError: 5, StatusWaiting: 4, StatusNeedsImport: 3, StatusNotInstalled: 2, StatusUpToDate: 1}
	out := map[string]packStatus{}
	for _, r := range results {
		var ps packStatus
		switch r.Outcome {
		case pack.OutcomeUpToDate, pack.OutcomeUpdated, pack.OutcomeInstalled:
			ps.status = StatusUpToDate
		case pack.OutcomeWaiting:
			ps.status = StatusWaiting
		case pack.OutcomeNeedsImport:
			ps.status, ps.importPath = StatusNeedsImport, r.ImportPath
		case pack.OutcomeNotInstalled:
			ps.status = StatusNotInstalled
		case pack.OutcomeFailed:
			ps.status = StatusError
		default:
			continue
		}
		if r.Err != nil {
			ps.message = r.Err.Error()
		}
		if prev, ok := out[r.PackID]; ok && rank[prev.status] >= rank[ps.status] {
			continue
		}
		out[r.PackID] = ps
	}
	return out
}

// PublishRequest is the body of POST /api/publish.
type PublishRequest struct {
	Instance      string `json:"instance"`
	Note          string `json:"note"`
	Minecraft     string `json:"minecraft,omitempty"`
	Loader        string `json:"loader,omitempty"`
	LoaderVersion string `json:"loader_version,omitempty"`
}

// PublishResult is the answer to a successful publish.
type PublishResult struct {
	PackID  string `json:"pack_id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// Publish publishes a local instance as the next version of its pack.
func (s *Service) Publish(ctx context.Context, req PublishRequest) (PublishResult, error) {
	if s.opts.Config.PublishToken == "" {
		return PublishResult{}, errors.New("this PC has no publish token; add publish_token to config.json")
	}
	inst, err := launcher.Find(s.opts.Launchers(), req.Instance)
	if err != nil {
		return PublishResult{}, err
	}
	// A Modrinth instance needs its Minecraft version: the UI asks for it when
	// the launcher does not say, and a remote request has no way to ask.
	if inst.Launcher == launcher.NameModrinth && req.Minecraft == "" {
		if mc, _ := pack.KnownVersions(inst); mc == "" {
			return PublishResult{}, errors.New("Minecraft version is unknown for this Modrinth pack. Publish it on this PC and type the version in")
		}
	}
	loader := ""
	if req.Loader != "" {
		loader = req.Loader
		if req.LoaderVersion != "" {
			loader += ":" + req.LoaderVersion
		}
	}
	host, _ := os.Hostname()

	s.publishMu.Lock()
	m, err := pack.Publish(ctx, s.cli, inst, pack.PublishOptions{
		Note:        req.Note,
		Minecraft:   req.Minecraft,
		Loader:      loader,
		PublishedBy: host,
	})
	s.publishMu.Unlock()
	if err != nil {
		return PublishResult{}, err
	}
	s.pushInventory(ctx)
	return PublishResult{PackID: m.PackID, Name: m.Name, Version: m.Version}, nil
}

// Unshare stops sharing a pack on the server. Local copies, including this PC's
// own, are not deleted: the next sync only drops their pack ID, and each shows
// a "no longer shared" notice once.
func (s *Service) Unshare(ctx context.Context, packID string) (client.Unshared, error) {
	if s.opts.Config.PublishToken == "" {
		return client.Unshared{}, errors.New("this PC has no publish token; add publish_token to config.json")
	}
	if packID == "" {
		return client.Unshared{}, errors.New("pack_id is required")
	}
	u, err := s.cli.Unshare(ctx, packID)
	if err != nil {
		return client.Unshared{}, err
	}
	// The sync pass that follows clears the marker and then sends the inventory.
	s.SyncNow()
	return u, nil
}

// Reveal shows a shell .mrpack in the file manager. Only .mrpack files inside
// the imports folder may be revealed.
func (s *Service) Reveal(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(s.opts.ImportsDir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("only files in the imports folder can be shown")
	}
	if filepath.Ext(abs) != ".mrpack" {
		return errors.New("only .mrpack files can be shown")
	}
	if _, err := os.Stat(abs); err != nil {
		return err
	}
	return revealFile(abs)
}

package pack

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// Outcome is what Sync did, or would do, for one pack (and one instance of it).
type Outcome string

const (
	OutcomeUpToDate     Outcome = "up-to-date"
	OutcomeUpdated      Outcome = "updated"
	OutcomeInstalled    Outcome = "installed"
	OutcomeWaiting      Outcome = "waiting-for-game"
	OutcomeNeedsImport  Outcome = "needs-modrinth-import"
	OutcomeNotInstalled Outcome = "not-installed"
	OutcomeFailed       Outcome = "failed"
	OutcomeWouldUpdate  Outcome = "would-update"
	OutcomeWouldInstall Outcome = "would-install"
)

// SyncResult describes one pack's state on this PC after a Sync pass.
type SyncResult struct {
	PackID   string
	Name     string
	Launcher string
	Version  int    // latest version on the server
	Note     string // the latest version's note

	Outcome Outcome
	// Instance is "<launcher>/<name>" of the instance the result is about, if any.
	Instance string
	// Dir is the instance folder, set for updated, installed, waiting and would-update.
	Dir string
	// FromVersion is the version the instance had before this pass.
	FromVersion int
	// ImportPath is the shell .mrpack to import, set for needs-modrinth-import.
	ImportPath string
	// Created reports whether this pass wrote ImportPath (the first time it was offered).
	Created bool
	// Err is set for failed and not-installed results.
	Err error
}

// Label is "<name> (<pack_id>) v<N>".
func (r SyncResult) Label() string {
	return fmt.Sprintf("%s (%s) v%d", r.Name, r.PackID, r.Version)
}

// Line is a one-line human description, for the command line and logs.
func (r SyncResult) Line() string {
	switch r.Outcome {
	case OutcomeUpToDate:
		return fmt.Sprintf("%s: %s is up to date", r.Label(), r.Instance)
	case OutcomeUpdated:
		return fmt.Sprintf("%s: updated %s from v%d: %s", r.Label(), r.Instance, r.FromVersion, r.Note)
	case OutcomeInstalled:
		return fmt.Sprintf("%s: installed new instance %s: %s", r.Label(), r.Instance, r.Note)
	case OutcomeWaiting:
		return fmt.Sprintf("%s: %s waiting, Minecraft is running", r.Label(), r.Instance)
	case OutcomeNeedsImport:
		return fmt.Sprintf("%s: not on this PC; import %s in the Modrinth App", r.Label(), r.ImportPath)
	case OutcomeNotInstalled:
		return fmt.Sprintf("%s: not on this PC; %v", r.Label(), r.Err)
	case OutcomeWouldUpdate:
		return fmt.Sprintf("%s: would update %s from v%d", r.Label(), r.Instance, r.FromVersion)
	case OutcomeWouldInstall:
		return fmt.Sprintf("%s: would install a new %s instance", r.Label(), r.Launcher)
	default:
		if r.Instance != "" {
			return fmt.Sprintf("%s: %s failed: %v", r.Label(), r.Instance, r.Err)
		}
		return fmt.Sprintf("%s: %v", r.Label(), r.Err)
	}
}

// SyncOptions controls Sync.
type SyncOptions struct {
	DryRun bool
	// ImportsDir receives shell .mrpack files for Modrinth packs this PC does not
	// have yet. Empty means do not write them; the result still says an import is needed.
	ImportsDir string
	// Running reports whether Minecraft is using the instance folder. Nil means MinecraftRunning.
	Running func(dir string) (bool, error)
}

// localInstance is an instance that already carries a pack's marker file.
type localInstance struct {
	inst  launcher.Instance
	state State
}

// Sync checks every published pack against this PC. It updates instances that
// belong to a pack and are older than the server's version, installs new
// CurseForge packs, and offers Modrinth packs as shell .mrpack files to import.
// It returns one SyncResult per pack, or per instance of a pack. Errors are returned
// only when the whole pass cannot run (launchers or server unreachable); per-pack
// problems are Results with Outcome failed.
func Sync(ctx context.Context, c *client.Client, launchers []launcher.Launcher, opts SyncOptions) ([]SyncResult, error) {
	running := opts.Running
	if running == nil {
		running = MinecraftRunning
	}

	byPack := map[string][]localInstance{}
	for _, l := range launchers {
		insts, err := l.Instances()
		if err != nil {
			return nil, fmt.Errorf("listing %s instances: %w", l.Name(), err)
		}
		for _, inst := range insts {
			st, ok, err := ReadState(inst.Dir)
			if err != nil {
				// An unreadable marker is not fatal; skip this instance.
				slog.Warn("cannot read marker file", "instance", inst.Dir, "err", err)
				continue
			}
			if ok && st.PackID != "" {
				byPack[st.PackID] = append(byPack[st.PackID], localInstance{inst, st})
			}
		}
	}

	packs, err := c.ListPacks(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing packs: %w", err)
	}
	var results []SyncResult
	for _, p := range packs {
		m, err := c.LatestManifest(ctx, p.PackID)
		if err != nil {
			results = append(results, SyncResult{PackID: p.PackID, Name: p.Name, Launcher: p.Launcher,
				Version: p.LatestVersion, Outcome: OutcomeFailed, Err: fmt.Errorf("cannot fetch: %w", err)})
			continue
		}
		base := SyncResult{PackID: m.PackID, Name: m.Name, Launcher: m.Launcher, Version: m.Version, Note: m.Note}

		var matches []localInstance
		for _, li := range byPack[m.PackID] {
			if li.inst.Launcher == m.Launcher {
				matches = append(matches, li)
			}
		}
		if len(matches) == 0 {
			results = append(results, syncNew(ctx, base, launchers, m, opts, c))
			continue
		}
		for _, li := range matches {
			results = append(results, syncInstance(ctx, base, li, m, running, opts, c))
		}
	}
	return results, nil
}

// syncInstance brings one local instance up to m, unless the game is using it.
func syncInstance(ctx context.Context, base SyncResult, li localInstance, m manifest.Manifest, running func(string) (bool, error), opts SyncOptions, c BlobFetcher) SyncResult {
	r := base
	r.Instance = li.inst.Launcher + "/" + li.inst.Name
	r.Dir = li.inst.Dir
	r.FromVersion = li.state.Version
	if li.state.Version >= m.Version {
		r.Outcome = OutcomeUpToDate
		return r
	}
	busy, err := running(li.inst.Dir)
	if err != nil {
		r.Outcome = OutcomeFailed
		r.Err = fmt.Errorf("cannot check for a running game: %w", err)
		return r
	}
	if busy {
		r.Outcome = OutcomeWaiting
		return r
	}
	if opts.DryRun {
		r.Outcome = OutcomeWouldUpdate
		return r
	}
	if err := Apply(ctx, li.inst, m, c); err != nil {
		r.Outcome = OutcomeFailed
		r.Err = err
		return r
	}
	r.Outcome = OutcomeUpdated
	return r
}

// syncNew handles a pack this PC has no instance for.
func syncNew(ctx context.Context, base SyncResult, launchers []launcher.Launcher, m manifest.Manifest, opts SyncOptions, c BlobFetcher) SyncResult {
	r := base
	if m.Launcher == launcher.NameModrinth {
		r.Outcome = OutcomeNeedsImport
		if opts.ImportsDir == "" {
			return r
		}
		if opts.DryRun {
			r.ImportPath = ShellMRPackPath(opts.ImportsDir, m.Name)
			return r
		}
		path, created, err := WriteShellMRPack(opts.ImportsDir, m)
		if err != nil {
			r.Outcome = OutcomeFailed
			r.Err = err
			return r
		}
		r.ImportPath, r.Created = path, created
		return r
	}

	var target launcher.Launcher
	for _, l := range launchers {
		if l.Name() == m.Launcher {
			target = l
		}
	}
	if target == nil {
		r.Outcome = OutcomeNotInstalled
		r.Err = fmt.Errorf("%s is not configured", m.Launcher)
		return r
	}
	if opts.DryRun {
		r.Outcome = OutcomeWouldInstall
		return r
	}
	inst, err := InstallNew(ctx, target, m, c)
	switch {
	case errors.Is(err, ErrNotInstalled):
		r.Outcome = OutcomeNotInstalled
		r.Err = err
	case err != nil:
		r.Outcome = OutcomeFailed
		r.Err = fmt.Errorf("install failed: %w", err)
	default:
		r.Outcome = OutcomeInstalled
		r.Instance = inst.Launcher + "/" + inst.Name
		r.Dir = inst.Dir
	}
	return r
}

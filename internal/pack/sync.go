package pack

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// SyncOptions controls Sync.
type SyncOptions struct {
	DryRun bool
	Out    io.Writer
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
// CurseForge packs, and reports Modrinth packs that need a manual import.
// It prints one line per pack (or per instance) to opts.Out.
func Sync(ctx context.Context, c *client.Client, launchers []launcher.Launcher, opts SyncOptions) error {
	running := opts.Running
	if running == nil {
		running = MinecraftRunning
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}

	byPack := map[string][]localInstance{}
	for _, l := range launchers {
		insts, err := l.Instances()
		if err != nil {
			return fmt.Errorf("listing %s instances: %w", l.Name(), err)
		}
		for _, inst := range insts {
			st, ok, err := ReadState(inst.Dir)
			if err != nil {
				fmt.Fprintf(out, "%s/%s: cannot read %s: %v\n", inst.Launcher, inst.Name, StateFile, err)
				continue
			}
			if ok && st.PackID != "" {
				byPack[st.PackID] = append(byPack[st.PackID], localInstance{inst, st})
			}
		}
	}

	packs, err := c.ListPacks(ctx)
	if err != nil {
		return fmt.Errorf("listing packs: %w", err)
	}
	for _, p := range packs {
		m, err := c.LatestManifest(ctx, p.PackID)
		if err != nil {
			fmt.Fprintf(out, "%s (%s): cannot fetch: %v\n", p.Name, p.PackID, err)
			continue
		}
		label := fmt.Sprintf("%s (%s) v%d", m.Name, m.PackID, m.Version)

		var matches []localInstance
		for _, li := range byPack[m.PackID] {
			if li.inst.Launcher == m.Launcher {
				matches = append(matches, li)
			}
		}
		if len(matches) == 0 {
			syncNew(ctx, out, label, launchers, m, opts.DryRun, c)
			continue
		}
		for _, li := range matches {
			where := li.inst.Launcher + "/" + li.inst.Name
			if li.state.Version >= m.Version {
				fmt.Fprintf(out, "%s: %s is up to date\n", label, where)
				continue
			}
			busy, err := running(li.inst.Dir)
			if err != nil {
				fmt.Fprintf(out, "%s: %s skipped, cannot check for a running game: %v\n", label, where, err)
				continue
			}
			if busy {
				fmt.Fprintf(out, "%s: %s waiting, Minecraft is running\n", label, where)
				continue
			}
			if opts.DryRun {
				fmt.Fprintf(out, "%s: would update %s from v%d\n", label, where, li.state.Version)
				continue
			}
			if err := Apply(ctx, li.inst, m, c); err != nil {
				fmt.Fprintf(out, "%s: %s failed: %v\n", label, where, err)
				continue
			}
			fmt.Fprintf(out, "%s: updated %s from v%d: %s\n", label, where, li.state.Version, m.Note)
		}
	}
	return nil
}

// syncNew handles a pack this PC has no instance for.
func syncNew(ctx context.Context, out io.Writer, label string, launchers []launcher.Launcher, m manifest.Manifest, dryRun bool, c *client.Client) {
	if m.Launcher == launcher.NameModrinth {
		fmt.Fprintf(out, "%s: not on this PC; Modrinth packs need a manual import\n", label)
		return
	}
	var target launcher.Launcher
	for _, l := range launchers {
		if l.Name() == m.Launcher {
			target = l
		}
	}
	if target == nil {
		fmt.Fprintf(out, "%s: not on this PC; %s is not configured\n", label, m.Launcher)
		return
	}
	if dryRun {
		fmt.Fprintf(out, "%s: would install a new %s instance\n", label, m.Launcher)
		return
	}
	inst, err := InstallNew(ctx, target, m, c)
	if errors.Is(err, ErrNotInstalled) {
		fmt.Fprintf(out, "%s: not on this PC; %s is not installed\n", label, m.Launcher)
		return
	}
	if err != nil {
		fmt.Fprintf(out, "%s: install failed: %v\n", label, err)
		return
	}
	fmt.Fprintf(out, "%s: installed new instance %q: %s\n", label, inst.Name, m.Note)
}

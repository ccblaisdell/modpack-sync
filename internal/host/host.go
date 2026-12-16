package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// Source is what the host reads from the Pack Share server.
type Source interface {
	BlobSource
	LatestManifest(ctx context.Context, packID string) (manifest.Manifest, error)
	Manifest(ctx context.Context, packID string, version int) (manifest.Manifest, error)
}

// Config sets where the host keeps its files and how it runs the container.
type Config struct {
	// Root holds data/, compose.yaml, state.json and excludes/.
	Root          string
	ContainerName string
	Memory        string
	Port          int
	// RCONPort is the server's RCON port, on localhost only.
	RCONPort int
}

// DefaultConfig is the layout used on the host machine.
func DefaultConfig(root string) Config {
	return Config{
		Root:          root,
		ContainerName: "packshare-mc",
		Memory:        "6G",
		Port:          25565,
		RCONPort:      RCONPort,
	}
}

// Host runs one pack at a time.
type Host struct {
	Cfg    Config
	Source Source
	Runner Runner
	Now    func() time.Time
}

// Status is what the host reports about itself.
type Status struct {
	State     State
	Container string // docker state: running, exited, absent, ...
}

func (h *Host) dataDir() string     { return filepath.Join(h.Cfg.Root, "data") }
func (h *Host) stateFile() string   { return filepath.Join(h.Cfg.Root, "state.json") }
func (h *Host) composeFile() string { return filepath.Join(h.Cfg.Root, "compose.yaml") }
func (h *Host) excludesFile(id string) string {
	return filepath.Join(h.Cfg.Root, "excludes", id+".json")
}

func (h *Host) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now().UTC()
}

// Sync makes packID version (0 means the latest) the pack the server runs. The
// new files are downloaded while the old server keeps running. Then the server
// stops, the running world is saved, the synced folders are swapped, and the
// server starts. When the pack changes, its world is saved under the old pack and
// the new pack starts with its most recent saved world, or a new world. If the
// download fails, nothing changes.
func (h *Host) Sync(ctx context.Context, packID string, version int) (State, error) {
	var m manifest.Manifest
	var err error
	if version == 0 {
		m, err = h.Source.LatestManifest(ctx, packID)
	} else {
		m, err = h.Source.Manifest(ctx, packID, version)
		// A version the host has seen before can be installed or rolled back
		// to from its saved copy, with the server down.
		if err != nil {
			if local, lerr := h.loadManifest(packID, version); lerr == nil {
				m, err = local, nil
			}
		}
	}
	if err != nil {
		return State{}, fmt.Errorf("fetch %s: %w", packID, err)
	}
	if m.PackID != packID {
		return State{}, fmt.Errorf("server returned pack %s for %s", m.PackID, packID)
	}
	env, err := ItzgEnv(m)
	if err != nil {
		return State{}, err
	}
	ex, err := LoadExcludes(h.excludesFile(packID))
	if err != nil {
		return State{}, err
	}
	prev, err := LoadState(h.stateFile())
	if err != nil {
		return State{}, err
	}

	// The manifest copy lets the Server panel list the pack's mods.
	if err := h.saveManifest(m); err != nil {
		return State{}, err
	}
	staged, err := Stage(ctx, h.dataDir(), m, h.Source, ex, WithCache(h.cacheDir()))
	if err != nil {
		return State{}, fmt.Errorf("download %s v%d: %w", packID, m.Version, err)
	}

	if err := h.stopServer(ctx); err != nil {
		staged.Discard()
		return State{}, fmt.Errorf("stop server: %w", err)
	}
	changed := prev.PackID != packID
	if changed {
		if err := h.retire(prev); err != nil {
			staged.Discard()
			return State{}, fmt.Errorf("save current world: %w", err)
		}
	} else if err := h.saveActive(prev); err != nil {
		staged.Discard()
		return State{}, fmt.Errorf("save current world: %w", err)
	}
	if err := staged.Commit(h.dataDir()); err != nil {
		return State{}, fmt.Errorf("swap files: %w", err)
	}

	s := State{PackID: m.PackID, Version: m.Version, Name: m.Name, UpdatedAt: h.now(), Env: env}
	if changed {
		s.World = h.pickWorld(packID)
		if s.World != "" {
			if err := replaceTree(filepath.Join(h.packWorlds(packID), s.World), h.liveWorld(activeLevel(s))); err != nil {
				return State{}, fmt.Errorf("load world %s: %w", s.World, err)
			}
		}
	} else {
		s.World = prev.World
	}
	if err := h.commitRunning(ctx, s); err != nil {
		return s, fmt.Errorf("start server: %w", err)
	}
	// Best effort: a failed prune only leaves old files on disk.
	_ = h.pruneOldManifests(s)
	_ = h.pruneCache()
	return s, nil
}

// Start starts the container for the pack in state.json.
func (h *Host) Start(ctx context.Context) error {
	if !h.composeExists() {
		return errors.New("no pack has been synced yet")
	}
	if err := h.clearPauseMarker(); err != nil {
		return err
	}
	_, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "up", "-d")
	return err
}

// Stop stops the container and saves the running world. The pack and its files stay in place.
func (h *Host) Stop(ctx context.Context) error {
	if err := h.stopServer(ctx); err != nil {
		return err
	}
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	return h.saveActive(s)
}

// Status reports the recorded pack and the container's state.
func (h *Host) Status(ctx context.Context) (Status, error) {
	s, err := LoadState(h.stateFile())
	if err != nil {
		return Status{}, err
	}
	out, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "inspect", "-f", "{{.State.Status}}", h.Cfg.ContainerName)
	state := strings.TrimSpace(out)
	if err != nil {
		state = "absent"
	}
	return Status{State: s, Container: state}, nil
}

func (h *Host) composeExists() bool {
	_, err := os.Stat(h.composeFile())
	return err == nil
}

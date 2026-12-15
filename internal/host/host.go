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
}

// DefaultConfig is the layout used on the MBP.
func DefaultConfig(root string) Config {
	return Config{
		Root:          root,
		ContainerName: "packshare-mc",
		Memory:        "6G",
		Port:          25565,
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
// new files are downloaded while the old server keeps running. Only then is the
// server stopped, the synced folders are swapped, and the server is started.
// If the download fails, nothing changes.
func (h *Host) Sync(ctx context.Context, packID string, version int) (State, error) {
	var m manifest.Manifest
	var err error
	if version == 0 {
		m, err = h.Source.LatestManifest(ctx, packID)
	} else {
		m, err = h.Source.Manifest(ctx, packID, version)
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

	staged, err := Stage(ctx, h.dataDir(), m, h.Source, ex)
	if err != nil {
		return State{}, fmt.Errorf("download %s v%d: %w", packID, m.Version, err)
	}

	if h.composeExists() {
		if _, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "stop"); err != nil {
			staged.Discard()
			return State{}, fmt.Errorf("stop server: %w", err)
		}
	}
	if err := staged.Commit(h.dataDir()); err != nil {
		return State{}, fmt.Errorf("swap files: %w", err)
	}

	if err := os.WriteFile(h.composeFile(), []byte(RenderCompose(h.Cfg, env)), 0o644); err != nil {
		return State{}, err
	}
	s := State{PackID: m.PackID, Version: m.Version, Name: m.Name, UpdatedAt: h.now()}
	if err := SaveState(h.stateFile(), s); err != nil {
		return State{}, err
	}
	if _, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "up", "-d"); err != nil {
		return s, fmt.Errorf("start server: %w", err)
	}
	return s, nil
}

// Start starts the container for the pack in state.json.
func (h *Host) Start(ctx context.Context) error {
	if !h.composeExists() {
		return errors.New("no pack has been synced yet")
	}
	_, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "up", "-d")
	return err
}

// Stop stops the container. The pack and its files stay in place.
func (h *Host) Stop(ctx context.Context) error {
	if !h.composeExists() {
		return nil
	}
	_, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "compose", "-f", h.composeFile(), "stop")
	return err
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

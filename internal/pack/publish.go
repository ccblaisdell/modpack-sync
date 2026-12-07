package pack

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
)

// PublishOptions are the per-publish settings. Empty fields fall back to what
// the instance or the remembered state says.
type PublishOptions struct {
	PackID      string
	Note        string
	Minecraft   string
	Loader      string // "type" or "type:version"
	PublishedBy string
}

// Publish snapshots an instance, uploads the blobs the server lacks, publishes
// a new version, and remembers the pack ID and version in the instance's marker file.
func Publish(ctx context.Context, c *client.Client, inst launcher.Instance, opts PublishOptions) (manifest.Manifest, error) {
	st, _, err := ReadState(inst.Dir)
	if err != nil {
		return manifest.Manifest{}, err
	}
	packID := opts.PackID
	if packID == "" {
		packID = st.PackID
	}
	if packID == "" {
		if packID, err = newPackID(); err != nil {
			return manifest.Manifest{}, err
		}
	}

	snap, err := Snapshot(inst, nil)
	if err != nil {
		return manifest.Manifest{}, err
	}
	m := manifest.Manifest{
		PackID:       packID,
		Name:         inst.Name,
		Launcher:     inst.Launcher,
		Minecraft:    snap.Minecraft,
		Loader:       snap.Loader,
		Note:         opts.Note,
		PublishedBy:  opts.PublishedBy,
		Files:        snap.Files,
		LauncherMeta: snap.LauncherMeta,
	}
	if opts.Minecraft != "" {
		m.Minecraft = opts.Minecraft
	}
	if opts.Loader != "" {
		typ, ver, _ := strings.Cut(opts.Loader, ":")
		m.Loader = manifest.Loader{Type: typ, Version: ver}
	}
	if err := m.Validate(); err != nil {
		return manifest.Manifest{}, err
	}

	// Upload only the blobs the server does not have yet.
	for sha, local := range snap.Local {
		ok, err := c.HasBlob(ctx, sha)
		if err != nil {
			return manifest.Manifest{}, err
		}
		if ok {
			continue
		}
		if err := uploadFile(ctx, c, sha, local); err != nil {
			return manifest.Manifest{}, fmt.Errorf("uploading %s: %w", local, err)
		}
	}

	stored, err := c.Publish(ctx, m)
	if err != nil {
		return manifest.Manifest{}, err
	}

	managed := make(map[string]string, len(m.Files))
	for _, f := range m.Files {
		if f.Path != manifest.OptionsFile {
			managed[f.Path] = f.SHA256
		}
	}
	if err := writeState(inst.Dir, State{PackID: packID, Version: stored.Version, Managed: managed}); err != nil {
		return stored, fmt.Errorf("published v%d but could not write %s: %w", stored.Version, StateFile, err)
	}
	return stored, nil
}

func uploadFile(ctx context.Context, c *client.Client, sha, local string) error {
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	return c.UploadBlob(ctx, sha, f, fi.Size())
}

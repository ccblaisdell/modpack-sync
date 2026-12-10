package desktop

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/manifest"
	"github.com/ccblaisdell/modpack-sync/internal/modinfo"
	"github.com/ccblaisdell/modpack-sync/internal/pack"
)

// Where a Details mod list came from.
const (
	ModsLive     = "live"     // read from this PC's folders just now
	ModsStored   = "stored"   // the mod list a PC last sent to the server
	ModsManifest = "manifest" // derived from the file names in the latest version
	ModsNone     = "none"     // no list is known yet
)

// DetailQuery says which pack /api/details describes: one of this PC's instances
// (Instance), an instance on another PC (PCID and Instance), or a shared pack (PackID).
type DetailQuery struct {
	Instance string
	PCID     string
	PackID   string
}

// Details is what the pack details panel shows.
type Details struct {
	Name          string `json:"name"`
	Launcher      string `json:"launcher"`
	Instance      string `json:"instance,omitempty"` // "<launcher>/<name>" when it is an instance
	PackID        string `json:"pack_id,omitempty"`
	Minecraft     string `json:"minecraft,omitempty"`
	Loader        string `json:"loader,omitempty"`
	LoaderVersion string `json:"loader_version,omitempty"`
	// Where is "This PC", another PC's name, or "Shared pack".
	Where string `json:"where"`
	PCID  string `json:"pc_id,omitempty"`
	// Online is whether the other PC has reported recently.
	Online           bool   `json:"online"`
	Status           string `json:"status,omitempty"` // this PC's sync status for a shared pack
	InstalledVersion int    `json:"installed_version,omitempty"`
	PublishedVersion int    `json:"published_version,omitempty"`

	LastPlayed *time.Time `json:"last_played,omitempty"`
	Created    *time.Time `json:"created,omitempty"`
	Worlds     int        `json:"worlds"`
	SizeBytes  int64      `json:"size_bytes"`
	MemoryMB   int        `json:"memory_mb,omitempty"`

	Mods       []modinfo.Mod `json:"mods"`
	ModsSource string        `json:"mods_source"`
	// ModsNote explains the source when it is not live, for example that the PC is off.
	ModsNote string `json:"mods_note,omitempty"`

	// Versions and OnPCs are set for shared packs.
	Versions []client.VersionSummary `json:"versions,omitempty"`
	OnPCs    []InstallPC             `json:"on_pcs,omitempty"`
	// Error is a problem that stopped part of the details from loading.
	Error string `json:"error,omitempty"`
}

// InstallPC is one PC that has a shared pack, and the version it has.
type InstallPC struct {
	PCID      string `json:"pc_id"`
	Name      string `json:"name"`
	ThisPC    bool   `json:"this_pc"`
	Online    bool   `json:"online"`
	Version   int    `json:"version"`
	OutOfDate bool   `json:"out_of_date"`
	// UnknownVersion is set when the PC has not reported which version it has.
	UnknownVersion bool `json:"unknown_version,omitempty"`
}

// Details describes one pack for the details panel.
func (s *Service) Details(ctx context.Context, q DetailQuery) (Details, error) {
	switch {
	case q.PackID != "":
		return s.sharedDetails(ctx, q.PackID)
	case q.PCID != "" && q.PCID != s.opts.Config.PCID:
		return s.remoteDetails(ctx, q.PCID, q.Instance)
	case q.Instance != "":
		return s.localDetails(ctx, q.Instance)
	}
	return Details{}, errors.New("instance or pack_id is required")
}

// localDetails reads one instance on this PC.
func (s *Service) localDetails(ctx context.Context, name string) (Details, error) {
	inst, err := launcher.Find(s.opts.Launchers(), name)
	if err != nil {
		return Details{}, err
	}
	mods, _ := modinfo.ModList(inst.Dir, inst.Launcher)
	mc, loader := pack.KnownVersions(inst)
	facts := modinfo.InstanceFacts(inst.Dir, inst.Launcher, dbTimes(inst))
	d := Details{
		Name:          inst.Name,
		Launcher:      inst.Launcher,
		Instance:      inst.Launcher + "/" + inst.Name,
		Minecraft:     mc,
		Loader:        loader.Type,
		LoaderVersion: loader.Version,
		Where:         "This PC",
		Mods:          mods,
		ModsSource:    ModsLive,
	}
	setFacts(&d, facts)
	if st, ok, err := pack.ReadState(inst.Dir); err == nil && ok && st.PackID != "" {
		d.PackID = st.PackID
		d.InstalledVersion = st.Version
		d.Status = s.packStatusOf(st.PackID)
		if err := s.addSharedInfo(ctx, &d, st.PackID); err != nil {
			d.Error = "Cannot reach the home server, so versions and the PCs that have this pack are not shown."
		}
	}
	return d, nil
}

// remoteDetails reads one instance on another PC from the server. Its mod list is
// the one that PC last sent, so it works while that PC is off.
func (s *Service) remoteDetails(ctx context.Context, pcID, instance string) (Details, error) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pcs, err := s.cli.ListPCs(lctx)
	if err != nil {
		return Details{}, errors.New("cannot reach the Pack Share server")
	}
	var pc *client.PC
	for i := range pcs {
		if pcs[i].PCID == pcID {
			pc = &pcs[i]
			break
		}
	}
	if pc == nil {
		return Details{}, errors.New("that PC is not on the Pack Share server")
	}
	var in *client.PCInstance
	for i := range pc.Instances {
		if pc.Instances[i].Launcher+"/"+pc.Instances[i].Name == instance {
			in = &pc.Instances[i]
			break
		}
	}
	if in == nil {
		return Details{}, fmt.Errorf("%s has no %s", pc.PCName, instance)
	}
	now := time.Now()
	d := Details{
		Name:             in.Name,
		Launcher:         in.Launcher,
		Instance:         instance,
		PackID:           in.PackID,
		Minecraft:        in.Minecraft,
		Loader:           in.Loader,
		LoaderVersion:    in.LoaderVersion,
		Where:            pc.PCName,
		PCID:             pc.PCID,
		Online:           pcOnline(pc.LastSeen, now),
		InstalledVersion: in.InstalledVersion,
		LastPlayed:       in.LastPlayed,
		Created:          in.Created,
		Worlds:           in.Worlds,
		SizeBytes:        in.SizeBytes,
		MemoryMB:         in.MemoryMB,
	}
	d.Mods, d.ModsSource, d.ModsNote = s.storedMods(lctx, pc, manifest.InstanceKey(in.Launcher, in.Name))
	if in.PackID != "" {
		if err := s.addSharedInfo(ctx, &d, in.PackID); err != nil {
			d.Error = "Cannot reach the home server, so versions and the PCs that have this pack are not shown."
		}
	}
	return d, nil
}

// storedMods fetches the mod list a PC last sent for one instance. It returns the
// list, where it came from, and a note when the PC is off.
func (s *Service) storedMods(ctx context.Context, pc *client.PC, key string) ([]modinfo.Mod, string, string) {
	body, err := s.cli.GetPCMods(ctx, pc.PCID, key)
	var se *client.Error
	if errors.As(err, &se) && se.Status == 404 {
		return []modinfo.Mod{}, ModsNone, "No mod list yet."
	}
	if err != nil {
		return []modinfo.Mod{}, ModsNone, "The mod list could not be loaded: " + err.Error()
	}
	note := ""
	if !pcOnline(pc.LastSeen, time.Now()) {
		note = pc.PCName + " is off. Showing the mod list from when it was last on."
	}
	mods := body.Mods
	if mods == nil {
		mods = []modinfo.Mod{}
	}
	return mods, ModsStored, note
}

// sharedDetails describes a shared pack from the server: its versions, the PCs
// that have it, and its mod list from a PC's stored copy or the latest version.
func (s *Service) sharedDetails(ctx context.Context, packID string) (Details, error) {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	latest, err := s.cli.LatestManifest(lctx, packID)
	if err != nil {
		return Details{}, fmt.Errorf("cannot load this pack from the Pack Share server: %w", err)
	}
	d := Details{
		Name:             latest.Name,
		Launcher:         latest.Launcher,
		PackID:           packID,
		Minecraft:        latest.Minecraft,
		Loader:           latest.Loader.Type,
		LoaderVersion:    latest.Loader.Version,
		Where:            "Shared pack",
		PublishedVersion: latest.Version,
		Status:           s.packStatusOf(packID),
		Mods:             []modinfo.Mod{},
		ModsSource:       ModsNone,
	}
	pcs, perr := s.cli.ListPCs(lctx)
	if perr == nil {
		if pick, ok := storedModsPC(pcs, packID, latest); ok {
			key := manifest.InstanceKey(pick.instance.Launcher, pick.instance.Name)
			d.Mods, d.ModsSource, d.ModsNote = s.storedMods(lctx, pick.pc, key)
		}
	}
	if d.ModsSource == ModsNone {
		if d.Mods = modsFromManifest(latest); len(d.Mods) > 0 {
			d.ModsSource = ModsManifest
			d.ModsNote = "No PC has sent its mod list for this pack yet. Showing the files of the latest version."
		}
	}
	if err := s.addSharedInfo(ctx, &d, packID); err != nil {
		d.Error = "Cannot reach the home server, so versions and the PCs that have this pack are not shown."
	}
	return d, nil
}

// pcWithInstance is a PC and one of its instances, the holder of a shared pack's list.
type pcWithInstance struct {
	pc       *client.PC
	instance *client.PCInstance
}

// storedModsPC finds a PC that holds an instance of the pack, preferring the
// publisher (matched by name) over one that is on the latest version.
func storedModsPC(pcs []client.PC, packID string, latest manifest.Manifest) (pcWithInstance, bool) {
	var fallback pcWithInstance
	var haveFallback bool
	for i := range pcs {
		pc := &pcs[i]
		for j := range pc.Instances {
			in := &pc.Instances[j]
			if in.PackID != packID {
				continue
			}
			cand := pcWithInstance{pc: pc, instance: in}
			if strings.EqualFold(pc.PCName, latest.PublishedBy) {
				return cand, true
			}
			if !haveFallback && in.InstalledVersion == latest.Version {
				fallback, haveFallback = cand, true
			}
		}
	}
	return fallback, haveFallback
}

// addSharedInfo fills in the versions and the PCs that have a shared pack.
func (s *Service) addSharedInfo(ctx context.Context, d *Details, packID string) error {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	versions, err := s.cli.PackVersions(lctx, packID)
	if err != nil {
		return err
	}
	pcs, err := s.cli.ListPCs(lctx)
	if err != nil {
		return err
	}
	d.Versions = versions
	if len(versions) > 0 {
		d.PublishedVersion = versions[0].Version
	}
	d.OnPCs = onPCs(pcs, packID, d.PublishedVersion, s.opts.Config.PCID, time.Now())
	return nil
}

// onPCs lists the PCs that have an instance of the pack, sorted by name. A PC
// whose version is older than the latest is flagged as out of date.
func onPCs(pcs []client.PC, packID string, latest int, ownPCID string, now time.Time) []InstallPC {
	out := []InstallPC{}
	for _, pc := range pcs {
		for _, in := range pc.Instances {
			if in.PackID != packID {
				continue
			}
			out = append(out, InstallPC{
				PCID:           pc.PCID,
				Name:           pc.PCName,
				ThisPC:         pc.PCID == ownPCID,
				Online:         pcOnline(pc.LastSeen, now),
				Version:        in.InstalledVersion,
				OutOfDate:      in.InstalledVersion > 0 && in.InstalledVersion < latest,
				UnknownVersion: in.InstalledVersion == 0,
			})
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// packStatusOf returns this PC's sync status for a pack from the last pass, or "" if unknown.
func (s *Service) packStatusOf(packID string) string {
	s.mu.Lock()
	results := s.results
	s.mu.Unlock()
	if ps, ok := statusByPack(results)[packID]; ok {
		return ps.status
	}
	return ""
}

// modsFromManifest derives a mod list from a manifest's file paths: the mods,
// resource packs and shader packs it carries. Other synced folders are left out.
func modsFromManifest(m manifest.Manifest) []modinfo.Mod {
	out := []modinfo.Mod{}
	for _, f := range m.Files {
		root, rest, ok := strings.Cut(f.Path, "/")
		if !ok || strings.Contains(rest, "/") {
			continue
		}
		kind := map[string]string{"mods": modinfo.KindMod, "resourcepacks": modinfo.KindResourcePack, "shaderpacks": modinfo.KindShaderPack}[root]
		if kind == "" {
			continue
		}
		disabled := strings.HasSuffix(rest, ".disabled")
		core := strings.TrimSuffix(rest, ".disabled")
		name := strings.TrimSuffix(strings.TrimSuffix(core, ".jar"), ".zip")
		out = append(out, modinfo.Mod{Name: name, File: rest, Kind: kind, Disabled: disabled})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].File < out[j].File
	})
	return out
}

// setFacts copies instance facts into the details.
func setFacts(d *Details, f modinfo.Facts) {
	d.Created = timePtr(f.Created)
	d.LastPlayed = timePtr(f.LastPlayed)
	d.Worlds = f.Worlds
	d.SizeBytes = f.SizeBytes
	d.MemoryMB = f.MemoryMB
}

// pcOnline reports whether a PC that last reported at seen is on.
func pcOnline(seen, now time.Time) bool {
	return now.Sub(seen) < onlineWithin
}

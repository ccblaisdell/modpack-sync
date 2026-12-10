package desktop

import (
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/modinfo"
	"github.com/ccblaisdell/modpack-sync/internal/modrinthdb"
)

// scanned is what the last sync pass learned about one local instance's contents.
// The pass runs every poll interval, so the UI and the inventory reuse it instead
// of walking every instance on each request.
type scanned struct {
	mods  []modinfo.Mod
	hash  string // modinfo.HashList of mods
	facts modinfo.Facts
}

// dbTimes returns the created and last-played times the Modrinth App records for
// an instance. Other launchers, and instances the app's database does not know,
// give zero times.
func dbTimes(inst launcher.Instance) modinfo.DBTimes {
	if inst.Launcher != launcher.NameModrinth || inst.DataDir == "" {
		return modinfo.DBTimes{}
	}
	info, ok, err := modrinthdb.Lookup(inst.DataDir, inst.Name)
	if err != nil || !ok {
		return modinfo.DBTimes{}
	}
	return modinfo.DBTimes{Created: info.Created, LastPlayed: info.LastPlayed}
}

// scanInstance reads one instance's mod list, hash and facts.
func scanInstance(inst launcher.Instance) scanned {
	mods, _ := modinfo.ModList(inst.Dir, inst.Launcher)
	return scanned{
		mods:  mods,
		hash:  modinfo.HashList(mods),
		facts: modinfo.InstanceFacts(inst.Dir, inst.Launcher, dbTimes(inst)),
	}
}

// scanLocal reads every local instance and keeps the results for the UI and the
// next inventory push. The whole map is replaced, so readers never see a mix.
func (s *Service) scanLocal(launchers []launcher.Launcher) {
	out := map[string]scanned{}
	for _, l := range launchers {
		insts, err := l.Instances()
		if err != nil {
			s.opts.Logger.Warn("cannot list instances", "launcher", l.Name(), "err", err)
			continue
		}
		for _, inst := range insts {
			out[inst.Launcher+"/"+inst.Name] = scanInstance(inst)
		}
	}
	s.scanMu.Lock()
	s.scans = out
	s.scanMu.Unlock()
}

// timePtr returns a pointer to t, or nil when t is the zero time, so JSON can omit it.
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// scanSnapshot returns the latest scan, keyed by "<launcher>/<name>". The caller
// must not modify it.
func (s *Service) scanSnapshot() map[string]scanned {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	return s.scans
}

package pack

import (
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// PokeFile is created and deleted in an instance's mods/ folder to make the
// Modrinth App's file watcher notice a change.
const PokeFile = ".packshare-poke"

// Poker remembers Modrinth instances that changed while the Modrinth App was not
// running. The app only notices file changes while it runs, so once it is running
// Flush pokes each remembered instance's mods/ folder and forgets it.
type Poker struct {
	// AppRunning reports whether the Modrinth App is running. Required.
	AppRunning func() (bool, error)
	// Poke touches the watched folder of one instance. Nil means PokeDir.
	Poke func(instDir string) error

	mu      sync.Mutex
	pending map[string]bool
}

// Add remembers an instance folder whose files changed.
func (p *Poker) Add(instDir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending == nil {
		p.pending = map[string]bool{}
	}
	p.pending[instDir] = true
}

// Pending returns the remembered instance folders, sorted.
func (p *Poker) Pending() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.pending))
	for d := range p.pending {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// Flush pokes every remembered instance if the Modrinth App is running, then
// clears the list. Instances whose poke fails are kept for the next flush.
// It returns how many instances were poked.
func (p *Poker) Flush() (int, error) {
	if len(p.Pending()) == 0 {
		return 0, nil
	}
	running, err := p.AppRunning()
	if err != nil {
		return 0, err
	}
	if !running {
		return 0, nil
	}
	poke := p.Poke
	if poke == nil {
		poke = PokeDir
	}
	poked := 0
	var firstErr error
	for _, dir := range p.Pending() {
		if err := poke(dir); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		p.forget(dir)
		poked++
	}
	return poked, firstErr
}

func (p *Poker) forget(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pending, dir)
}

// PokeDir creates and deletes mods/.packshare-poke inside an instance folder.
func PokeDir(instDir string) error {
	modsDir := filepath.Join(instDir, "mods")
	if err := os.MkdirAll(modsDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(modsDir, PokeFile)
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Remove(path)
}

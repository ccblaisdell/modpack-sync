package pack

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPokerWaitsForTheAppThenPokesOnce(t *testing.T) {
	running := false
	var poked []string
	p := &Poker{
		AppRunning: func() (bool, error) { return running, nil },
		Poke: func(dir string) error {
			poked = append(poked, dir)
			return nil
		},
	}
	p.Add("/inst/a")
	p.Add("/inst/a") // same folder twice is still one poke
	p.Add("/inst/b")

	if n, err := p.Flush(); err != nil || n != 0 || len(poked) != 0 {
		t.Fatalf("app closed: flush = %d, %v, poked %v", n, err, poked)
	}
	if got := p.Pending(); len(got) != 2 {
		t.Fatalf("pending = %v, want 2 folders", got)
	}

	running = true
	if n, err := p.Flush(); err != nil || n != 2 {
		t.Fatalf("app running: flush = %d, %v", n, err)
	}
	if len(poked) != 2 || poked[0] != "/inst/a" || poked[1] != "/inst/b" {
		t.Errorf("poked = %v", poked)
	}
	if got := p.Pending(); len(got) != 0 {
		t.Errorf("pending after poke = %v", got)
	}
	if n, _ := p.Flush(); n != 0 || len(poked) != 2 {
		t.Errorf("second flush poked again: n=%d poked=%v", n, poked)
	}
}

func TestPokerKeepsFailedFolders(t *testing.T) {
	p := &Poker{
		AppRunning: func() (bool, error) { return true, nil },
		Poke: func(dir string) error {
			if dir == "/bad" {
				return errors.New("disk full")
			}
			return nil
		},
	}
	p.Add("/good")
	p.Add("/bad")
	n, err := p.Flush()
	if err == nil || n != 1 {
		t.Fatalf("flush = %d, %v; want 1 poked and an error", n, err)
	}
	if got := p.Pending(); len(got) != 1 || got[0] != "/bad" {
		t.Errorf("pending = %v, want [/bad]", got)
	}
}

func TestPokerReportsProcessCheckErrors(t *testing.T) {
	p := &Poker{AppRunning: func() (bool, error) { return false, errors.New("no ps") }}
	p.Add("/inst")
	if _, err := p.Flush(); err == nil {
		t.Error("process check error was swallowed")
	}
}

func TestPokeDirTouchesModsFolderAndLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := PokeDir(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "mods"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("mods folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mods", PokeFile)); !os.IsNotExist(err) {
		t.Errorf("poke file left behind: %v", err)
	}
}

func TestMatchModrinthApp(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"mac app", []string{"/Applications/Modrinth App.app/Contents/MacOS/Modrinth App"}, true},
		{"linux app", []string{"/usr/bin/ModrinthApp --no-sandbox"}, true},
		{"theseus", []string{"/opt/theseus/launcher"}, true},
		{"windows app", []string{`Modrinth App.exe C:\Program Files\Modrinth App\Modrinth App.exe`}, true},
		{"game only", []string{"/usr/bin/java -Xmx4G -Djava.library.path=/home/u/.local/share/ModrinthApp/meta/natives -cp x net.minecraft.Main"}, false},
		{"unrelated", []string{"/usr/bin/bash", "/usr/bin/vim notes.txt"}, false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		if got := matchModrinthApp(tc.lines); got != tc.want {
			t.Errorf("%s: matchModrinthApp = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// fakeProcesses replaces the process listing for one test.
func fakeProcesses(t *testing.T, lines []string) {
	t.Helper()
	old := processLines
	processLines = func(string) ([]string, error) { return lines, nil }
	t.Cleanup(func() { processLines = old })
}

func TestModrinthAppRunningUsesProcessList(t *testing.T) {
	fakeProcesses(t, []string{"/usr/bin/java -Dmodrinth=ModrinthApp/profiles/x"})
	if running, err := ModrinthAppRunning(); err != nil || running {
		t.Errorf("game alone: running=%v err=%v", running, err)
	}
	fakeProcesses(t, []string{"/Applications/Modrinth App.app/Contents/MacOS/Modrinth App"})
	if running, err := ModrinthAppRunning(); err != nil || !running {
		t.Errorf("app open: running=%v err=%v", running, err)
	}
}

func TestMinecraftRunningUnchanged(t *testing.T) {
	dir := "/home/u/profiles/Skyblock"
	fakeProcesses(t, []string{"/usr/bin/java -cp libs --gameDir /home/u/profiles/Skyblock net.Main"})
	if running, _ := MinecraftRunning(dir); !running {
		t.Error("java with the instance dir not seen as running")
	}
	fakeProcesses(t, []string{"/Applications/Modrinth App.app/Contents/MacOS/Modrinth App"})
	if running, _ := MinecraftRunning(dir); running {
		t.Error("the app alone counted as Minecraft")
	}
}

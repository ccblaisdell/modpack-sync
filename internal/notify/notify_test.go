package notify

import (
	"strings"
	"testing"
)

func TestDarwinPassesTextAsArgumentsNotScript(t *testing.T) {
	// Quotes and backslashes in the text must never reach the AppleScript source.
	title := `Pack Share`
	body := `Skyblock "v2" installed: a \ b" & do shell script "rm -rf ~"`
	cmd := commandFor("darwin", title, body)
	if cmd.Args[0] != "osascript" {
		t.Fatalf("command = %v", cmd.Args)
	}
	for _, arg := range cmd.Args[1:] {
		if strings.HasPrefix(arg, "-e") || arg == "-e" {
			if strings.Contains(arg, body) {
				t.Errorf("text spliced into script: %q", arg)
			}
		}
	}
	if got := cmd.Args[len(cmd.Args)-2:]; got[0] != body || got[1] != title {
		t.Errorf("trailing args = %q, want body then title", got)
	}
}

func TestLinuxUsesNotifySend(t *testing.T) {
	cmd := commandFor("linux", "Pack Share", "Skyblock v2 installed")
	want := []string{"notify-send", "Pack Share", "Skyblock v2 installed"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("args = %q", cmd.Args)
	}
	for i := range want {
		if cmd.Args[i] != want[i] {
			t.Errorf("arg %d = %q, want %q", i, cmd.Args[i], want[i])
		}
	}
}

func TestWindowsSendsTextInEnvironment(t *testing.T) {
	cmd := commandFor("windows", "Pack Share", `say "hi"; calc`)
	if cmd.Args[0] != "powershell" {
		t.Fatalf("command = %v", cmd.Args)
	}
	script := cmd.Args[len(cmd.Args)-1]
	if strings.Contains(script, `say "hi"`) {
		t.Error("text spliced into the PowerShell script")
	}
	env := strings.Join(cmd.Env, "\n")
	if !strings.Contains(env, "PACKSHARE_TITLE=Pack Share") || !strings.Contains(env, `PACKSHARE_BODY=say "hi"; calc`) {
		t.Error("text missing from the environment")
	}
	hidden := false
	for i, a := range cmd.Args {
		if a == "-WindowStyle" && i+1 < len(cmd.Args) && cmd.Args[i+1] == "Hidden" {
			hidden = true
		}
	}
	if !hidden {
		t.Error("PowerShell is not started hidden")
	}
}

func TestFuncAdapter(t *testing.T) {
	var got string
	var n Notifier = Func(func(title, body string) error {
		got = title + "|" + body
		return nil
	})
	if err := n.Notify("Pack Share", "hello"); err != nil || got != "Pack Share|hello" {
		t.Errorf("got %q, err %v", got, err)
	}
}

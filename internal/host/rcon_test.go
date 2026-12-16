package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRCON runs an RCON server on a random localhost port. replies maps a command
// to the parts of its reply, so long replies can be split across packets.
func fakeRCON(t *testing.T, password string, replies map[string][]string) int {
	return fakeRCONRecording(t, password, replies, nil)
}

// fakeRCONRecording is fakeRCON that also passes each non-empty command it receives to record.
func fakeRCONRecording(t *testing.T, password string, replies map[string][]string, record func(string)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveRCON(conn, password, replies, record)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func serveRCON(conn net.Conn, password string, replies map[string][]string, record func(string)) {
	defer conn.Close()
	id, typ, body, err := readRCON(conn)
	if err != nil || typ != rconAuth {
		return
	}
	if body != password {
		writeRCON(conn, -1, rconExec, "")
		return
	}
	writeRCON(conn, id, rconResponse, "")
	writeRCON(conn, id, rconExec, "")
	for {
		id, typ, body, err := readRCON(conn)
		if err != nil {
			return
		}
		if typ != rconExec {
			continue
		}
		if body == "" {
			writeRCON(conn, id, rconResponse, "")
			continue
		}
		if record != nil {
			record(body)
		}
		for _, part := range replies[body] {
			writeRCON(conn, id, rconResponse, part)
		}
	}
}

func rconHost(t *testing.T, password string, replies map[string][]string) *Host {
	t.Helper()
	root := t.TempDir()
	cfg := DefaultConfig(root)
	cfg.RCONPort = fakeRCON(t, password, replies)
	h := &Host{Cfg: cfg, Runner: &fakeRunner{}}
	if err := os.WriteFile(filepath.Join(root, "rcon.password"), []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestRCONCommandAcrossPackets(t *testing.T) {
	h := rconHost(t, "secret", map[string][]string{
		"say hi": {"[Server] hi ", "to everyone"},
	})
	out, err := h.Command(context.Background(), "say hi")
	if err != nil {
		t.Fatal(err)
	}
	if out != "[Server] hi to everyone" {
		t.Errorf("reply = %q", out)
	}
}

func TestRCONWrongPassword(t *testing.T) {
	h := rconHost(t, "secret", nil)
	if err := os.WriteFile(h.rconPasswordFile(), []byte("nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Command(context.Background(), "list"); !errors.Is(err, ErrAuth) {
		t.Errorf("err = %v, want ErrAuth", err)
	}
}

func TestRCONRejectsBadCommands(t *testing.T) {
	h := rconHost(t, "secret", nil)
	for _, cmd := range []string{"", "   ", "say a\nstop", strings.Repeat("x", maxCommand+1)} {
		if _, err := h.Command(context.Background(), cmd); err == nil {
			t.Errorf("command %q: want error", cmd[:min(len(cmd), 12)])
		}
	}
}

func TestPlayersParsesList(t *testing.T) {
	h := rconHost(t, "secret", map[string][]string{
		"list": {"There are 2 of a max of 20 players online: alice, bob"},
	})
	names, err := h.Players(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(names) != "[alice bob]" {
		t.Errorf("players = %v", names)
	}
}

func TestPlayersNobodyOnline(t *testing.T) {
	h := rconHost(t, "secret", map[string][]string{
		"list": {"There are 0 of a max of 20 players online: "},
	})
	names, err := h.Players(context.Background())
	if err != nil || len(names) != 0 {
		t.Errorf("players = %v, %v; want none", names, err)
	}
}

func TestConsoleStripsColour(t *testing.T) {
	h := &Host{Cfg: DefaultConfig(t.TempDir()), Runner: &logRunner{out: "\x1b[32m[Server thread/INFO]\x1b[0m started\r\n>....\x1b[K[16:52] done\r\n"}}
	text, err := h.Console(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	if text != "[Server thread/INFO] started\n[16:52] done\n" {
		t.Errorf("console = %q", text)
	}
}

// logRunner returns fixed output for docker logs.
type logRunner struct{ out string }

func (l *logRunner) Run(_ context.Context, _, _ string, _ ...string) (string, error) {
	return l.out, nil
}

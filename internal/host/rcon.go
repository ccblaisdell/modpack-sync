package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RCONPort is the default RCON port of the server, bound to this machine only.
const RCONPort = 25575

const (
	rconAuth     = 3
	rconExec     = 2
	rconResponse = 0
	rconMaxBody  = 4096 // Source RCON limit on a request body
	maxCommand   = 1000
)

var (
	ErrNotRunning = errors.New("the server is not running")
	ErrAuth       = errors.New("the RCON password was refused")
	ErrPaused     = errors.New("the server is asleep; it wakes when a player connects")
)

// rconExchange runs one command over an open RCON connection. Minecraft can split
// a long reply across packets, so after the command it sends an empty request
// with a second ID; the reply to that ID marks the end.
func rconExchange(conn net.Conn, command string) (string, error) {
	if err := writeRCON(conn, 1, rconExec, command); err != nil {
		return "", err
	}
	if err := writeRCON(conn, 2, rconExec, ""); err != nil {
		return "", err
	}
	var out strings.Builder
	for {
		id, _, body, err := readRCON(conn)
		if err != nil {
			return "", err
		}
		switch id {
		case 1:
			out.WriteString(body)
		case 2:
			return out.String(), nil
		}
	}
}

// rconLogin authenticates the connection. The server first sends an empty
// response packet, then the auth answer, whose ID is -1 when the password is wrong.
func rconLogin(conn net.Conn, password string) error {
	if err := writeRCON(conn, 1, rconAuth, password); err != nil {
		return err
	}
	for {
		id, typ, _, err := readRCON(conn)
		if err != nil {
			return err
		}
		if typ == rconResponse {
			continue
		}
		if id == -1 {
			return ErrAuth
		}
		return nil
	}
}

func writeRCON(w io.Writer, id, typ int32, body string) error {
	if len(body) > rconMaxBody {
		return fmt.Errorf("command longer than %d bytes", rconMaxBody)
	}
	size := int32(4 + 4 + len(body) + 2)
	buf := make([]byte, 4+int(size))
	binary.LittleEndian.PutUint32(buf[0:], uint32(size))
	binary.LittleEndian.PutUint32(buf[4:], uint32(id))
	binary.LittleEndian.PutUint32(buf[8:], uint32(typ))
	copy(buf[12:], body)
	_, err := w.Write(buf)
	return err
}

func readRCON(r io.Reader) (id int32, typ int32, body string, err error) {
	var size int32
	if err = binary.Read(r, binary.LittleEndian, &size); err != nil {
		return
	}
	if size < 10 || size > 4096+10 {
		err = fmt.Errorf("RCON packet of %d bytes", size)
		return
	}
	payload := make([]byte, size)
	if _, err = io.ReadFull(r, payload); err != nil {
		return
	}
	id = int32(binary.LittleEndian.Uint32(payload[0:]))
	typ = int32(binary.LittleEndian.Uint32(payload[4:]))
	body = string(bytes.TrimRight(payload[8:len(payload)-2], "\x00"))
	return
}

// rconCall connects, logs in and runs one command.
func (h *Host) rconCall(ctx context.Context, command string) (string, error) {
	if h.Paused() {
		// A paused server cannot answer; asking would only wait for the timeout.
		return "", ErrPaused
	}
	password, err := h.rconPassword()
	if err != nil {
		return "", fmt.Errorf("RCON is not set up yet; start the server once: %w", err)
	}
	var d net.Dialer
	d.Timeout = 5 * time.Second
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(h.Cfg.RCONPort)))
	if err != nil {
		return "", ErrNotRunning
	}
	defer conn.Close()
	// Leave Nagle's algorithm on. With it off, the server often dropped the
	// connection before replying (about 4 in 10 calls on the host machine).
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(false)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	conn.SetDeadline(deadline)
	if err := rconLogin(conn, password); err != nil {
		return "", err
	}
	return rconExchange(conn, command)
}

// Command runs one server console command and returns the server's reply.
func (h *Host) Command(ctx context.Context, command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", errors.New("command is empty")
	}
	if len(command) > maxCommand || strings.ContainsAny(command, "\r\n\x00") {
		return "", errors.New("command must be one line of up to 1000 characters")
	}
	return h.rconCall(ctx, command)
}

var playersRE = regexp.MustCompile(`There are (\d+) of a max of (\d+) players online:?\s*(.*)`)

// Players returns the names of players online, from the server's list command.
func (h *Host) Players(ctx context.Context) ([]string, error) {
	out, err := h.rconCall(ctx, "list")
	if err != nil {
		return nil, err
	}
	m := playersRE.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return nil, fmt.Errorf("unexpected reply to list: %q", out)
	}
	names := []string{}
	for _, n := range strings.Split(m[3], ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

// Console returns the last lines of the server's log, with terminal colour codes removed.
func (h *Host) Console(ctx context.Context, lines int) (string, error) {
	if lines < 1 {
		lines = 200
	}
	if lines > 2000 {
		lines = 2000
	}
	out, err := h.Runner.Run(ctx, h.Cfg.Root, "docker", "logs", "--tail", strconv.Itoa(lines), h.Cfg.ContainerName)
	if err != nil {
		return "", ErrNotRunning
	}
	return stripANSI(out), nil
}

var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]")

// promptRE matches the "> ...." prompt the server's terminal writes in front of a line.
var promptRE = regexp.MustCompile(`(?m)^>\.+`)

// stripANSI turns the server's terminal output into plain log lines.
func stripANSI(s string) string {
	s = ansiRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = promptRE.ReplaceAllString(s, "")
	return s
}

func (h *Host) rconPasswordFile() string { return filepath.Join(h.Cfg.Root, "rcon.password") }

// rconPassword reads the RCON password the container was started with.
func (h *Host) rconPassword() (string, error) {
	b, err := os.ReadFile(h.rconPasswordFile())
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(string(b))
	if p == "" {
		return "", errors.New("empty RCON password")
	}
	return p, nil
}

// ensureRCONPassword creates the RCON password on first use. The file is
// readable only by this user; the container reads it through a bind mount.
func (h *Host) ensureRCONPassword() error {
	if _, err := h.rconPassword(); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) && !strings.Contains(err.Error(), "empty") {
		return err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	return os.WriteFile(h.rconPasswordFile(), []byte(hex.EncodeToString(raw)+"\n"), 0o600)
}

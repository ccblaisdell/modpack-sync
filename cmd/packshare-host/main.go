// Command packshare-host runs one Pack Share pack as a Minecraft server in Docker.
// It is a CLI only for now: sync a pack, start, stop, or check status.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/host"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "packshare-host:", err)
		os.Exit(1)
	}
}

const usage = `usage:
  packshare-host sync --pack ID [--version N] [--server URL[,URL...]] [--root DIR] [--memory 6G] [--port 25565]
  packshare-host start [--root DIR]
  packshare-host stop [--root DIR]
  packshare-host status [--root DIR]
  packshare-host serve --url http://HOST:8766 [--addr :8766] [--name "Minecraft (MBP)"] [--host-id mbp2015] [--server URL[,URL...]] [--root DIR] [--token-file FILE]

--server defaults to $PACKSHARE_SERVER. --root defaults to /srv/packshare-host.
serve needs two tokens. The host token (for PC apps) comes from $PACKSHARE_HOST_TOKEN or --token-file (default <root>/host-token). The publish token (to report to the Pack Share server) comes from $PACKSHARE_PUBLISH_TOKEN or <root>/publish-token.
Client-only files go in <root>/excludes/<pack_id>.json as {"paths": ["mods/x-*.jar"]}.
`

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return nil
	case "sync":
		return cmdSync(rest, stdout)
	case "start", "stop", "status":
		return cmdSimple(cmd, rest, stdout)
	case "serve":
		return cmdServe(rest, stdout)
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

type commonFlags struct {
	root   string
	memory string
	port   int
}

func addCommon(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.root, "root", "/srv/packshare-host", "directory for data, state and compose.yaml")
	fs.StringVar(&c.memory, "memory", "6G", "Java heap and container memory limit (for example 6G)")
	fs.IntVar(&c.port, "port", 25565, "host port for the Minecraft server")
}

func newHost(c commonFlags, servers string) *host.Host {
	cfg := host.DefaultConfig(c.root)
	cfg.Memory = c.memory
	cfg.Port = c.port
	return &host.Host{
		Cfg:    cfg,
		Source: client.NewPool(splitURLs(servers), ""),
		Runner: host.ExecRunner{},
	}
}

func cmdSync(args []string, stdout io.Writer) error {
	var c commonFlags
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	addCommon(fs, &c)
	packID := fs.String("pack", "", "pack ID to run (required)")
	version := fs.Int("version", 0, "version to run (default: latest)")
	servers := fs.String("server", os.Getenv("PACKSHARE_SERVER"), "Pack Share server URL, comma-separated for fallbacks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *packID == "" {
		return errors.New("sync needs --pack")
	}
	if *servers == "" {
		return errors.New("sync needs --server or $PACKSHARE_SERVER")
	}
	h := newHost(c, *servers)
	s, err := h.Sync(context.Background(), *packID, *version)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "running %s v%d (%s)\n", s.PackID, s.Version, s.Name)
	return nil
}

func cmdSimple(cmd string, args []string, stdout io.Writer) error {
	var c commonFlags
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Start, stop and status never talk to the Pack Share server.
	h := newHost(c, "")
	ctx := context.Background()
	switch cmd {
	case "start":
		return h.Start(ctx)
	case "stop":
		return h.Stop(ctx)
	default:
		st, err := h.Status(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(st)
	}
}

func cmdServe(args []string, stdout io.Writer) error {
	var c commonFlags
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addCommon(fs, &c)
	addr := fs.String("addr", ":8766", "address to listen on")
	url := fs.String("url", "", "address PC apps use to reach this host, for example http://100.109.253.87:8766 (required)")
	name := fs.String("name", "Minecraft host", "name shown in the Pack Share app")
	hostID := fs.String("host-id", "mbp2015", "ID on the Pack Share server")
	servers := fs.String("server", os.Getenv("PACKSHARE_SERVER"), "Pack Share server URL, comma-separated for fallbacks")
	tokenFile := fs.String("token-file", "", "file holding the host token (default <root>/host-token)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *url == "" {
		return errors.New("serve needs --url")
	}
	if *servers == "" {
		return errors.New("serve needs --server or $PACKSHARE_SERVER")
	}
	token, err := loadSecret("PACKSHARE_HOST_TOKEN", *tokenFile, filepath.Join(c.root, "host-token"), "host token")
	if err != nil {
		return err
	}
	publish, err := loadSecret("PACKSHARE_PUBLISH_TOKEN", "", filepath.Join(c.root, "publish-token"), "publish token")
	if err != nil {
		return err
	}
	h := newHost(c, *servers)
	pool := client.NewPool(splitURLs(*servers), publish)
	agent := &host.Agent{
		Host:   h,
		HostID: *hostID,
		Name:   *name,
		URL:    *url,
		Token:  token,
		Report: pool,
		Log:    slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	// Load saved events before the loops can record new ones, so IDs continue.
	agent.OpenEventLog()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go agent.ReportLoop(ctx, time.Minute)
	go agent.MetricsLoop(ctx, 30*time.Second)
	go agent.BackupLoop(ctx, time.Hour)
	go agent.ScheduleLoop(ctx, time.Minute)
	go agent.FollowLoop(ctx, host.FollowEvery)

	srv := &http.Server{Addr: *addr, Handler: agent.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	fmt.Fprintf(stdout, "packshare-host serving %s as %s\n", *addr, *hostID)
	err = srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		agent.Wait()
		return nil
	}
	return err
}

// loadSecret reads a token from an environment variable, or else from file (or
// defaultFile when file is empty).
func loadSecret(env, file, defaultFile, what string) (string, error) {
	if t := strings.TrimSpace(os.Getenv(env)); t != "" {
		return t, nil
	}
	if file == "" {
		file = defaultFile
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("no %s: set %s or create %s", what, env, file)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return t, nil
}

func splitURLs(s string) []string {
	var urls []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimSpace(u); u != "" {
			urls = append(urls, u)
		}
	}
	return urls
}

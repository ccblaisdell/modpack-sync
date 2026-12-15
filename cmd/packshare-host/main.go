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
	"os"
	"strings"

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

--server defaults to $PACKSHARE_SERVER. --root defaults to /srv/packshare-host.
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
	var urls []string
	for _, s := range strings.Split(servers, ",") {
		if s = strings.TrimSpace(s); s != "" {
			urls = append(urls, s)
		}
	}
	return &host.Host{
		Cfg:    cfg,
		Source: client.NewPool(urls, ""),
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

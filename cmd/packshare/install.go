package main

import (
	"flag"
	"io"
	"runtime"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/install"
)

// serverList is a repeatable flag. Each value may hold several URLs separated by commas.
type serverList []string

func (l *serverList) String() string { return strings.Join(*l, ",") }

func (l *serverList) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

// cmdInstall sets this user up to run Pack Share at login, with a shortcut to its window.
func cmdInstall(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	server := fs.String("server", "", "Pack Share server URL to save in config.json")
	token := fs.String("publish-token", "", "publish token to save in config.json (only PCs that publish need one)")
	fallbacks := serverList{}
	fs.Var(&fallbacks, "fallback-server", "backup server URL to try when --server is unreachable, e.g. a Tailscale address; repeatable or comma-separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Only the flags that were given change config.json. A --fallback-server with
	// no URL in it clears the saved fallbacks.
	var opts install.Options
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "server":
			opts.Server = server
		case "publish-token":
			opts.PublishToken = token
		case "fallback-server":
			opts.FallbackServers = append([]string{}, fallbacks...)
		}
	})
	p, err := install.DefaultPaths(runtime.GOOS)
	if err != nil {
		return err
	}
	return install.Install(p, opts, install.ExecRunner, stdout)
}

// cmdUninstall stops Pack Share and removes its autostart and shortcuts.
func cmdUninstall(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	purge := fs.Bool("purge", false, "also remove the program folder and config.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p, err := install.DefaultPaths(runtime.GOOS)
	if err != nil {
		return err
	}
	return install.Uninstall(p, install.ExecRunner, *purge, stdout)
}

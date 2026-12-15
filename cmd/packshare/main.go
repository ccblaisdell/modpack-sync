// Command packshare publishes modpack instances from the Modrinth App or the
// CurseForge App to a Pack Share server, and syncs published packs into this PC's
// launchers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/ccblaisdell/modpack-sync/internal/client"
	"github.com/ccblaisdell/modpack-sync/internal/desktop"
	"github.com/ccblaisdell/modpack-sync/internal/launcher"
	"github.com/ccblaisdell/modpack-sync/internal/pack"
	"github.com/ccblaisdell/modpack-sync/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "packshare:", err)
		os.Exit(1)
	}
	if restartRequested.Load() {
		os.Exit(relaunch())
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage:
  packshare                  same as "run"
  packshare run [--open] [--config FILE]
  packshare instances
  packshare publish --server URL --instance "<launcher>/<name>" [--token T] [--pack-id ID]
                    [--note "..."] [--minecraft 1.20.1] [--loader fabric[:0.16.9]]
  packshare sync --server URL [--dry-run]
  packshare install [--server URL] [--publish-token T] [--fallback-server URL]...
  packshare uninstall [--purge]
  packshare update           check for a newer release now and install it
  packshare version

--server and --token default to $PACKSHARE_SERVER and $PACKSHARE_PUBLISH_TOKEN.
install copies packshare to a per-user folder, starts it at login, and adds a
"Pack Share" shortcut to the window. --server, --publish-token and --fallback-server
(repeatable or comma-separated) save into config.json.
The app checks for updates by itself every hour and soon after it wakes from sleep;
set "auto_update": false in config.json to stop that.
uninstall removes the autostart and shortcuts; --purge also removes the program and config.
`)
}

func run(args []string, stdout, stderr io.Writer) error {
	// With no command, or only flags, start the app.
	if len(args) == 0 || (strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help") {
		args = append([]string{"run"}, args...)
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:], stdout)
	case "instances":
		return cmdInstances(stdout)
	case "publish":
		return cmdPublish(args[1:], stdout)
	case "sync":
		return cmdSync(args[1:], stdout)
	case "install":
		return cmdInstall(args[1:], stdout)
	case "uninstall":
		return cmdUninstall(args[1:], stdout)
	case "update":
		return cmdUpdate(stdout)
	case "version", "--version":
		fmt.Fprintln(stdout, version.Version)
		return nil
	case "help", "-h", "--help":
		usage(stdout)
		return nil
	default:
		usage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// launchers returns the default launchers, warning about any that cannot be located.
func launchers() []launcher.Launcher {
	ls, err := launcher.Defaults()
	if err != nil {
		slog.Warn("some launchers could not be located", "err", err)
	}
	return ls
}

func cmdInstances(stdout io.Writer) error {
	for _, l := range launchers() {
		insts, err := l.Instances()
		if err != nil {
			return fmt.Errorf("listing %s: %w", l.Name(), err)
		}
		fmt.Fprintf(stdout, "%s (%d)\n", l.Name(), len(insts))
		for _, inst := range insts {
			fmt.Fprintf(stdout, "  %s/%s\t%s\n", inst.Launcher, inst.Name, inst.Dir)
		}
	}
	return nil
}

// findInstance resolves "<launcher>/<name>" against the local launchers.
func findInstance(ref string) (launcher.Instance, error) {
	return launcher.Find(launchers(), ref)
}

// serverFlags adds the --server and --token flags, with environment fallbacks.
func serverFlags(fs *flag.FlagSet) (server, token *string) {
	server = fs.String("server", os.Getenv("PACKSHARE_SERVER"), "Pack Share server URL")
	token = fs.String("token", os.Getenv("PACKSHARE_PUBLISH_TOKEN"), "publish token")
	return server, token
}

func cmdPublish(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	server, token := serverFlags(fs)
	instRef := fs.String("instance", "", `instance as "<launcher>/<name>"`)
	packID := fs.String("pack-id", "", "pack ID (default: remembered in the instance, or a new one)")
	note := fs.String("note", "", "what changed in this version")
	minecraft := fs.String("minecraft", "", "Minecraft version (default: read from the launcher when possible)")
	loader := fs.String("loader", "", `mod loader as "type" or "type:version" (default: read from the launcher)`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *instRef == "" {
		return errors.New("publish needs --server and --instance")
	}
	if *token == "" {
		return errors.New("publish needs --token (or $PACKSHARE_PUBLISH_TOKEN)")
	}
	inst, err := findInstance(*instRef)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	c := client.New(*server, *token)
	m, err := pack.Publish(context.Background(), c, inst, pack.PublishOptions{
		PackID:      *packID,
		Note:        *note,
		Minecraft:   *minecraft,
		Loader:      *loader,
		PublishedBy: host,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "published %s (%s) v%d: %d files, minecraft %q, loader %s\n",
		m.Name, m.PackID, m.Version, len(m.Files), m.Minecraft, strings.TrimSpace(m.Loader.Type+" "+m.Loader.Version))
	if m.Minecraft == "" {
		fmt.Fprintln(stdout, "warning: no Minecraft version recorded; pass --minecraft")
	}
	return nil
}

func cmdSync(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	server, token := serverFlags(fs)
	dryRun := fs.Bool("dry-run", false, "report what would change without changing anything")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" {
		return errors.New("sync needs --server (or $PACKSHARE_SERVER)")
	}
	imports, err := desktop.DefaultImportsDir()
	if err != nil {
		return err
	}
	c := client.New(*server, *token)
	results, err := pack.Sync(context.Background(), c, launchers(), pack.SyncOptions{
		DryRun:     *dryRun,
		ImportsDir: imports,
	})
	if err != nil {
		return err
	}
	for _, r := range results {
		fmt.Fprintln(stdout, r.Line())
	}
	return nil
}

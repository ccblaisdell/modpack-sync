package main

import (
	"flag"
	"io"
	"runtime"

	"github.com/ccblaisdell/modpack-sync/internal/install"
)

// cmdInstall sets this user up to run Pack Share at login, with a shortcut to its window.
func cmdInstall(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	server := fs.String("server", "", "Pack Share server URL to save in config.json")
	token := fs.String("publish-token", "", "publish token to save in config.json (only PCs that publish need one)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Only the flags that were given change config.json.
	var opts install.Options
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "server":
			opts.Server = server
		case "publish-token":
			opts.PublishToken = token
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

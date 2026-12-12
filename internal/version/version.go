// Package version holds the build's version, set at release time with
// -ldflags "-X github.com/ccblaisdell/modpack-sync/internal/version.Version=1.2.3".
package version

// Version is "dev" for local builds, which never auto-update.
var Version = "dev"

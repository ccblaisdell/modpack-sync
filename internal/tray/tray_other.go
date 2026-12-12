//go:build !windows

package tray

import "context"

// Run does nothing outside Windows: the macOS menu bar and Linux tray need CGO
// or desktop-specific services, and the build stays CGO-free.
func Run(ctx context.Context, m Menu) error { return nil }

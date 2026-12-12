// Package tray puts a Pack Share icon in the Windows notification area.
package tray

// Menu holds what the tray icon's clicks do. Each func runs on its own goroutine.
type Menu struct {
	Open    func() // left click, or "Open Pack Share"
	SyncNow func() // "Sync now"
	Quit    func() // "Quit Pack Share"
}

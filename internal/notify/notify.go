// Package notify shows desktop notifications on macOS, Linux and Windows.
// Callers depend on the Notifier interface so tests can substitute a fake.
package notify

import (
	"os"
	"os/exec"
	"runtime"
)

// Notifier shows one notification with a title and a body.
type Notifier interface {
	Notify(title, body string) error
}

// Func adapts a plain function to Notifier.
type Func func(title, body string) error

// Notify calls f.
func (f Func) Notify(title, body string) error { return f(title, body) }

// System returns the notifier for the OS this binary runs on.
func System() Notifier { return systemNotifier{} }

type systemNotifier struct{}

// Notify runs the OS's notification command. The title and body are passed as
// arguments or environment variables, never spliced into a script.
func (systemNotifier) Notify(title, body string) error {
	cmd := commandFor(runtime.GOOS, title, body)
	hideWindow(cmd)
	return cmd.Run()
}

// commandFor returns the command that shows a notification on goos.
func commandFor(goos, title, body string) *exec.Cmd {
	switch goos {
	case "darwin":
		// The script reads its arguments from argv, so quotes in the text are safe.
		return exec.Command("osascript",
			"-e", "on run argv",
			"-e", "display notification (item 1 of argv) with title (item 2 of argv)",
			"-e", "end run",
			body, title)
	case "windows":
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", windowsToastScript)
		cmd.Env = append(os.Environ(), "PACKSHARE_TITLE="+title, "PACKSHARE_BODY="+body)
		return cmd
	default:
		return exec.Command("notify-send", title, body)
	}
}

// windowsToastScript shows a text toast. It reads its text from environment
// variables. The AppId is the Run dialog's, which Windows always accepts.
const windowsToastScript = `$ErrorActionPreference = 'Stop'
[void][Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime]
$xml = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
$texts = $xml.GetElementsByTagName('text')
[void]$texts.Item(0).AppendChild($xml.CreateTextNode($env:PACKSHARE_TITLE))
[void]$texts.Item(1).AppendChild($xml.CreateTextNode($env:PACKSHARE_BODY))
$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('Microsoft.Windows.Shell.RunDialog').Show($toast)
`

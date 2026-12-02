// Package notify shows a desktop notification: over D-Bus
// (org.freedesktop.Notifications) on Linux, as a toast on Windows, and not at
// all elsewhere or when the desktop has no notification service.
package notify

// AppName is the name notifications are sent under.
const AppName = "Guildion Sync"

// Send shows a notification. Errors only matter for logs: a missing
// notification must never hold up an upload.
func Send(title, body string) error { return send(title, body) }

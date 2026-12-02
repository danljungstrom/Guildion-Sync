package notify

import (
	"github.com/godbus/dbus/v5"
)

func send(title, body string) error {
	conn, err := dbus.SessionBus() // shared connection; do not close
	if err != nil {
		return err
	}
	obj := conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")
	call := obj.Call("org.freedesktop.Notifications.Notify", 0,
		AppName,       // app_name
		uint32(0),     // replaces_id
		"folder-sync", // app_icon: a theme icon name
		title,         // summary
		body,          // body
		[]string{},    // actions
		map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant("guildion-sync")},
		int32(-1), // expire_timeout: the server's default
	)
	return call.Err
}

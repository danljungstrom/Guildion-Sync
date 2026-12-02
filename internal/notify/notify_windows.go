package notify

import (
	"git.sr.ht/~jackmordaunt/go-toast"
)

func send(title, body string) error {
	n := toast.Notification{AppID: AppName, Title: title, Body: body}
	return n.Push()
}

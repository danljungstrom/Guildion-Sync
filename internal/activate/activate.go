// Package activate lets a second start of the app bring up the running one's
// window instead of failing on the instance lock: the running app listens on
// a socket in its settings folder, and a second start asks it to show a
// section and exits.
//
// The socket is a Unix-domain socket on Linux and on Windows (10 1803 and
// later). It sits in the user's own settings folder and can do one thing,
// show the window, so it carries no secrets and needs no authentication.
package activate

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Sections are the parts of the window a request may name ("" = the start).
var Sections = []string{"", "guilds", "link", "game", "folder", "settings"}

func socketPath(dir string) string { return filepath.Join(dir, "app.sock") }

// Listen serves show requests until the returned Closer is closed. The
// caller must hold the instance lock: a socket file left by a crashed run is
// removed.
func Listen(dir string, show func(section string)) (io.Closer, error) {
	path := socketPath(dir)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				line, err := bufio.NewReader(io.LimitReader(c, 256)).ReadString('\n')
				if err != nil {
					return
				}
				section, ok := strings.CutPrefix(strings.TrimSpace(line), "show")
				section = strings.TrimSpace(section)
				if !ok || !valid(section) {
					return
				}
				show(section)
				_, _ = io.WriteString(c, "ok\n")
			}(c)
		}
	}()
	return closer{ln, path}, nil
}

type closer struct {
	ln   net.Listener
	path string
}

func (c closer) Close() error {
	err := c.ln.Close()
	_ = os.Remove(c.path)
	return err
}

// Ask asks the instance running for dir to show section.
func Ask(dir, section string) error {
	if !valid(section) {
		return errors.New("unknown section " + section)
	}
	c, err := net.DialTimeout("unix", socketPath(dir), 2*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(c, "show "+section+"\n"); err != nil {
		return err
	}
	answer, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimSpace(answer) != "ok" {
		return errors.New("the running app did not answer")
	}
	return nil
}

func valid(section string) bool {
	for _, s := range Sections {
		if s == section {
			return true
		}
	}
	return false
}

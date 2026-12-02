package docs

import (
	"os/exec"
	"syscall"
)

// startXdgOpen opens url in the desktop's default browser by starting
// xdg-open in its own session, without waiting for it. It fails when
// xdg-open is missing or cannot be started. xdg-open is the launcher
// desktops provide.
func startXdgOpen(url string) error {
	cmd := exec.Command("xdg-open", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

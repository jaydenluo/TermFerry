//go:build !windows

package inspectionhost

import (
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func (h Host) path() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		return filepath.Join(home, "Library", "LaunchAgents", h.name+".plist"), err
	}
	config, err := os.UserConfigDir()
	return filepath.Join(config, "autostart", h.name+".desktop"), err
}

func (h Host) loginItem(platform string) string {
	if platform == "darwin" {
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>%s</string><string>%s</string></array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, h.name, html.EscapeString(h.executable), Flag, html.EscapeString(h.dir))
	}
	// Desktop Entry unescapes backslashes before parsing Exec arguments.
	quote := func(value string) string {
		escaped := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "\x60", "\\\x60", "%", "%%").Replace(value)
		return "\"" + strings.ReplaceAll(escaped, "\\", "\\\\") + "\""
	}
	return fmt.Sprintf("[Desktop Entry]\nType=Application\nName=TermFerry Inspection\nExec=%s %s %s\nTerminal=false\n", quote(h.executable), Flag, quote(h.dir))
}

func (h Host) Register() error {
	if strings.ContainsAny(h.executable+h.dir, "\r\n") {
		return errors.New("后台巡检路径不能包含换行")
	}
	path, err := h.path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".inspection-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(h.loginItem(runtime.GOOS))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (h Host) Remove() error {
	path, err := h.path()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

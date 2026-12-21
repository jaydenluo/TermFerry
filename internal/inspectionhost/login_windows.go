package inspectionhost

import (
	"errors"
	"os/exec"
	"syscall"
	"unicode/utf16"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const loginKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

func (h Host) Register() error {
	command := windows.ComposeCommandLine([]string{h.executable, Flag, h.dir})
	if len(utf16.Encode([]rune(command))) > 260 {
		return errors.New("后台巡检登录启动命令超出 Windows 长度限制")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, loginKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(h.name, command)
}

func (h Host) Remove() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, loginKey, registry.SET_VALUE)
	if err == nil {
		defer key.Close()
		err = key.DeleteValue(h.name)
	}
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

package paste

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var menuKeys = []string{
	`Software\Classes\Directory\shell\TermFerry.Paste`,
	`Software\Classes\Directory\Background\shell\TermFerry.Paste`,
}

func InstallDefault(string) error { return nil }

func menuInstalled() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	for _, key := range menuKeys {
		k, err := registry.OpenKey(registry.CURRENT_USER, key+`\command`, registry.QUERY_VALUE)
		if err != nil {
			return false
		}
		cmd, _, err := k.GetStringValue("")
		k.Close()
		if err != nil || !strings.HasPrefix(strings.ToLower(cmd), strings.ToLower(`"`+exe+`" --paste `)) {
			return false
		}
	}
	return true
}

func installMenu(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	title := "Paste with TermFerry"
	if id, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage").Call(); id&0x3ff == 4 {
		title = "使用 TermFerry 粘贴"
	}
	defer windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify").Call(0x08000000, 0, 0, 0)
	for i, key := range menuKeys {
		if !enable {
			for _, k := range []string{key + `\command`, key} {
				if err := registry.DeleteKey(registry.CURRENT_USER, k); err != nil && !errors.Is(err, registry.ErrNotExist) {
					return err
				}
			}
			continue
		}
		k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
		if err != nil {
			return err
		}
		err = k.SetStringValue("", title)
		if err == nil {
			err = k.SetStringValue("Icon", `"`+exe+`",0`)
		}
		k.Close()
		if err != nil {
			return err
		}
		k, _, err = registry.CreateKey(registry.CURRENT_USER, key+`\command`, registry.SET_VALUE)
		if err != nil {
			return err
		}
		arg := []string{"%1", "%V"}[i]
		err = k.SetStringValue("", fmt.Sprintf(`"%s" --paste "%s\."`, exe, arg))
		k.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// CF_HDROP contains filesystem paths. Do not treat copied text as a filename.
func clipboardPaths() ([]string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	user := windows.NewLazySystemDLL("user32.dll")
	open := user.NewProc("OpenClipboard")
	get := user.NewProc("GetClipboardData")
	for attempt := 0; ; attempt++ {
		if ok, _, _ := open.Call(0); ok != 0 {
			break
		}
		if attempt >= 9 {
			return nil, errors.New("剪贴板正忙，请重试")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer user.NewProc("CloseClipboard").Call()
	format, _ := windows.UTF16PtrFromString("Preferred DropEffect")
	id, _, _ := user.NewProc("RegisterClipboardFormatW").Call(uintptr(unsafe.Pointer(format)))
	if id != 0 {
		if mem, _, _ := get.Call(id); mem != 0 {
			kernel := windows.NewLazySystemDLL("kernel32.dll")
			if size, _, _ := kernel.NewProc("GlobalSize").Call(mem); size >= 4 {
				if ptr, _, _ := kernel.NewProc("GlobalLock").Call(mem); ptr != 0 {
					effect := *(*uint32)(unsafe.Pointer(ptr))
					kernel.NewProc("GlobalUnlock").Call(mem)
					if effect&2 != 0 {
						return nil, errors.New("剪切请使用系统粘贴，TermFerry 仅支持复制")
					}
				}
			}
		}
	}
	handle, _, _ := get.Call(15)
	if handle == 0 {
		return nil, errors.New("请先在资源管理器中复制文件或文件夹")
	}
	query := windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
	n, _, _ := query.Call(handle, 0xffffffff, 0, 0)
	var names []string
	for i := uintptr(0); i < n; i++ {
		size, _, _ := query.Call(handle, i, 0, 0)
		if size == 0 || size > 32767 {
			return nil, errors.New("剪贴板文件路径无效")
		}
		buf := make([]uint16, size+1)
		got, _, _ := query.Call(handle, i, uintptr(unsafe.Pointer(&buf[0])), size+1)
		if got != size {
			return nil, errors.New("无法读取剪贴板文件路径")
		}
		names = append(names, windows.UTF16ToString(buf))
	}
	return names, nil
}

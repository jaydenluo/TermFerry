//go:build windows

package inspectionnotify

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var queryNotificationState = windows.NewLazySystemDLL("shell32.dll").NewProc("SHQueryUserNotificationState")

type windowsDriver struct {
	center  *Center
	window  win.HWND
	done    chan struct{}
	mu      sync.Mutex
	next    uint32
	pending map[uint32]string
}

func newPlatform(c *Center) driver {
	d := &windowsDriver{center: c, done: make(chan struct{}), pending: make(map[uint32]string)}
	ready := make(chan struct{})
	go d.listen(ready)
	<-ready
	return d
}

func (d *windowsDriver) permission() string {
	if d.window == 0 {
		return unavailable
	}
	// Read only. Windows also applies quiet time and presentation mode.
	for _, setting := range []struct {
		key, name string
		disabled  uint64
	}{
		{`Software\Microsoft\Windows\CurrentVersion\PushNotifications`, "ToastEnabled", 0},
		{`Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`, "EnableBalloonTips", 0},
		{`Software\Policies\Microsoft\Windows\CurrentVersion\PushNotifications`, "NoToastApplicationNotification", 1},
		{`Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`, "TaskbarNoNotification", 1},
	} {
		k, err := registry.OpenKey(registry.CURRENT_USER, setting.key, registry.QUERY_VALUE)
		if err == nil {
			value, _, err := k.GetIntegerValue(setting.name)
			k.Close()
			if err == nil && value == setting.disabled {
				return denied
			}
		}
	}
	var state uint32
	hr, _, _ := queryNotificationState.Call(uintptr(unsafe.Pointer(&state)))
	if hr != 0 {
		return unavailable
	}
	if state != 5 { // QUNS_ACCEPTS_NOTIFICATIONS
		return limited
	}
	return allowed
}

func (*windowsDriver) request() {}

const balloonMessage = win.WM_APP + 1

// Shell_NotifyIcon posts callbacks to a message-only window. A separate
// icon ID per live balloon keeps late clicks from targeting a newer alarm.
func (d *windowsDriver) listen(ready chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(d.done)
	name, _ := windows.UTF16PtrFromString("TermFerryInspectionNotifications")
	class := win.WNDCLASSEX{LpszClassName: name, HInstance: win.GetModuleHandle(nil)}
	class.CbSize = uint32(unsafe.Sizeof(class))
	class.LpfnWndProc = windows.NewCallback(func(hwnd win.HWND, msg uint32, w, l uintptr) uintptr {
		switch msg {
		case balloonMessage:
			switch l {
			case win.NIN_BALLOONUSERCLICK:
				if id := d.remove(uint32(w)); id != "" {
					go d.center.activate(id)
				}
			case win.NIN_BALLOONHIDE, win.NIN_BALLOONTIMEOUT:
				d.remove(uint32(w))
			}
			return 0
		case win.WM_CLOSE:
			win.PostQuitMessage(0)
			return 0
		}
		return win.DefWindowProc(hwnd, msg, w, l)
	})
	if win.RegisterClassEx(&class) != 0 {
		d.window = win.CreateWindowEx(0, name, nil, 0, 0, 0, 0, 0, win.HWND_MESSAGE, 0, class.HInstance, nil)
	}
	close(ready)
	if d.window == 0 {
		return
	}
	var msg win.MSG
	for win.GetMessage(&msg, 0, 0, 0) > 0 {
		win.DispatchMessage(&msg)
	}
	win.DestroyWindow(d.window)
}

func (d *windowsDriver) send(m message) bool {
	d.mu.Lock()
	d.next++
	uid := d.next
	d.pending[uid] = m.id
	d.mu.Unlock()
	icon := win.NOTIFYICONDATA{HWnd: d.window, UID: uid, UCallbackMessage: balloonMessage,
		UFlags:      win.NIF_MESSAGE | win.NIF_ICON | win.NIF_INFO | win.NIF_TIP,
		HIcon:       win.LoadIcon(0, win.MAKEINTRESOURCE(win.IDI_INFORMATION)),
		DwInfoFlags: win.NIIF_INFO | win.NIIF_RESPECT_QUIET_TIME}
	icon.CbSize = uint32(unsafe.Sizeof(icon))
	tip, _ := windows.UTF16FromString("TermFerry")
	title, _ := windows.UTF16FromString(m.title)
	body, _ := windows.UTF16FromString(m.body)
	copy(icon.SzTip[:], tip)
	copy(icon.SzInfoTitle[:], title)
	copy(icon.SzInfo[:], body)
	if !win.Shell_NotifyIcon(win.NIM_ADD, &icon) {
		d.remove(uid)
		return false
	}
	// Explorer may restart or silently suppress a balloon without callbacks.
	time.AfterFunc(5*time.Minute, func() { d.remove(uid) })
	return true
}

func (d *windowsDriver) remove(uid uint32) string {
	d.mu.Lock()
	id := d.pending[uid]
	delete(d.pending, uid)
	d.mu.Unlock()
	if id != "" {
		icon := win.NOTIFYICONDATA{HWnd: d.window, UID: uid}
		icon.CbSize = uint32(unsafe.Sizeof(icon))
		win.Shell_NotifyIcon(win.NIM_DELETE, &icon)
	}
	return id
}

func (d *windowsDriver) close() {
	if d.window != 0 {
		d.mu.Lock()
		var ids []uint32
		for id := range d.pending {
			ids = append(ids, id)
		}
		d.mu.Unlock()
		for _, id := range ids {
			d.remove(id)
		}
		win.PostMessage(d.window, win.WM_CLOSE, 0, 0)
	}
	<-d.done
}

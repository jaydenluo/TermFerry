//go:build darwin && cgo

package inspectionnotify

/*
#cgo CFLAGS: -fblocks
#cgo LDFLAGS: -framework Foundation -framework UserNotifications
#include <stdlib.h>
int tfInstallDelegate(void);
int tfPermission(void);
void tfRequestPermission(void);
int tfSend(const char *, const char *, const char *);
void tfRemoveDelegate(void);
*/
import "C"

import (
	"sync/atomic"
	"unsafe"
)

type macDriver struct{ installed bool }

// UNUserNotificationCenter is process-wide. Never pass Go pointers to Cocoa.
var active atomic.Pointer[Center]

func newPlatform(c *Center) driver {
	active.Store(c)
	return macDriver{C.tfInstallDelegate() != 0}
}

//export tfInspectionClicked
func tfInspectionClicked(id *C.char) {
	if c := active.Load(); c != nil {
		go c.activate(C.GoString(id))
	}
}

//export tfPermissionChanged
func tfPermissionChanged() {
	if c := active.Load(); c != nil {
		go c.notifyChange()
	}
}

func (d macDriver) permission() string {
	if d.installed {
		switch C.tfPermission() {
		case 1:
			return prompt
		case 2:
			return denied
		case 3:
			return allowed
		case 4:
			return limited
		}
	}
	return unavailable
}

func (macDriver) request() { C.tfRequestPermission() }

func (macDriver) send(m message) bool {
	id, title, body := C.CString(m.id), C.CString(m.title), C.CString(m.body)
	defer C.free(unsafe.Pointer(id))
	defer C.free(unsafe.Pointer(title))
	defer C.free(unsafe.Pointer(body))
	return C.tfSend(id, title, body) != 0
}

func (d macDriver) close() {
	active.Store(nil)
	if d.installed {
		C.tfRemoveDelegate()
	}
}

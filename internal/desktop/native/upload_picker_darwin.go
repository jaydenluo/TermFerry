package native

/*
#cgo LDFLAGS: -framework AppKit
#include <stdlib.h>
char *pickMacUploadPaths(const char *title);
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"unsafe"
)

// PickLocalUploadItems returns an empty selection on cancellation.
func (a *Native) PickLocalUploadItems(title string) ([]LocalUploadItem, error) {
	label := C.CString(title)
	defer C.free(unsafe.Pointer(label))
	result := C.pickMacUploadPaths(label)
	if result == nil {
		return nil, fmt.Errorf("无法读取所选文件和文件夹")
	}
	defer C.free(unsafe.Pointer(result))

	var paths []string
	if err := json.Unmarshal([]byte(C.GoString(result)), &paths); err != nil {
		return nil, err
	}
	return a.InspectLocalUploadItems(paths)
}

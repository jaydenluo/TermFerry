package paste

/*
#cgo LDFLAGS: -framework AppKit
#include <stdlib.h>
char *tfPasteFiles(void);
*/
import "C"
import (
	"encoding/json"
	"errors"
	"unsafe"
)

func clipboardPaths() ([]string, error) {
	data := C.tfPasteFiles()
	if data == nil {
		return nil, errors.New("请先在 Finder 中复制文件或文件夹")
	}
	defer C.free(unsafe.Pointer(data))
	var paths []string
	if err := json.Unmarshal([]byte(C.GoString(data)), &paths); err != nil {
		return nil, err
	}
	return paths, nil
}

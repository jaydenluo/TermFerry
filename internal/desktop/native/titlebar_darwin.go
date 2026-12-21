package native

/*
#cgo LDFLAGS: -framework AppKit
void setMacWindowAppearance(int dark);
void getMacWindowGeometry(int *width, int *height, int *maximised);
*/
import "C"

import "context"

func setWindowAppearance(_ context.Context, dark bool) {
	if dark {
		C.setMacWindowAppearance(1)
		return
	}
	C.setMacWindowAppearance(0)
}

func currentWindowGeometry(_ context.Context) (int, int, bool) {
	var width, height, maximised C.int
	C.getMacWindowGeometry(&width, &height, &maximised)
	return int(width), int(height), maximised != 0
}

package main

/*
#cgo LDFLAGS: -framework AppKit
void setMacWindowAppearance(int dark);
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

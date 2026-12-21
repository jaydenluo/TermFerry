package service

import (
	"os"

	"golang.org/x/sys/windows"
)

func openLocalToolFile(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func singleLinkToolFile(file *os.File, _ os.FileInfo) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info) == nil && info.NumberOfLinks == 1
}

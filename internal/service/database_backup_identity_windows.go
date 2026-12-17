package service

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func backupFileID(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%x:%x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), nil
}

func lockBackupManifest(file *os.File) error {
	// Lock a byte beyond the manifest limit so normal reads still work.
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY|windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{Offset: databaseBackupManifestMax + 1})
}

func backupChangeTime(file *os.File) (int64, error) {
	// FILE_BASIC_INFO includes ChangeTime separately from LastWriteTime.
	var info struct {
		Creation, Access, Write, Change int64
		Attributes, Padding             uint32
	}
	err := windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return info.Change, err
}

func checkBackupPayloadLock(file *os.File) error {
	// Include SQLite's shared lock range beyond EOF, even for tiny databases.
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY|windows.LOCKFILE_EXCLUSIVE_LOCK,
		0, ^uint32(0), ^uint32(0), &windows.Overlapped{})
}

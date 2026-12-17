//go:build !windows

package service

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func backupFileID(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}

func lockBackupManifest(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func backupChangeTime(file *os.File) (int64, error) {
	var stat unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &stat)
	return stat.Ctim.Nano(), err
}

func checkBackupPayloadLock(file *os.File) error {
	// SQLite readers hold POSIX byte-range locks. On Linux these are
	// independent of flock, so probe both without waiting on a reader.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: unix.SEEK_SET}
	if err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock); err != nil {
		return err
	}
	if lock.Type != unix.F_UNLCK {
		return unix.EBUSY
	}
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

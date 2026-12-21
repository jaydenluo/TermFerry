package service

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// Keep lock files in place. Closing the handle (including process death)
// releases ownership without stale PID checks or unlink/recreate races.
func inspectionLock(dir, name string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, ".inspection-"+name+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if ok, err := tryInspectionLock(file); !ok {
		file.Close()
		return nil, err
	}
	return file, nil
}

func waitInspectionLock(ctx context.Context, dir, name string) (*os.File, error) {
	for {
		file, err := inspectionLock(dir, name)
		if file != nil || err != nil {
			return file, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Cross-process read/modify/write guard, also held through desktop dispatch
// so a concurrent revocation cannot return before an accepted command starts.
func (s *Service) lockInspectionState() (*os.File, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	return waitInspectionLock(ctx, s.dataDir, "state")
}

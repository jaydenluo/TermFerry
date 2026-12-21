// Package inspectionhost manages only this profile's per-user login item.
// It never invokes a shell, requests elevation or copies credentials.
package inspectionhost

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const Flag = "--inspection-worker"

type Host struct {
	dir, executable, name string
}

func New(dir string) (Host, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Host{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return Host{}, err
	}
	hash := sha256.Sum256([]byte(dir))
	return Host{dir, executable, fmt.Sprintf("com.termferry.inspection.%x", hash[:8])}, nil
}

func (h Host) Launch() error {
	cmd := exec.Command(h.executable, Flag, h.dir)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

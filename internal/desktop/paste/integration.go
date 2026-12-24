package paste

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type Preferences struct {
	Enabled   bool `json:"enabled"`
	AutoClose bool `json:"autoClose"`
	Verify    bool `json:"verify"`
}

// InstallerMenu runs only for the Windows installer. An explicit opt-out
// survives upgrades, and uninstall must not remove a portable copy's menu.
func InstallerMenu(dir string, install bool) error {
	if !install {
		if !menuInstalled() {
			return nil
		}
		return installMenu(false)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "paste.json")); err == nil {
		var saved Preferences
		if err := json.Unmarshal(raw, &saved); err != nil {
			return err
		}
		if !saved.Enabled {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return installMenu(true)
}

func ReadPreferences(dir string) Preferences {
	p := Preferences{AutoClose: true}
	if raw, err := os.ReadFile(filepath.Join(dir, "paste.json")); err == nil {
		_ = json.Unmarshal(raw, &p)
	}
	p.Enabled = menuInstalled()
	return p
}

func SavePreferences(dir string, p Preferences) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := installMenu(p.Enabled); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "paste.json"), data, 0600)
}

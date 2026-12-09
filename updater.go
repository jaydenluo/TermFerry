package main

import (
	"errors"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/update"
)

// CheckForUpdate returns a newer stable version, or an empty version if up to date.
func (a *App) CheckForUpdate() (update.Release, error) {
	return update.Check(a.ctx, appVersion(), update.AssetSuffix())
}

// InstallUpdate only installs the verified GitHub release the user selected.
func (a *App) InstallUpdate(version string) error {
	if !a.updateMu.TryLock() {
		return errors.New("another update is in progress")
	}
	started := false
	defer func() {
		if !started {
			a.updateMu.Unlock()
		}
	}()
	ready := func() error {
		if a.svc.FileSyncProgress().State == "running" {
			return errors.New("wait for the current file sync to finish before installing the update")
		}
		return nil
	}
	if err := ready(); err != nil {
		return err
	}
	release, err := a.CheckForUpdate()
	if err != nil {
		return err
	}
	if release.Version == "" || release.Version != version {
		return errors.New("the available update changed, please check again")
	}
	if err := release.Install(a.ctx, ready); err != nil {
		return err
	}
	started = true
	wailsruntime.Quit(a.ctx)
	return nil
}

// OpenUpdateDownloads opens TermFerry's release page for manual installation.
func (a *App) OpenUpdateDownloads() {
	wailsruntime.BrowserOpenURL(a.ctx, update.ReleasesURL)
}

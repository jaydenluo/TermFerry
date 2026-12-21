package settings

import (
	"errors"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/update"
)

// CheckForUpdate returns a newer stable version, or an empty version if up to date.
func (a *Settings) CheckForUpdate() (update.Release, error) {
	if !a.updateMu.TryLock() {
		return update.Release{}, errors.New("another update is in progress")
	}
	defer a.updateMu.Unlock()
	if a.updateRestarting {
		return update.Release{}, errors.New("another update is in progress")
	}
	release, err := update.Check(a.updateCtx, a.version, update.AssetSuffix())
	a.checkedUpdate = release
	return release, err
}

// PrepareUpdate stages the verified release while the app stays open.
func (a *Settings) PrepareUpdate(version string) error {
	if !a.updateMu.TryLock() {
		return errors.New("another update is in progress")
	}
	defer a.updateMu.Unlock()
	if a.updateRestarting {
		return errors.New("another update is in progress")
	}
	if err := a.updateCtx.Err(); err != nil {
		return err
	}
	if a.preparedUpdate != nil && a.preparedUpdate.Version == version {
		return nil
	}
	release := a.checkedUpdate
	if release.Version == "" || release.Version != version {
		return errors.New("the available update changed, please check again")
	}
	report := func(progress update.InstallProgress) {
		wailsruntime.EventsEmit(a.ctx(), "update:progress", progress)
	}
	prepared, err := release.Prepare(a.updateCtx, report)
	if err != nil {
		return err
	}
	if a.preparedUpdate != nil {
		a.preparedUpdate.Discard()
	}
	a.preparedUpdate = prepared
	return nil
}

// RestartForUpdate applies a prepared update and closes the current process.
func (a *Settings) RestartForUpdate(version string) error {
	if err := a.startUpdateRestart(version); err != nil {
		return err
	}
	wailsruntime.Quit(a.ctx())
	return nil
}

func (a *Settings) startUpdateRestart(version string) error {
	if !a.updateMu.TryLock() {
		return errors.New("another update is in progress")
	}
	defer a.updateMu.Unlock()
	if err := a.updateCtx.Err(); err != nil {
		return err
	}
	if a.preparedUpdate == nil || a.preparedUpdate.Version != version {
		return errors.New("prepare the update before restarting")
	}
	if a.svc.FileSyncProgress().State == "running" {
		return errors.New("wait for the current file sync to finish before installing the update")
	}
	if err := a.preparedUpdate.Restart(); err != nil {
		return err
	}
	a.preparedUpdate = nil
	a.updateRestarting = true
	return nil
}

func (a *Settings) closeUpdate() {
	a.cancelUpdate()
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	if a.preparedUpdate != nil {
		a.preparedUpdate.Discard()
		a.preparedUpdate = nil
	}
}

// OpenUpdateDownloads opens TermFerry's release page for manual installation.
func (a *Settings) OpenUpdateDownloads() {
	wailsruntime.BrowserOpenURL(a.ctx(), update.ReleasesURL)
}

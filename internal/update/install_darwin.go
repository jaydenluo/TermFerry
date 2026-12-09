package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func AssetSuffix() string { return "macOS-universal.dmg" }

func installPackage(ctx context.Context, pkg string, beforeRestart func() error) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	tail := "/Contents/MacOS/TermFerry"
	bundle, ok := strings.CutSuffix(executable, tail)
	if !ok || !strings.HasSuffix(bundle, ".app") || strings.HasPrefix(bundle, "/Volumes/") ||
		strings.Contains(bundle, "/AppTranslocation/") {
		return errors.New("install TermFerry in Applications before updating")
	}
	work, err := os.MkdirTemp(filepath.Dir(bundle), ".termferry-update-")
	if err != nil {
		return fmt.Errorf("prepare update next to installed application: %w", err)
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(work)
		}
	}()
	staged := filepath.Join(work, "TermFerry.app")
	if err := stageBundle(ctx, pkg, staged); err != nil {
		return err
	}
	if err := beforeRestart(); err != nil {
		return err
	}
	if err := unix.RenamexNp(bundle, staged, unix.RENAME_SWAP); err != nil {
		return fmt.Errorf("replace application: %w", err)
	}

	restart := exec.Command("/bin/sh", "-c", `
		for i in $(/usr/bin/seq 1 60); do
			if ! kill -0 "$1" 2>/dev/null; then
				/bin/rm -rf "$3"
				if /usr/bin/open -n "$2"; then /bin/rm -rf "$4"; fi
				exit
			fi
			/bin/sleep 1
		done
	`, "termferry-restart", fmt.Sprint(os.Getpid()), bundle, filepath.Dir(pkg), work)
	if err := restart.Start(); err != nil {
		if rollback := unix.RenamexNp(bundle, staged, unix.RENAME_SWAP); rollback != nil {
			started = true
			return errors.Join(err, fmt.Errorf("original application saved in %s: %w", work, rollback))
		}
		return err
	}
	started = true
	_ = restart.Process.Release()
	return nil
}

func stageBundle(ctx context.Context, pkg, staged string) (err error) {
	mount := filepath.Join(filepath.Dir(pkg), "mount")
	if err := os.Mkdir(mount, 0700); err != nil {
		return err
	}
	if err := run(ctx, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, pkg); err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, run(context.Background(), "/usr/bin/hdiutil", "detach", mount))
	}()
	if err := run(ctx, "/usr/bin/ditto", filepath.Join(mount, "TermFerry.app"), staged); err != nil {
		return err
	}
	return run(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", staged)
}

func run(ctx context.Context, bin string, args ...string) error {
	if output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(bin), err, strings.TrimSpace(string(output)))
	}
	return nil
}

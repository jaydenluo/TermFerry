package update

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func installedCopy(executable string) bool {
	info, err := os.Stat(filepath.Join(filepath.Dir(executable), "uninstall.exe"))
	return err == nil && info.Mode().IsRegular()
}

func AssetSuffix() string {
	executable, err := os.Executable()
	if err == nil && strings.EqualFold(filepath.Base(executable), "TermFerry.exe") && installedCopy(executable) {
		return "Windows-x64-setup.exe"
	}
	return "Windows-x64-portable.exe"
}

func (p *Prepared) stage(ctx context.Context, pkg string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.restart = func() error { return restartWithPackage(pkg, executable, dir) }
	return nil
}

func restartWithPackage(pkg, executable, systemDir string) error {
	// PowerShell expects UTF-16LE for EncodedCommand. The program is static and
	// paths are passed separately as environment variables.
	script := make([]byte, 0, 2*len(restartWindows))
	for _, unit := range utf16.Encode([]rune(restartWindows)) {
		script = binary.LittleEndian.AppendUint16(script, unit)
	}
	command := exec.Command(filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(script))
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	command.Env = append(os.Environ(),
		"TERMFERRY_UPDATE_PACKAGE="+pkg,
		"TERMFERRY_UPDATE_TARGET="+executable,
		fmt.Sprintf("TERMFERRY_UPDATE_PID=%d", os.Getpid()),
		fmt.Sprintf("TERMFERRY_UPDATE_SETUP=%t", strings.HasSuffix(pkg, "-setup.exe")),
	)
	if err := command.Start(); err != nil {
		return err
	}
	_ = command.Process.Release()
	return nil
}

const restartWindows = `
$ErrorActionPreference = 'Stop'
$package = $env:TERMFERRY_UPDATE_PACKAGE
$target = $env:TERMFERRY_UPDATE_TARGET
$dir = [IO.Path]::GetDirectoryName($target)
try {
    $parent = Get-Process -Id ([int]$env:TERMFERRY_UPDATE_PID) -ErrorAction SilentlyContinue
    if ($parent -and !$parent.WaitForExit(60000)) { throw 'TermFerry did not exit in time.' }
    if ($env:TERMFERRY_UPDATE_SETUP -eq 'true') {
        $setup = Start-Process -FilePath $package -Verb RunAs -ArgumentList "/S /D=$dir" -Wait -PassThru
        if ($setup.ExitCode -ne 0) { throw "Installer returned exit code $($setup.ExitCode)." }
    } else {
        $staged = [IO.Path]::Combine($dir, '.termferry-update-' + [Guid]::NewGuid().ToString() + '.exe')
        try {
            [IO.File]::Copy($package, $staged, $false)
            [IO.File]::Replace($staged, $target, [NullString]::Value)
        } finally {
            if ([IO.File]::Exists($staged)) { [IO.File]::Delete($staged) }
        }
    }
    Start-Process -FilePath $target -WorkingDirectory $dir
} catch {
    if (!$parent -or $parent.HasExited) {
        if ([IO.File]::Exists($target)) { Start-Process -FilePath $target -WorkingDirectory $dir -ErrorAction SilentlyContinue }
    }
    Add-Type -AssemblyName System.Windows.Forms
    [void][Windows.Forms.MessageBox]::Show($_.Exception.Message, 'TermFerry Update')
} finally {
    Remove-Item -LiteralPath ([IO.Path]::GetDirectoryName($package)) -Recurse -Force -ErrorAction SilentlyContinue
}
`

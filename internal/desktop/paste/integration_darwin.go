package paste

import (
	"bytes"
	"encoding/xml"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const workflowName = "使用 TermFerry 粘贴.workflow"
const serviceID = "com.termferry.finder.paste"

func servicePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Services", workflowName)
}

func menuInstalled() bool {
	dir := servicePath()
	if dir == "" {
		return false
	}
	info, err := os.ReadFile(filepath.Join(dir, "Contents", "Info.plist"))
	return err == nil && bytes.Contains(info, []byte(serviceID))
}

// A DMG has no installer hooks. Register per user only from an installed app,
// never from a mounted image, test executable or development build.
func InstallDefault(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	if !strings.HasSuffix(exe, ".app/Contents/MacOS/TermFerry") || (!strings.HasPrefix(exe, "/Applications/") && !strings.HasPrefix(exe, filepath.Join(home, "Applications")+"/")) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, "paste.json")); os.IsNotExist(err) {
		return SavePreferences(dir, Preferences{Enabled: true, AutoClose: true})
	}
	if menuInstalled() {
		return installMenu(true)
	}
	return nil
}

func installMenu(enabled bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := servicePath()
	if dir == "" {
		return errors.New("无法定位 Finder 快速操作目录")
	}
	if _, err := os.Lstat(dir); err == nil && !menuInstalled() {
		return errors.New("已存在同名快速操作，无法覆盖")
	}
	changed, err := writeWorkflow(dir, exe, enabled)
	if err == nil && changed {
		_ = exec.Command("/System/Library/CoreServices/pbs", "-update").Run()
	}
	return err
}

func writeWorkflow(dir, exe string, enabled bool) (bool, error) {
	contents := filepath.Join(dir, "Contents")
	if !enabled {
		for _, p := range []string{"document.wflow", "Info.plist"} {
			if err := os.Remove(filepath.Join(contents, p)); err != nil && !os.IsNotExist(err) {
				return false, err
			}
		}
		_ = os.Remove(contents)
		_ = os.Remove(dir)
		return true, nil
	}
	if err := os.MkdirAll(contents, 0700); err != nil {
		return false, err
	}
	cmd := "[ \"$#\" -eq 1 ] || exit 1\n'" + strings.ReplaceAll(exe, "'", "'\\''") + "' --paste \"$1\" </dev/null >/dev/null 2>&1 &"
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(cmd)); err != nil {
		return false, err
	}
	changed := false
	for _, part := range []struct{ name, data string }{{"Info.plist", servicePlist}, {"document.wflow", strings.Replace(workflow, "__COMMAND__", escaped.String(), 1)}} {
		file := filepath.Join(contents, part.name)
		if old, err := os.ReadFile(file); err == nil && string(old) == part.data {
			continue
		}
		if err := os.WriteFile(file, []byte(part.data), 0600); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

const servicePlist = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>` + serviceID + `</string>
<key>CFBundleName</key><string>使用 TermFerry 粘贴</string>
<key>CFBundleShortVersionString</key><string>1.0</string>
<key>NSServices</key><array><dict>
<key>NSMenuItem</key><dict><key>default</key><string>使用 TermFerry 粘贴</string></dict>
<key>NSMessage</key><string>runWorkflowAsService</string>
<key>NSSendFileTypes</key><array><string>public.folder</string></array>
<key>NSRequiredContext</key><dict><key>NSApplicationIdentifier</key><string>com.apple.finder</string></dict>
</dict></array></dict></plist>`

const workflow = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>AMApplicationVersion</key><string>2.10</string>
<key>AMDocumentVersion</key><string>2</string>
<key>actions</key><array><dict><key>action</key><dict>
<key>ActionBundlePath</key><string>/System/Library/Automator/Run Shell Script.action</string>
<key>ActionName</key><string>Run Shell Script</string>
<key>AMActionVersion</key><string>2.0.3</string>
<key>AMAccepts</key><dict><key>Container</key><string>List</string><key>Types</key><array><string>com.apple.cocoa.string</string></array></dict>
<key>AMProvides</key><dict><key>Container</key><string>List</string><key>Types</key><array><string>com.apple.cocoa.string</string></array></dict>
<key>ActionParameters</key><dict><key>COMMAND_STRING</key><string>__COMMAND__</string><key>inputMethod</key><integer>1</integer><key>shell</key><string>/bin/sh</string><key>CheckedForUserDefaultShell</key><true/></dict>
<key>BundleIdentifier</key><string>com.apple.RunShellScript</string>
<key>Class Name</key><string>RunShellScriptAction</string>
<key>isViewVisible</key><true/>
<key>UUID</key><string>92817940-1C52-4DAD-AA72-D83017E0FC89</string>
</dict></dict></array>
<key>connectors</key><dict/>
<key>workflowMetaData</key><dict>
<key>serviceApplicationBundleID</key><string>com.apple.finder</string>
<key>serviceApplicationPath</key><string>/System/Library/CoreServices/Finder.app</string>
<key>serviceInputTypeIdentifier</key><string>com.apple.Automator.fileSystemObject.folder</string>
<key>serviceOutputTypeIdentifier</key><string>com.apple.Automator.nothing</string>
<key>serviceProcessesInput</key><integer>0</integer>
<key>workflowTypeIdentifier</key><string>com.apple.Automator.servicesMenu</string>
</dict></dict></plist>`

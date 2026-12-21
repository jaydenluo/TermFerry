//go:build !windows

package inspectionhost

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInspectionLoginItem(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	h, err := New(filepath.Join(home, "data & 50%"))
	if err != nil {
		t.Fatal(err)
	}
	h.executable = filepath.Join(home, "fixture app", "TermFerry")
	path, err := h.path()
	if err != nil || !strings.HasPrefix(path, home+string(os.PathSeparator)) {
		t.Fatal("not an isolated fixture")
	}
	if err := h.Register(); err != nil {
		t.Fatal(err)
	}
	if err := h.Register(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), Flag) {
		t.Fatalf("missing flag: %v", err)
	}
	var item struct {
		Arguments []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(h.loginItem("darwin")), &item); err != nil || !slices.Equal(item.Arguments, []string{h.executable, Flag, h.dir}) {
		t.Fatalf("plist argv: %+v, %v", item, err)
	}
	if !strings.Contains(h.loginItem("linux"), "50%%") {
		t.Fatal("desktop field code not escaped")
	}
	for range 2 {
		if err := h.Remove(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("login item still exists")
	}
}

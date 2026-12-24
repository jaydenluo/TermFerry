package paste

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestQuickAction(t *testing.T) {
	root := t.TempDir()
	bundle := filepath.Join(root, workflowName)
	exe := filepath.Join(root, "Term's & 测试")
	target := filepath.Join(root, "目录 $HOME ' &")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$0.log\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if changed, err := writeWorkflow(bundle, exe, true); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := writeWorkflow(bundle, exe, true); err != nil || changed {
		t.Fatal(changed, err)
	}
	for _, part := range []string{"Info.plist", "document.wflow"} {
		if out, err := exec.Command("/usr/bin/plutil", "-lint", filepath.Join(bundle, "Contents", part)).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	if os.Getenv("TF_TEST_AUTOMATOR") != "" {
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "/usr/bin/automator", "-i", target, bundle).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(exe + ".log"); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if raw, err := os.ReadFile(exe + ".log"); err != nil || string(raw) != "--paste\n"+target+"\n" {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	if _, err := writeWorkflow(bundle, exe, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bundle); !os.IsNotExist(err) {
		t.Fatal("workflow still exists")
	}
}

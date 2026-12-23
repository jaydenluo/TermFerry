package sshx

import (
	"strings"
	"testing"
)

func TestReadEditorText(t *testing.T) {
	for _, content := range []string{"", "#!/bin/sh\necho ok", "KEY=value\r\n", strings.Repeat("a", 32767) + "文本"} {
		data, err := readEditorText(strings.NewReader(content))
		if err != nil || string(data) != content {
			t.Fatalf("text size %d: %v", len(content), err)
		}
	}
	for _, content := range []string{"PK\x03\x04zip", "%PDF-1.7", "\x7fELF\x00", "\xff\xfe", strings.Repeat("a", 32768) + "\x00"} {
		if _, err := readEditorText(strings.NewReader(content)); err == nil {
			t.Error("binary data accepted")
		}
	}
}

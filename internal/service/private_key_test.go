package service

import (
	"os"
	"path/filepath"
	"testing"

	"termferry/internal/model"
)

func TestReadPrivateKey(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	path := filepath.Join(t.TempDir(), "private-key")
	// 测试数据验证首尾标记和换行按原样返回。
	content := "-----BEGIN OPENSSH PRIVATE KEY-----\r\nfixture\r\n-----END OPENSSH PRIVATE KEY-----\r\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := svc.keys.Create(&model.Key{ID: "fixture", Name: "fixture", PrivateKeyPath: path}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.ReadPrivateKey("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got != content {
		t.Fatal("private key contents were changed")
	}
	if _, err := svc.ReadPrivateKey("missing"); err == nil {
		t.Fatal("accepted an unknown key")
	}
	if err := svc.keys.Create(&model.Key{ID: "no-file", Name: "no-file"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadPrivateKey("no-file"); err == nil {
		t.Fatal("accepted a key without a private file")
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadPrivateKey("fixture"); err == nil {
		t.Fatal("accepted an empty private file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadPrivateKey("fixture"); err == nil {
		t.Fatal("accepted a missing private file")
	}
}

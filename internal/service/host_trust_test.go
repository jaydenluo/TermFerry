package service

import (
	"errors"
	"testing"

	"termferry/internal/sshx"
)

func TestVerifyHostKeyRecordsOnlyApprovedFingerprints(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	const address = "example.com:22"
	const approved = "SHA256:approved"
	if err := svc.VerifyHostKey(address, approved, func() (bool, error) { return false, nil }); err == nil {
		t.Fatal("rejected key was accepted")
	}
	if err := svc.VerifyHostKey(address, approved, func() (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	unexpected := func() (bool, error) {
		t.Fatal("prompted for an address with a saved key")
		return false, nil
	}
	if err := svc.VerifyHostKey(address, approved, unexpected); err != nil {
		t.Fatal(err)
	}
	if err := svc.VerifyHostKey(address, "SHA256:changed", unexpected); !errors.Is(err, sshx.ErrHostKeyMismatch) {
		t.Fatalf("changed key: %v", err)
	}
}

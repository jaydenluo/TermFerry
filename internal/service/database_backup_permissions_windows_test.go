package service

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestDatabaseBackupKeepsPrivateWindowsACLAfterPublish(t *testing.T) {
	parent := t.TempDir()
	draft, err := makeDatabaseBackupDirectory(parent, ".draft-")
	if err != nil {
		t.Fatal(err)
	}
	const payload = "database.dump"
	if err := os.WriteFile(filepath.Join(draft, payload), []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(parent, "database.tfbackup")
	if _, err := publishDatabaseBackup(destination, draft, nil); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{destination, filepath.Join(destination, payload)} {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if path == destination {
			control, _, err := sd.Control()
			if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
				t.Fatalf("backup directory ACL is not protected: %v", err)
			}
		}
		acl, _, err := sd.DACL()
		if err != nil || acl == nil || acl.AceCount != 2 {
			t.Fatalf("expected two access entries on %s, got %v, %v", path, acl, err)
		}
		var hasUser, hasSystem bool
		for i := uint32(0); i < uint32(acl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(acl, i, &ace); err != nil {
				t.Fatal(err)
			}
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
				t.Fatalf("unexpected access entry type on %s: %d", path, ace.Header.AceType)
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			hasUser = hasUser || sid.Equals(user.User.Sid)
			hasSystem = hasSystem || sid.Equals(system)
		}
		if !hasUser || !hasSystem {
			t.Fatalf("expected the current user and Local System on %s", path)
		}
	}
}

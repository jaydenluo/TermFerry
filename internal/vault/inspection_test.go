package vault

import "testing"

func TestInspectionVaultReadOnly(t *testing.T) {
	dir := t.TempDir()
	if _, err := OpenForInspection(dir); err == nil {
		t.Fatal("worker created missing credentials")
	}
	desktop, err := OpenLocal(dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer desktop.Close()
	saved := desktop.Namespace(Server)
	if err := saved.Store("fixture", "isolated"); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenForInspection(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	reader := worker.Namespace(Server)
	if got, err := reader.Retrieve("fixture"); err != nil || got != "isolated" {
		t.Fatalf("worker read failed: %v", err)
	}
	if reader.Store("fixture", "changed") == nil || reader.Delete("fixture") == nil {
		t.Fatal("worker modified credentials")
	}
	if err := saved.Delete("fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Retrieve("fixture"); err == nil {
		t.Fatal("worker retained revoked credentials")
	}
}

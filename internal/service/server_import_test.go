package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestServerTextImport(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	existing, err := svc.AddServer(ServerInput{
		Alias: "old", Host: "192.0.2.1", Port: 22, User: "operator",
		Group: "production", Note: "preserve", Password: "old-secret", RememberPassword: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	text := `host=192.0.2.1 port=22 user=root password="fixture = secret" title="元数阿里云 244"
host=192.0.2.1 port=2222 user=deploy password=fixture-other title=装裱易云主机
ip=192.0.2.1 port=2222 username=admin password= title=后续 名称
192.0.2.2,22,root,"comma,password","CSV alias",db
host=192.0.2.3 port=99999 user=root
host=192.0.2.1 port=22 user=ignored title=ignore`
	rows, err := svc.PreviewServerImport(text, "")
	if err != nil || len(rows) != 6 {
		t.Fatalf("preview rows=%d, error=%v", len(rows), err)
	}
	if len(rows[0].Matches) != 1 || rows[0].Matches[0].ID != existing.ID ||
		rows[0].Matches[0].Group != "production" || !rows[0].Matches[0].HasPassword ||
		!rows[0].AliasProvided || rows[0].GroupProvided ||
		rows[1].PreviousLine != 0 || rows[2].PreviousLine != 2 ||
		rows[3].Alias != "CSV alias" || rows[3].Group != "db" ||
		rows[4].Error == "" || rows[5].PreviousLine != 1 || rows[2].HasPassword {
		t.Fatalf("unexpected preview: %+v", rows)
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"fixture = secret", "fixture-other", "comma,password", "old-secret"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("preview contained plaintext password")
		}
	}
	result, err := svc.ImportServerText(ServerTextImportInput{
		Text: text, RememberPassword: false,
		Decisions: []ServerImportDecision{
			{Line: 1, Action: "overwrite", TargetID: existing.ID},
			{Line: 2, Action: "add"},
			{Line: 3, Action: "overwrite"},
			{Line: 4, Action: "add"},
			{Line: 6, Action: "skip"},
		},
	})
	if err != nil || result.Added != 2 || result.Overwritten != 2 || result.Skipped != 1 || result.Failed != 1 {
		t.Fatalf("import result=%+v, error=%v", result, err)
	}
	server, err := svc.servers.Get(existing.ID)
	if err != nil || server.Alias != "元数阿里云 244" || server.User != "root" ||
		server.Group != "production" || server.Note != "preserve" || server.Connection.AuthMode != "password" {
		t.Fatalf("overwrite did not preserve the server ID and metadata: %+v, error=%v", server, err)
	}
	if password, err := svc.RevealPassword(existing.ID); err != nil || password != "fixture = secret" {
		t.Fatal("overwritten password was not saved", err)
	}
	newServer, err := svc.servers.GetByAlias("后续 名称")
	if err != nil || newServer.User != "admin" || newServer.Port != 2222 {
		t.Fatal("duplicate pasted row did not update newly created server", err)
	}
	if password, err := svc.RevealPassword(newServer.ID); err != nil || password != "fixture-other" {
		t.Fatal("omitted password did not preserve stored password", err)
	}
	csvServer, err := svc.servers.GetByAlias("CSV alias")
	if err != nil {
		t.Fatal(err)
	}
	if password, err := svc.RevealPassword(csvServer.ID); err != nil || password != "comma,password" {
		t.Fatal("quoted CSV password was not saved", err)
	}
	servers, err := svc.servers.List()
	if err != nil || len(servers) != 3 {
		t.Fatalf("expected three servers, got %d, error=%v", len(servers), err)
	}
}

func TestServerTextImportStalePreview(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	text := "host=Example.test user=root title=new"
	rows, err := svc.PreviewServerImport(text, "")
	if err != nil || len(rows) != 1 || len(rows[0].Matches) != 0 {
		t.Fatalf("unexpected preview: %+v, %v", rows, err)
	}
	server, err := svc.AddServer(ServerInput{Alias: "other", Host: "example.test.", User: "root", Port: 22})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.ImportServerText(ServerTextImportInput{Text: text, Decisions: []ServerImportDecision{{Line: 1, Action: "add"}}})
	if err != nil || result.Failed != 1 || result.Added != 0 {
		t.Fatalf("stale preview created duplicate: %+v, %v", result, err)
	}
	rows, err = svc.PreviewServerImport(text, "")
	if err != nil || len(rows[0].Matches) != 1 || rows[0].Matches[0].ID != server.ID {
		t.Fatalf("case-insensitive host matching failed: %+v, %v", rows, err)
	}
}

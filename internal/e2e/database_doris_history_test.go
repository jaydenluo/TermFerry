package e2e

import (
	"context"
	"os"
	"termferry/internal/service"
	"testing"
)

func TestDatabaseDorisHistory(t *testing.T) {
	if os.Getenv("TERMFERRY_DATABASE_E2E_DORIS_HOST") == "" {
		t.Skip("requires Doris fixture")
	}
	ctx := context.Background()
	dir := t.TempDir()
	s, err := service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			_ = s.Close()
		}
	}()
	ws := openDatabaseFixture(t, s, os.Getenv("TERMFERRY_DATABASE_E2E_SSH_KEY"))
	p := externalDorisProfile(t, s, ws)
	db, _, _, err := s.DatabaseSession(ws.WorkspaceID, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	const database = "tf_history"
	for _, q := range []string{"CREATE DATABASE tf_history", "CREATE TABLE tf_history.orders (id BIGINT NOT NULL, amount BIGINT NOT NULL) ENGINE=OLAP DUPLICATE KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1')"} {
		if _, err = db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	in := service.DorisStreamLoadInput{Database: database, Table: "orders", BatchID: "bad", Columns: []string{"id", "amount"}, Rows: []map[string]any{{"id": 1, "amount": "bad"}}}
	bad, err := s.ApplyDorisStreamLoad(ctx, ws.WorkspaceID, p.ID, in)
	if err == nil || bad.Filtered != 1 {
		t.Fatalf("expected rejection %+v %v", bad, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = service.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ws, err = s.OpenWorkspaceSession(ws.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenDatabaseConnection(ctx, ws.WorkspaceID, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListDorisHistory(ctx, ws.WorkspaceID, p.ID, database, in.Table, "bad")
	if err != nil || len(list) != 1 || list[0].Digest != bad.Digest || list[0].CreatedAt == "" || list[0].Filtered != 1 || list[0].Label != bad.Label {
		t.Fatalf("history %+v %v", list, err)
	}
	t.Logf("diagnostics %+v %s %s", list[0].Rejections, bad.Diagnostic, bad.ErrorURL)
	in.Rows[0]["amount"] = 42
	check := func() {
		r, err := s.CheckDorisHistory(ctx, ws.WorkspaceID, p.ID, database, in.Table, "bad")
		if err != nil || r.State != "ABORTED" || r.Label != bad.Label {
			t.Fatalf("original %+v %v", r, err)
		}
	}
	check()
	in.BatchID, in.RetryOf = "fixed", "bad"
	fixed, err := s.ApplyDorisStreamLoad(ctx, ws.WorkspaceID, p.ID, in)
	if err != nil || fixed.State != "VISIBLE" || fixed.RetryOf != "bad" || fixed.Label == bad.Label {
		t.Fatalf("retry %+v %v", fixed, err)
	}
	check()
	in.BatchID, in.RetryOf = "again", "fixed"
	if _, err = s.ApplyDorisStreamLoad(ctx, ws.WorkspaceID, p.ID, in); err == nil {
		t.Fatal("replayed success")
	}
	db, _, _, err = s.DatabaseSession(ws.WorkspaceID, p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var count, sum int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*),SUM(amount) FROM tf_history.orders").Scan(&count, &sum); err != nil || count != 1 || sum != 42 {
		t.Fatal(count, sum, err)
	}
}

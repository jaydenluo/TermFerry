package service

import (
	"context"
	"testing"
)

func TestDorisHistoryRestartAndRetry(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	parent := DorisStreamLoadResult{Scope: "connection", Database: "db", Table: "orders", BatchID: "original", CreatedAt: "2026-12-17T01:02:03Z", Digest: "before", Definition: "schema", State: "ABORTED", Filtered: 1, Diagnostic: "row 2 column amount", Shards: []DorisShard{{State: "VISIBLE", Digest: "ok", Label: "old", First: 1, Last: 1}, {State: "ABORTED", Label: "failed", First: 2, Last: 2}}}
	var rev string
	key := "database-doris-batch:1"
	if err = s.saveDorisBatchReceipt(key, parent, &rev); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list := func(scope, table, batch string) []DorisStreamLoadResult {
		rows, err := s.dorisHistory(context.Background(), scope, "db", table, batch)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := list("connection", "orders", "orig")
	if len(rows) != 1 || rows[0].CreatedAt != parent.CreatedAt || rows[0].Digest != "before" || rows[0].Filtered != 1 || rows[0].Diagnostic != parent.Diagnostic || rows[0].Shards[1].Label != "failed" {
		t.Fatal(rows)
	}
	if len(list("other", "", ""))+len(list("connection", "other", ""))+len(list("connection", "", "other")) != 0 {
		t.Fatal("history leaked")
	}
	child := DorisStreamLoadResult{Scope: "connection", Database: "db", Table: "orders", BatchID: "fixed", RetryOf: "original", Definition: "schema", Digest: "after", Shards: []DorisShard{{Digest: "ok", First: 1, Last: 1}, {Label: "new", State: "NEW"}}}
	n, err := child.inheritVisible(parent)
	if err != nil || n != 1 || child.Shards[0].Label != "old" || child.Shards[1].Label != "new" {
		t.Fatal(n, err)
	}
	child.Shards[0].Digest = "changed"
	if _, err = child.inheritVisible(parent); err == nil {
		t.Fatal("changed prefix accepted")
	}
	child.Shards[0].Digest = "ok"
	if err = s.linkDorisRetry(key, rev, "database-doris-batch:2", child); err != nil {
		t.Fatal(err)
	}
	if err = s.linkDorisRetry(key, rev, "database-doris-batch:3", child); err == nil {
		t.Fatal("double retry")
	}
	if list("connection", "", "orig")[0].RetriedBy != "fixed" || list("connection", "", "fixed")[0].RetryOf != "original" {
		t.Fatal("missing links")
	}
	for _, state := range []string{"VISIBLE", "UNKNOWN", "COMMITTED"} {
		parent.Shards[1].State = state
		if _, err = child.inheritVisible(parent); err == nil {
			t.Fatal(state)
		}
	}
}

func TestDorisRejectedRows(t *testing.T) {
	got := dorisRejections("Reason: column(amount) invalid. src line: {\"amount\":\"bad\"}", []byte(`[{"amount":1},{"amount":"bad"}]`), 50001, "")
	if len(got) != 1 || got[0].Row != 50002 || got[0].Field != "amount" {
		t.Fatal(got)
	}
}

func TestDorisAmbiguousRejectAndMissingDetail(t *testing.T) {
	rows := dorisRejections("Reason: column(amount) invalid secret. src line: {\"amount\":2}\nReason: missing field", []byte(`[{"amount":2},{"amount":2}]`), 1, "secret")
	if len(rows) != 2 || rows[0].Row != 0 || rows[0].Reason != "Reason: column(amount) invalid [redacted]. " || rows[1].Field != "" || rows[1].Row != 0 {
		t.Fatal(rows)
	}
}

func TestDorisRetryRollback(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var rev string
	parent := DorisStreamLoadResult{BatchID: "bad"}
	if err = s.saveDorisBatchReceipt("parent", parent, &rev); err != nil {
		t.Fatal(err)
	}
	child := DorisStreamLoadResult{BatchID: "next", RetryOf: "bad"}
	if err = s.linkDorisRetry("parent", rev, "parent", child); err == nil {
		t.Fatal("conflict accepted")
	}
	p, current, err := s.readDorisBatchReceipt("parent")
	if err != nil || p.RetriedBy != "" || current != rev {
		t.Fatal(p, err)
	}
}

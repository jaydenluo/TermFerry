package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"termferry/internal/service"
)

func TestFilteredPreviewFile(t *testing.T) {
	app, profiles := newTabFixture(t)
	id := profiles[0].ID
	if _, err := app.OpenDatabaseConnection(tabFixtureWorkspace, id, ""); err != nil {
		t.Fatal(err)
	}
	input := service.DatabasePreviewInput{ConnectionID: id, Schema: "main", Table: "items", Offset: 1, Limit: 1,
		Filters: []service.DatabasePreviewFilter{{Column: "note", Operator: "contains", Value: "Alpha"}, {Column: "id", Operator: "in", Values: []string{"2", "11"}}},
		Sorts:   []service.DatabasePreviewSort{{Column: "tag"}, {Column: "id", Descending: true}}}
	dir := t.TempDir()
	path := filepath.Join(dir, "results.jsonl")
	n, err := app.saveDatabasePreview(t.Context(), tabFixtureWorkspace, input, path)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	verify := func() {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != `{"id":"11","note":"Alpha11","tag":"keep"}
{"id":"2","note":"Alpha2","tag":"keep"}
` {
			t.Fatalf("unexpected export %q %v", data, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatal(entries, err)
		}
	}
	verify()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := app.saveDatabasePreview(ctx, tabFixtureWorkspace, input, path); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	verify()
	input.Filters[0].Column = "missing"
	if _, err := app.saveDatabasePreview(t.Context(), tabFixtureWorkspace, input, path); err == nil {
		t.Fatal("invalid column accepted")
	}
	verify()
}

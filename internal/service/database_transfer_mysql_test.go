package service

import "testing"

func TestMySQLImportTargetBoundary(t *testing.T) {
	// Prechecked names make this a pure parser test.
	checked := map[string]bool{"items": true, "itemsSET": true, "line`items": true}
	for _, stmt := range []string{"UPDATE itemsSET SET id=2 WHERE id=1", "DELETE FROM items WHERE id=2", "INSERT INTO db.`line``items`(id) VALUES (2)"} {
		if err := checkMySQLImportTarget(t.Context(), nil, stmt, "db", checked); err != nil {
			t.Fatalf("rejected %q: %v", stmt, err)
		}
	}
	for _, stmt := range []string{"UPDATE itemsSET, other SET id=2", "UPDATE items SET_extra JOIN other SET id=2", "DELETE FROM items USING items JOIN other", "INSERT INTO other.items(id) VALUES (1)"} {
		if err := checkMySQLImportTarget(t.Context(), nil, stmt, "db", checked); err == nil {
			t.Fatalf("unsafe target accepted: %s", stmt)
		}
	}
}

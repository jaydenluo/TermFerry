package service

import "testing"

func TestDatabaseMySQLViewQuery(t *testing.T) {
	for _, source := range []string{
		"SELECT id, name FROM users WHERE id > 1",
		"WITH recent AS (SELECT id FROM users) SELECT id FROM recent",
		"SELECT 'a; b' AS value",
		"SELECT `select` FROM `table`",
	} {
		got, err := databaseViewQuery(source, DatabaseMySQL, "", false)
		if err != nil || got != source {
			t.Fatalf("query %q: got %q err %v", source, got, err)
		}
	}
	for _, source := range []string{
		"INSERT INTO t VALUES (1)",
		"SELECT 1; DROP TABLE t",
		"SELECT 'unterminated",
		"",
	} {
		if _, err := databaseViewQuery(source, DatabaseMySQL, "", false); err == nil {
			t.Fatalf("accepted invalid MySQL view definition %q", source)
		}
	}
}

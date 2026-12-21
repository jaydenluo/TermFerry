package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestAIUsageAcrossHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	open := func() *DB {
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()
	start := make(chan struct{})
	type reservation struct {
		id  int64
		err error
	}
	results := make(chan reservation, 2)
	for _, db := range []*DB{a, b} {
		go func() {
			<-start
			id, err := db.ReserveAI("task", "model", "", AICharge{Micros: 10}, 10, 10)
			results <- reservation{id, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrAIBudget) {
		t.Fatal(first, second)
	}
	if err := a.SettleAI(first.id, "measured", AICharge{Input: 4, Output: 1, Micros: 6}); err != nil {
		t.Fatal(err)
	}
	if err := b.SettleAI(first.id, "rejected", AICharge{}); err == nil {
		t.Fatal("duplicate settlement")
	}
	if _, err := b.ReserveAI("other", "model", "", AICharge{Micros: 5}, 10, 10); !errors.Is(err, ErrAIBudget) {
		t.Fatal(err)
	}
	if _, err := b.ReserveAI("task", "model", "", AICharge{Micros: 4}, 10, 10); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	if _, err := reopened.ReserveAI("other", "model", "", AICharge{Micros: 1}, 10, 10); !errors.Is(err, ErrAIBudget) {
		t.Fatal("reservation lost after reopen", err)
	}
	if _, err := a.SQL().Exec("UPDATE ai_usage SET day='2001-01-01'"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReserveAI("task", "model", "", AICharge{Micros: 1}, 10, 10); !errors.Is(err, ErrAIBudget) {
		t.Fatal("task reset across days", err)
	}
	if _, err := b.ReserveAI("other", "model", "", AICharge{Micros: 1}, 10, 10); err != nil {
		t.Fatal(err)
	}
	usage, err := a.AIUsage()
	if err != nil || len(usage) != 3 || usage[0].Reserved.Micros != 1 || usage[0].Measured.Micros != 0 || usage[2].Measured.Micros != 6 || usage[2].Reserved.Micros != 4 {
		t.Fatal(usage, err)
	}
}

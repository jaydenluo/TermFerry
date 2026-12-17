package service

import (
	"context"
	"testing"
	"time"
)

func TestDatabaseSpaceDaily(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	profile := DatabaseProfile{ID: "one", Engine: DatabasePostgres}
	start := time.Date(2026, 12, 16, 23, 0, 0, 0, time.Local)
	save := func(db string, hour int, sizes ...int64) DatabaseSpaceResult {
		t.Helper()
		r := DatabaseSpaceResult{Engine: profile.Engine, Database: db, Basis: "postgres-relations-v1", CollectedAt: start.Add(time.Duration(hour) * time.Hour).UTC()}
		for i, size := range sizes {
			obj := DatabaseSpaceObject{Schema: "public", Name: []string{"big", "empty", "new"}[i], Kind: "table"}
			if size >= 0 {
				obj.TotalBytes = &size
			}
			r.Objects = append(r.Objects, obj)
		}
		sumDatabaseSpace(&r)
		if err := svc.recordDatabaseSpaceSample(context.Background(), profile, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	save("db", -1, 500, 0)
	save("db", 0, 200, 0)
	save("other", 0, 10)
	save("other", 1, 30)
	r := save("db", 2, 100, 10, 300)
	if len(r.Samples) != 3 || len(r.Daily) != 2 || *r.Daily[0].TotalBytes != 200 || len(r.Tables) != 3 || len(r.Databases) != 2 {
		t.Fatalf("daily snapshot %+v", r)
	}
	if *r.Tables[0].GrowthBytes != -100 || *r.Tables[0].GrowthRate != -50 || r.Tables[1].GrowthRate != nil || *r.Tables[1].GrowthBytes != 10 || !r.Tables[2].FirstSeen || r.Tables[2].GrowthBytes != nil {
		t.Fatalf("growth %+v", r.Tables)
	}
	if *r.Databases[0].GrowthBytes != 210 || *r.Databases[1].GrowthRate != 200 {
		t.Fatalf("db growth %+v", r.Databases)
	}
	save("db", 1, 999)
	r = save("db", 25, 120, -1)
	if *r.Tables[0].GrowthBytes != 20 || r.Tables[1].GrowthBytes != nil || r.Daily[2].TotalBytes != nil || r.Databases[0].GrowthBytes != nil {
		t.Fatalf("late/unknown %+v", r)
	}
	r = save("db", 73, 10)
	if r.Tables[0].GrowthBytes != nil || r.Tables[0].FirstSeen || len(r.Daily) != 4 {
		t.Fatalf("gap %+v", r)
	}
	profile.Username = "other"
	r = save("db", 97, 15)
	if len(r.Daily) != 1 || r.Tables[0].GrowthRate != nil {
		t.Fatalf("profile leak %+v", r)
	}
}

func TestDatabaseSpaceLegacyTotals(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ctx := context.Background()
	profile := DatabaseProfile{ID: "legacy", Engine: DatabaseMySQL}
	old := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	n := int64(20)
	r := DatabaseSpaceResult{Engine: profile.Engine, Database: "db", Schema: "db", Basis: "mysql-metadata-v1", CollectedAt: old.UTC(), VisibleTotalBytes: &n}
	if err = svc.recordDatabaseSpaceSample(ctx, profile, &r); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.db.SQL().Exec("DROP TABLE database_space_days"); err != nil {
		t.Fatal(err)
	}
	n = 30
	r.CollectedAt = old.AddDate(0, 0, 1).UTC()
	r.Objects = []DatabaseSpaceObject{{Schema: "db", Name: "a", Kind: "table", TotalBytes: &n}}
	if err = svc.recordDatabaseSpaceSample(ctx, profile, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Daily) != 2 || r.Daily[0].DataBytes != nil || *r.Databases[0].GrowthBytes != 10 || r.Tables[0].FirstSeen || r.Tables[0].GrowthBytes != nil {
		t.Fatalf("legacy upgrade: %+v", r)
	}
	r.Truncated = true
	if tables := spaceTableTotals(&r); tables != nil {
		t.Fatal("truncated totals used as baseline")
	}
}

func TestDatabaseSpaceDorisLayers(t *testing.T) {
	// Doris 3.0.8 reports a unitless zero and -1 for an unknown row count.
	if size := parseDorisSpaceSize("0.000 "); size == nil || *size != 0 || parseDorisSpaceSize("-1") != nil {
		t.Fatal("zero/unknown")
	}
	r := DatabaseSpaceResult{Engine: DatabaseDoris, Database: "db", Table: "events", VisibleTotalBytes: parseDorisSpaceSize("3 KB")}
	for _, o := range []struct{ kind, size string }{{"partition", "1 KB"}, {"partition", "2 KB"}, {"index", "3 KB"}} {
		r.Objects = append(r.Objects, DatabaseSpaceObject{Kind: o.kind, Parent: r.Table, Name: "events", ReplicaCount: parseDorisSpaceSize("3"), TotalBytes: parseDorisSpaceSize(o.size)})
	}
	if rows := spaceTableTotals(&r); len(rows) != 1 || *rows[0].Size != 3072 {
		t.Fatalf("overlapping layers: %+v", rows)
	}
}

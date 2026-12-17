package service

import (
	"context"
	"flag"
	"os"
	"testing"
	"time"
)

var spaceLocal = flag.Bool("space-local", false, "start disposable PostgreSQL and MySQL for space statistics")

// go test ./internal/service -run TestDatabaseSpaceLocal -count=1 -v -args -space-local
func TestDatabaseSpaceLocal(t *testing.T) {
	if !*spaceLocal {
		t.Skip("requires disposable PostgreSQL and MySQL servers")
	}
	t.Setenv("PATH", "/opt/homebrew/opt/mysql@8.0/bin:/opt/homebrew/opt/postgresql@18/bin:"+os.Getenv("PATH"))
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			user, password := "termferry", ""
			if engine == DatabaseMySQL {
				user, password = "root", "fixture-local-only"
			}
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			const ws = directDatabaseWorkspaceID
			ctx := context.Background()
			profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "Space", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Database: "termferry", Username: user}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = svc.OpenDatabaseConnection(ctx, ws, profile.ID, password); err != nil {
				t.Fatal(err)
			}
			pool, _, _, err := svc.DatabaseSession(ws, profile.ID, "termferry")
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string) {
				t.Helper()
				if _, err := pool.Exec(q); err != nil {
					t.Fatal(q, err)
				}
			}
			if engine == DatabasePostgres {
				exec(`CREATE SCHEMA "archive.parts"`)
				exec(`CREATE TABLE events (id int PRIMARY KEY) PARTITION BY RANGE (id)`)
				exec(`CREATE TABLE "archive.parts".p1 PARTITION OF events FOR VALUES FROM (0) TO (10)`)
				exec(`CREATE TABLE p2 PARTITION OF events FOR VALUES FROM (10) TO (100)`)
			} else {
				exec("CREATE TABLE events (id int PRIMARY KEY) PARTITION BY RANGE(id) (PARTITION p1 VALUES LESS THAN (10),PARTITION p2 VALUES LESS THAN MAXVALUE)")
				exec("CREATE TABLESPACE space_shared ADD DATAFILE 'space_shared.ibd' ENGINE=InnoDB")
				exec("CREATE TABLE a (id int) TABLESPACE space_shared")
				exec("CREATE TABLE b (id int) TABLESPACE space_shared")
				exec("CREATE TABLE scratch (body varbinary(4000)) TABLESPACE space_shared")
				exec("INSERT INTO scratch WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i+1 FROM n WHERE i<1000) SELECT repeat('x',4000) FROM n")
				exec("DROP TABLE scratch")
			}
			exec("INSERT INTO events VALUES (1),(11)")
			read := func(input DatabaseSpaceInput) DatabaseSpaceResult {
				t.Helper()
				r, err := svc.ReadDatabaseSpace(ctx, ws, profile.ID, input)
				if err != nil || len(r.Daily) == 0 || r.LogBytes == nil || r.VisibleTotalBytes == nil {
					t.Fatalf("snapshot %+v %v", r, err)
				}
				return r
			}
			r := read(DatabaseSpaceInput{})
			if engine == DatabaseMySQL {
				if len(r.Objects) != 4 || !r.Estimate || r.FreeBytes == nil || *r.Objects[0].FreeBytes == 0 || *r.Objects[0].FreeBytes != *r.Objects[1].FreeBytes || *r.FreeBytes != *r.Objects[0].FreeBytes+*r.Objects[2].FreeBytes+*r.Objects[3].FreeBytes || r.Objects[0].Storage != "space_shared" {
					t.Fatalf("shared %+v", r)
				}
				t.Logf("shared space counted once, free=%d binlog=%d", *r.FreeBytes, *r.LogBytes)
				return
			}
			if len(r.Tables) != 1 || r.Tables[0].Table != "events" || r.Tables[0].Schema != "public" || *r.Tables[0].TotalBytes != *r.Objects[0].TotalBytes+*r.Objects[1].TotalBytes {
				t.Fatalf("root %+v", r)
			}
			detail := read(DatabaseSpaceInput{Schema: r.Tables[0].Schema, Table: r.Tables[0].Table})
			if len(detail.Objects) != 2 || *detail.VisibleTotalBytes != *r.VisibleTotalBytes {
				t.Fatalf("drill %+v", detail)
			}
			// Replay the real snapshot with a prior local date. DDL runs only on this temporary cluster.
			savePrior := func(r DatabaseSpaceResult, days int) {
				r.CollectedAt = time.Now().AddDate(0, 0, -days).UTC()
				if err := svc.recordDatabaseSpaceSample(ctx, profile, &r); err != nil {
					t.Fatal(err)
				}
			}
			savePrior(r, 2)
			gap := read(DatabaseSpaceInput{})
			if gap.Tables[0].GrowthBytes != nil || gap.Databases[0].GrowthRate != nil {
				t.Fatal("growth across missing day")
			}
			savePrior(r, 1)
			exec("CREATE TABLE fresh (id int)")
			exec("INSERT INTO events SELECT 11+i FROM generate_series(1,80) i")
			exec("ALTER TABLE events ADD COLUMN payload text")
			exec("UPDATE events SET payload=repeat(md5(id::text),50)")
			grown := read(DatabaseSpaceInput{})
			if len(grown.Tables) != 2 || grown.Tables[0].GrowthBytes == nil || *grown.Tables[0].GrowthBytes <= 0 || !grown.Tables[1].FirstSeen || grown.Tables[1].GrowthBytes != nil {
				t.Fatalf("growth %+v", grown.Tables)
			}
			savePrior(grown, 1)
			exec("TRUNCATE events")
			shrunk := read(DatabaseSpaceInput{})
			if *shrunk.Tables[0].GrowthBytes >= 0 {
				t.Fatal("missing shrink")
			}
			t.Logf("WAL=%d growth=%d shrink=%d firstSeen=%t", *r.LogBytes, *grown.Tables[0].GrowthBytes, *shrunk.Tables[0].GrowthBytes, grown.Tables[1].FirstSeen)
			exec("CREATE ROLE limited LOGIN")
			exec("GRANT SELECT ON fresh TO limited")
			limited, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "Limited", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Database: "termferry", Username: "limited"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = svc.OpenDatabaseConnection(ctx, ws, limited.ID, ""); err != nil {
				t.Fatal(err)
			}
			partial, err := svc.ReadDatabaseSpace(ctx, ws, limited.ID, DatabaseSpaceInput{})
			if err != nil || partial.LogBytes != nil || partial.VisibleCount != 1 || partial.ObjectCount != 3 || len(partial.Tables) != 0 || len(partial.Daily) != 1 || partial.Daily[0].TotalBytes != nil || len(partial.Warnings) < 2 {
				t.Fatalf("partial %+v %v", partial, err)
			}
			t.Logf("limited role sees %d/%d: %v", partial.VisibleCount, partial.ObjectCount, partial.Warnings)
		})
	}
}

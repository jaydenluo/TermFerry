package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDatabaseCreateTableValidation(t *testing.T) {
	input := DatabaseCreateTableInput{DatabaseTableInput: DatabaseTableInput{Table: "order", Schema: "public"}, Columns: []DatabaseCreateColumn{{Name: "a", Type: "text); DROP TABLE demo;--"}}}
	if _, err := databaseCreateSQL(DatabasePostgres, input); err == nil {
		t.Fatal("unexpected type accepted")
	}
	input.Columns[0].Type = "integer"
	input.Columns = append(input.Columns, input.Columns[0])
	if _, err := databaseCreateSQL(DatabasePostgres, input); err == nil {
		t.Fatal("duplicate field accepted")
	}
	input.Columns = input.Columns[:1]
	input.Table = strings.Repeat("中", 22)
	if _, err := databaseCreateSQL(DatabasePostgres, input); err == nil {
		t.Fatal("PostgreSQL truncation risk")
	}
}

func TestDatabaseCreateTableIntegration(t *testing.T) {
	if !*localCellEdit {
		t.Skip("use -cell-edit-local")
	}
	for _, engine := range []string{DatabasePostgres, DatabaseMySQL} {
		t.Run(engine, func(t *testing.T) {
			port := startCellEditFixture(t, engine)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			svc, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			schema, user, password := "public", "termferry", ""
			if engine == DatabaseMySQL {
				schema, user, password = "termferry", "root", "fixture-local-only"
			}
			const ws = directDatabaseWorkspaceID
			connect := func(readOnly bool) string {
				profile, err := svc.CreateDatabaseProfile("", DatabaseConnectionInput{Profile: DatabaseProfile{Name: "fixture", Engine: engine, Transport: "direct", Host: "127.0.0.1", Port: port, Username: user, Database: "termferry", ReadOnly: readOnly}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = svc.OpenDatabaseConnection(ctx, ws, profile.ID, password); err != nil {
					t.Fatal(err)
				}
				return profile.ID
			}
			in := DatabaseCreateTableInput{DatabaseTableInput: DatabaseTableInput{ConnectionID: connect(false), Database: "termferry", Schema: schema, Table: "order"}, Columns: []DatabaseCreateColumn{
				{Name: "tenant", Type: "int", Primary: true}, {Name: "id", Type: "bigint", Primary: true}, {Name: "备注", Type: "varchar(100)", Nullable: true}}}
			preview, err := svc.CreateDatabaseTable(ctx, ws, in, false)
			if err != nil || !strings.Contains(preview.SQL, "PRIMARY KEY") {
				t.Fatalf("%+v %v", preview, err)
			}
			in.Token = preview.Token
			in.Columns[1].Type = "integer"
			if _, err = svc.CreateDatabaseTable(ctx, ws, in, true); err == nil {
				t.Fatal("stale preview accepted")
			}
			in.Columns[1].Type = "bigint"
			if _, err = svc.CreateDatabaseTable(ctx, ws, in, true); err != nil {
				t.Fatal(err)
			}
			actual, err := svc.GetDatabaseTableStructure(ctx, ws, in.DatabaseTableInput)
			if err != nil || len(actual.Columns) != 3 || !actual.Columns[2].Nullable || len(actual.Indexes) != 1 || !actual.Indexes[0].Primary || strings.Join(actual.Indexes[0].Columns, ",") != "tenant,id" {
				t.Fatalf("%+v %v", actual, err)
			}
			if _, err = svc.CreateDatabaseTable(ctx, ws, in, true); err == nil {
				t.Fatal("expected name conflict")
			}
			in.ConnectionID = connect(true)
			in.Table = "denied"
			if _, err = svc.CreateDatabaseTable(ctx, ws, in, true); !errors.Is(err, errDatabaseProfileReadOnly) {
				t.Fatalf("read-only: %v", err)
			}
		})
	}
}

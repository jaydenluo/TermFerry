package service

import (
	"slices"
	"strings"
	"testing"
)

func TestDatabaseMappingTables(t *testing.T) {
	source := databaseMappingSide{endpoint: DatabaseCompareEndpoint{Schema: "left"}, tables: []DatabaseCatalogTable{
		{Name: "orders", Kind: "BASE TABLE"}, {Name: "ITEMS", Kind: "BASE TABLE"}, {Name: "summary", Kind: "VIEW"},
	}}
	target := databaseMappingSide{endpoint: DatabaseCompareEndpoint{Schema: "right"}, tables: []DatabaseCatalogTable{
		{Name: "orders", Kind: "BASE TABLE"}, {Name: "items", Kind: "BASE TABLE"}, {Name: "Items", Kind: "BASE TABLE"},
	}}
	rules, notes := suggestDatabaseMappingTables(source, target, DatabaseMappingInput{Mode: "difference"})
	if len(rules) != 1 || rules[0].Source != "orders" || rules[0].Target != "orders" || len(notes) != 1 || !strings.Contains(notes[0], "items Items") {
		t.Fatalf("matched rules %+v, notes %v", rules, notes)
	}
	rules, _ = suggestDatabaseMappingTables(source, target, DatabaseMappingInput{
		Mode: "difference", Rules: []DatabaseMappingRule{{Source: "ITEMS", Target: "Items"}},
	})
	if len(rules) != 1 || rules[0].Target != "Items" {
		t.Fatalf("manual pair not retained: %+v", rules)
	}
}

func TestDatabaseMappingFieldsAndKeys(t *testing.T) {
	left := databaseMappingTable{exists: true, layout: databaseCompareLayout{structure: DatabaseTableStructure{
		Columns: []DatabaseColumn{{Name: "id", Type: "int"}, {Name: "tenant", Type: "int"}, {Name: "value", Type: "text"}},
		Indexes: []DatabaseIndex{{Unique: true, Primary: true, Columns: []string{"tenant", "id"}, orderable: true}},
	}}}
	right := databaseMappingTable{exists: true, layout: databaseCompareLayout{structure: DatabaseTableStructure{
		Columns: []DatabaseColumn{{Name: "id", Type: "int"}, {Name: "Tenant", Type: "int"}, {Name: "value", Type: "int"}},
		Indexes: []DatabaseIndex{{Unique: true, Columns: []string{"id", "Tenant"}, orderable: true}},
	}}}
	rule := DatabaseMappingRule{}
	suggestDatabaseMappingFields(&rule, DatabasePostgres, "difference", left, right)
	want := []DatabaseCompareMapping{{Source: "tenant", Target: "Tenant"}, {Source: "id", Target: "id"}}
	if !slices.Equal(rule.Keys, want) || len(rule.Fields) != 2 || !strings.Contains(strings.Join(rule.Notes, " "), "类型不兼容") {
		t.Fatalf("expected ordered compound key and skipped incompatible field: %+v", rule)
	}
	right.layout.structure.Indexes = nil
	rule = DatabaseMappingRule{}
	suggestDatabaseMappingFields(&rule, DatabasePostgres, "difference", left, right)
	if len(rule.Keys) != 0 || !strings.Contains(strings.Join(rule.Notes, " "), "找不到可配对") {
		t.Fatalf("missing key should be reported: %+v", rule)
	}
	left.layout.structure.Indexes = []DatabaseIndex{
		{Unique: true, Columns: []string{"id"}, orderable: true}, {Unique: true, Columns: []string{"tenant"}, orderable: true},
	}
	right.layout.structure.Indexes = []DatabaseIndex{
		{Unique: true, Columns: []string{"id"}, orderable: true}, {Unique: true, Columns: []string{"Tenant"}, orderable: true},
	}
	rule = DatabaseMappingRule{}
	suggestDatabaseMappingFields(&rule, DatabasePostgres, "difference", left, right)
	if len(rule.Keys) != 0 || !strings.Contains(strings.Join(rule.Notes, " "), "多个匹配键候选") {
		t.Fatalf("ambiguous keys should be reported: %+v", rule)
	}
}

func TestDatabaseMappingConversions(t *testing.T) {
	source := databaseMappingTable{exists: true, layout: databaseCompareLayout{
		structure: DatabaseTableStructure{Columns: []DatabaseColumn{{Name: "id", Type: "bigint unsigned"}, {Name: "unsupported", Type: "geometry"}}},
		metadata:  map[string]databaseCompareColumnMeta{"id": {dataType: "bigint"}, "unsupported": {dataType: "geometry"}},
	}}
	rule := DatabaseMappingRule{}
	suggestDatabaseMappingFields(&rule, DatabaseMySQL, "cross", source, databaseMappingTable{})
	if len(rule.Fields) != 1 || !slices.Equal(rule.Skip, []string{"unsupported"}) || !strings.Contains(strings.Join(rule.Notes, " "), "NUMERIC(20,0)") {
		t.Fatalf("expected reusable conversion and explicit skip: %+v", rule)
	}
	if _, compatible := databaseMappingConversion("doris", DatabasePostgres, source.layout,
		DatabaseColumn{Name: "ts", Type: "timestamp(6) with time zone"}, DatabaseColumn{Name: "ts", Type: "DATETIMEV2(6)"}, true); !compatible {
		t.Fatal("existing PostgreSQL-to-Doris timestamp conversion should be suggested")
	}
}

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDorisWritePreflight(t *testing.T) {
	table := DorisTable{Model: "aggregate", Keys: []string{"id"}, Columns: []DorisColumn{{Name: "id", Type: "BIGINT", IsKey: true}, {Name: "v", Type: "decimalv3(8, 2)"}}, DDL: "  `v` decimal(8, 2) SUM NOT NULL,\nPARTITION BY RANGE(`id`)\n(PARTITION p VALUES [(\"-9223372036854775808\"), (\"100\")))", Distribution: "DISTRIBUTED BY HASH(`id`) BUCKETS 1", Partitions: []map[string]any{{"PartitionName": "p", "DistributionKey": "id"}}}
	rows := []map[string]any{{"id": "01", "v": "1.20"}, {"id": 1, "v": "2.3"}}
	p, err := newDorisPlan(table, rows)
	if err != nil {
		t.Fatal(err)
	}
	baseline := []map[string]any{{"id": "1", "v": "10"}}
	want, err := p.expected(baseline)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.digest([]map[string]any{{"id": "1", "v": "13.50"}})
	if err != nil || want != got {
		t.Fatalf("wrong aggregate %s %s %v", want, got, err)
	}
	for _, tc := range []struct{ field, value, hint string }{{"id", "100", "分区"}, {"v", "0.001", "精度"}, {"v", "1000000", "精度"}, {"id", "1.2", "整数"}} {
		old := rows[0][tc.field]
		rows[0][tc.field] = tc.value
		if _, err := newDorisPlan(table, rows); err == nil || !strings.Contains(err.Error(), tc.hint) {
			t.Errorf("%+v %v", tc, err)
		}
		rows[0][tc.field] = old
	}
	table.Model = "unique"
	if _, err := newDorisPlan(table, rows); err == nil {
		t.Fatal("coerced duplicate")
	}
	table.Model = "duplicate"
	p, err = newDorisPlan(table, rows)
	if err != nil {
		t.Fatal(err)
	}
	want, _ = p.expected(baseline)
	got, _ = p.digest(rows)
	if want == got {
		t.Fatal("lost baseline")
	}
	table.Distribution = "DISTRIBUTED BY HASH(`missing`) BUCKETS 1"
	if _, err := newDorisPlan(table, rows); err == nil || !strings.Contains(err.Error(), "分桶") {
		t.Fatal(err)
	}
}

func TestDorisPreflightDisconnectedNodes(t *testing.T) {
	be := httptest.NewServer(http.NotFoundHandler())
	be.Close()
	fe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 || r.Header.Get("label") != "" {
			t.Error("probe submitted batch")
		}
		w.Header().Set("Location", be.URL+r.URL.Path)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer fe.Close()
	front, _ := url.Parse(fe.URL)
	client := dorisHTTPClient{front: front, backends: map[string]bool{be.URL: true}, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, node := range []string{"BE", "FE"} {
		probe, err := client.probe(context.Background(), "warehouse", "events")
		if err != nil || probe.BE || probe.FE != (node == "BE") || !strings.Contains(probe.Message, node) || !strings.Contains(probe.Message, "请检查") {
			t.Fatalf("%s: %+v %v", node, probe, err)
		}
		fe.Close()
	}
}

func TestDorisScalarPrecision(t *testing.T) {
	for _, tc := range []struct {
		kind, value string
		valid       bool
	}{
		{"datetimev2(3)", "2026-01-01 01:02:03.1234", false},
		{"datetimev2(6)", "2026-01-01 01:02:03.123456", true},
		{"decimal(24,5)", "1234567890123456789.12345", true},
		{"decimal(24,5)", "1234567890123456789.123456", false},
		{"varchar(2)", "汉", false},
		{"tinyint", "128", false},
	} {
		if _, err := dorisScalar(DorisColumn{Type: tc.kind}, tc.value); (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

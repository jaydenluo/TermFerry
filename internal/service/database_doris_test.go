package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestDatabaseDorisRedirectValidatesDestination(t *testing.T) {
	front, err := parseDorisOrigin("https://fe.example:8030")
	if err != nil {
		t.Fatal(err)
	}
	client := &dorisHTTPClient{front: front, backends: map[string]bool{"https://be.example:8040": true}}
	expected := client.endpoint("api", "warehouse", "events", "_stream_load")
	for _, tt := range []struct {
		location string
		valid    bool
	}{
		{"https://be.example:8040/api/warehouse/events/_stream_load", true},
		{"http://be.example:8040/api/warehouse/events/_stream_load", false},
		{"https://be.example:8040/api/warehouse/elsewhere/_stream_load", false},
		{"https://untrusted.example:8040/api/warehouse/events/_stream_load", false},
		{"https://user@be.example:8040/api/warehouse/events/_stream_load", false},
	} {
		response := &http.Response{
			Request: &http.Request{URL: expected}, StatusCode: http.StatusTemporaryRedirect,
			Header: http.Header{"Location": []string{tt.location}},
		}
		_, err := client.redirect(response, expected)
		if (err == nil) != tt.valid {
			t.Fatalf("redirect validation for %s: %v", tt.location, err)
		}
	}
}

func TestDatabaseDorisStreamLoadStateAndPayload(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"Status":"Publish Timeout","NumberTotalRows":2,"NumberLoadedRows":2,"NumberFilteredRows":0}`)
	}))
	t.Cleanup(backend.Close)
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "get_load_state") {
			_, _ = fmt.Fprint(w, `{"code":0,"data":"VISIBLE"}`)
			return
		}
		w.Header().Set("Location", backend.URL+r.URL.Path)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(frontend.Close)
	front, _ := url.Parse(frontend.URL)
	client := dorisHTTPClient{
		front: front, backends: map[string]bool{backend.URL: true},
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	ctx := context.Background()
	reply, err := client.streamLoad(ctx, "warehouse", "events", "termferry_example", []byte(`[{"id":1},{"id":2}]`))
	if err != nil || reply.Status != "Publish Timeout" || reply.LoadedRows != 2 {
		t.Fatalf("publish pending response: %+v %v", reply, err)
	}
	state, err := client.loadState(ctx, "warehouse", "termferry_example")
	if err != nil || state != "VISIBLE" || classifyDorisLoadState(state) != "already-visible" {
		t.Fatalf("published state: %s %v", state, err)
	}
}

func TestDatabaseDorisUniqueKeyBatchValidation(t *testing.T) {
	meta := DorisTable{
		Model: "unique", Keys: []string{"id"},
		Columns: []DorisColumn{{Name: "id", Type: "BIGINT", IsKey: true}, {Name: "amount", Type: "BIGINT"}},
	}
	columns := []string{"id", "amount"}
	rows := []map[string]any{{"id": 1, "amount": 2}, {"id": "1", "amount": 3}}
	if _, err := stageDorisRows(context.Background(), meta, DorisStreamLoadInput{Columns: columns, Rows: rows}); err == nil {
		t.Fatal("duplicate unique key accepted")
	}
	meta.Model = "duplicate"
	snapshot, err := stageDorisRows(context.Background(), meta, DorisStreamLoadInput{Columns: columns, Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.close()
	if len(snapshot.parts) != 1 || snapshot.parts[0].Last != 2 {
		t.Fatal(snapshot.parts)
	}
	if _, err := dorisTransferValue([]byte("test"), "BLOB", "VARCHAR"); err == nil {
		t.Fatal("potentially lossy binary transfer accepted")
	}
}

func TestDatabaseDorisBatchReceiptIsPersistent(t *testing.T) {
	directory := t.TempDir()
	svc, err := New(directory)
	if err != nil {
		t.Fatal(err)
	}
	expected := DorisStreamLoadResult{Shards: []DorisShard{{First: 1, Last: 1, Label: "termferry_label", State: "VISIBLE", Digest: "digest"}}, Label: "termferry_label", Digest: "digest", State: "VISIBLE", InputRows: 1, LoadedRows: 1}
	var revision string
	err = svc.saveDorisBatchReceipt("fixture-receipt", expected, &revision)
	if err := errors.Join(err, svc.Close()); err != nil {
		t.Fatal(err)
	}
	svc, err = New(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	actual, current, err := svc.readDorisBatchReceipt("fixture-receipt")
	if err != nil || current != revision || !reflect.DeepEqual(actual, expected) {
		t.Fatalf("receipt after reconnect: %+v %v", actual, err)
	}
	actual.State = "UNKNOWN"
	if err := svc.saveDorisBatchReceipt("fixture-receipt", actual, &current); err != nil {
		t.Fatal(err)
	}
	if err := svc.saveDorisBatchReceipt("fixture-receipt", expected, &revision); err == nil {
		t.Fatal("stale receipt accepted")
	}
}

func TestDatabaseDorisBackupBatchDecodesExactNumbers(t *testing.T) {
	content := "{\"id\":9007199254740993,\"payload\":null}\n{\"id\":2,\"payload\":[1,2]}\n"
	var digestA, digestB dorisBackupDigest
	err := readDorisBackupBatches(context.Background(), strings.NewReader(content), func(number int, rows []map[string]any) error {
		if number != 1 || len(rows) != 2 || fmt.Sprint(rows[0]["id"]) != "9007199254740993" || rows[0]["payload"] != nil {
			return fmt.Errorf("backup batch altered values: %+v", rows)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{"one", "two", "one"} {
		digestA.add([]byte(row))
	}
	for _, row := range []string{"one", "one", "two"} {
		digestB.add([]byte(row))
	}
	if digestA != digestB {
		t.Fatal("table digest depends on row order")
	}
	digestB.add([]byte("one"))
	if digestA.hex() == digestB.hex() {
		t.Fatal("duplicate row did not affect table digest")
	}
}

func TestDatabaseDorisRestoreDDLRewritesOnlyTarget(t *testing.T) {
	meta := DorisTable{
		Name: "records", DDL: "CREATE TABLE `records` (\n `id` BIGINT\n) ENGINE=OLAP\nUNIQUE KEY(`id`)\nDISTRIBUTED BY HASH(`id`) BUCKETS 1",
	}
	actual, err := dorisRestoreDDL(meta, "isolation")
	if err != nil || !strings.HasPrefix(actual, "CREATE TABLE `isolation`.`records` (") || !strings.HasSuffix(actual, "BUCKETS 1") {
		t.Fatalf("rewritten DDL = %s, %v", actual, err)
	}
}

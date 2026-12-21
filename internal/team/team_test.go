package team

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"termferry/internal/store"
)

type fixture struct {
	t                        *testing.T
	s                        *httptest.Server
	now                      atomic.Int64
	owner, alice, bob, other ed25519.PrivateKey
	project, otherProject    string
}

func key(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, owner: key(t), alice: key(t), bob: key(t), other: key(t)}
	f.now.Store(time.Now().Unix())
	path := filepath.Join(t.TempDir(), "isolated team.db")
	if err := store.InitTeamStore(path, Identity(f.owner)); err != nil {
		t.Fatal(err)
	}
	if err := store.InitTeamStore(path, Identity(f.other)); err == nil {
		t.Fatal("second initialization replaced the owner")
	}
	db, err := store.OpenTeamStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	handler := NewServer(db, func(v string) string { return strings.ReplaceAll(v, "test-secret", "[redacted]") })
	handler.now = func() time.Time { return time.Unix(f.now.Load(), 0) }
	f.s = httptest.NewTLSServer(handler)
	t.Cleanup(f.s.Close)
	f.project = f.expect(f.owner, Request{Action: "create-project", Name: "Shared ops"}, "").ID
	f.otherProject = f.expect(f.owner, Request{Action: "create-project", Name: "Another project"}, "").ID
	f.grant(f.alice, View|Operate|Approve, 0)
	f.grant(f.bob, AllPermissions, 0)
	f.expect(f.owner, Request{Action: "set-member", Project: f.otherProject, Member: Member{ID: Identity(f.other), Name: "Other", Permissions: AllPermissions}}, "")
	return f
}

func (f *fixture) grant(actor ed25519.PrivateKey, permissions int, version int64) {
	f.expect(f.owner, Request{Action: "set-member", Member: Member{ID: Identity(actor), Name: "Member", Permissions: permissions, Version: version}}, "")
}

func (f *fixture) expect(actor ed25519.PrivateKey, input Request, code string) Response {
	f.t.Helper()
	if input.Project == "" {
		input.Project = f.project
	}
	body, _ := json.Marshal(input)
	out := f.send(actor, body, body, rand.Text(), "")
	if out.Code != code {
		f.t.Fatalf("%s wanted %q, got %+v", input.Action, code, out)
	}
	return out
}

func (f *fixture) send(actor ed25519.PrivateKey, body, signed []byte, nonce, claimed string) Response {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.s.URL+apiPath, bytes.NewReader(body))
	if err != nil {
		f.t.Error(err)
		return Response{Code: "test_failure"}
	}
	signRequest(req, actor, time.Unix(f.now.Load(), 0), nonce, signed)
	if claimed != "" {
		req.Header.Set("X-Team-Identity", claimed)
	}
	resp, err := f.s.Client().Do(req)
	if err != nil {
		f.t.Error(err)
		return Response{Code: "test_failure"}
	}
	defer resp.Body.Close()
	var out Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		f.t.Error(err)
		return Response{Code: "test_failure"}
	}
	if (resp.StatusCode == http.StatusOK) != (out.Code == "") || resp.Header.Get("Cache-Control") != "no-store" {
		f.t.Errorf("unexpected status or cache policy: %v, %v", resp.StatusCode, resp.Header)
	}
	return out
}

func TestTeamKnowledgeSharingTLS(t *testing.T) {
	f := newFixture(t)
	out, err := call(t.Context(), f.s.Client(), f.s.URL, f.alice, Request{Action: "projects"})
	if err != nil || out.ID != Identity(f.alice) || len(out.Projects) != 1 || out.Projects[0].ID != f.project {
		t.Fatalf("desktop protocol client failed: %+v, %v", out, err)
	}
	target := uuid.NewString()
	publish := Request{Action: "publish", Target: target, Title: "Gateway runbook", Summary: "Check health. test-secret"}
	f.expect(f.alice, publish, "")
	items := f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge
	if len(items) != 1 || items[0].ID != target || items[0].Revision != 1 || items[0].Summary != "Check health. [redacted]" {
		t.Fatalf("only the selected and sanitized summary should be shared: %+v", items)
	}
	f.expect(f.other, Request{Action: "knowledge"}, "forbidden")
	for _, field := range []string{"rawLog", "privateHistory", "credentials", "source", "content"} {
		body, _ := json.Marshal(map[string]any{"action": "publish", "project": f.project, "target": uuid.NewString(), "title": "Synthetic", "summary": "Independent summary", field: "synthetic private fixture"})
		if result := f.send(f.alice, body, body, rand.Text(), ""); result.Code != "invalid" {
			t.Fatalf("private field %s accepted: %+v", field, result)
		}
	}
	publish.Project, publish.Revision = f.project, 1
	var wg sync.WaitGroup
	codes := make(chan string, 2)
	for index, member := range []ed25519.PrivateKey{f.alice, f.bob} {
		request := publish
		request.Summary = []string{"Alice revision", "Bob revision"}[index]
		body, _ := json.Marshal(request)
		wg.Go(func() { codes <- f.send(member, body, body, rand.Text(), "").Code })
	}
	wg.Wait()
	first, second := <-codes, <-codes
	if !(first == "" && second == "conflict" || second == "" && first == "conflict") {
		t.Fatalf("expected one competing edit to win: %q, %q", first, second)
	}
	items = f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge
	if len(items) != 1 || items[0].Revision != 2 || !strings.HasSuffix(items[0].Summary, " revision") {
		t.Fatalf("unexpected content after concurrent writes: %+v", items)
	}
	f.grant(f.alice, Operate, 1)
	f.expect(f.alice, Request{Action: "knowledge"}, "forbidden")
	versions := f.expect(f.alice, Request{Action: "knowledge-versions"}, "").Knowledge
	if len(versions) != 1 || versions[0].Title != "" || versions[0].Summary != "" {
		t.Fatalf("operate-only role received content: %+v", versions)
	}
	f.expect(f.alice, Request{Action: "stop", Target: target, Revision: 2}, "")
	items = f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge
	if len(items) != 1 || !items[0].Stopped || items[0].Title != "" || items[0].Summary != "" || items[0].Revision != 3 {
		t.Fatalf("stopped share returned content: %+v", items)
	}
	f.expect(f.bob, publish, "conflict")
	f.grant(f.bob, 0, 1)
	f.expect(f.bob, Request{Action: "knowledge"}, "forbidden")
}

func TestTeamTwoPersonApprovalTLS(t *testing.T) {
	f := newFixture(t)
	f.expect(f.owner, Request{Action: "set-policy", Revision: 1, Separation: true}, "")
	target := uuid.NewString()
	newProposal := func(version int64) Request {
		out := f.expect(f.alice, Request{Action: "publish", Target: target, Revision: version, Title: "Selected title", Summary: "Reviewed summary"}, "")
		return Request{Action: "approve", Project: f.project, Target: target, Revision: version, Proposal: out.ID}
	}
	decision := newProposal(0)
	f.expect(f.alice, decision, "self_approval")
	wrong := decision
	wrong.Target = uuid.NewString()
	f.expect(f.bob, wrong, "invalid_approval")
	wrong.Target, wrong.Revision = target, 1
	f.expect(f.bob, wrong, "invalid_approval")
	wrong = decision
	wrong.Project = f.otherProject
	f.expect(f.owner, wrong, "invalid_approval")
	body, _ := json.Marshal(decision)
	if result := f.send(f.alice, body, body, rand.Text(), Identity(f.bob)); result.Code != "identity" {
		t.Fatalf("forged identity accepted: %+v", result)
	}
	wrong = decision
	wrong.Title = "tampered signed payload"
	changed, _ := json.Marshal(wrong)
	if result := f.send(f.bob, changed, body, rand.Text(), ""); result.Code != "identity" {
		t.Fatalf("tampered body accepted: %+v", result)
	}
	if rows := f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge; len(rows) != 0 {
		t.Fatalf("unauthorized attempts published: %+v", rows)
	}
	nonce := rand.Text()
	if result := f.send(f.bob, body, body, nonce, ""); result.Code != "" {
		t.Fatalf("independent approval rejected: %+v", result)
	}
	if result := f.send(f.bob, body, body, nonce, ""); result.Code != "identity" {
		t.Fatalf("replayed proof accepted: %+v", result)
	}
	decision.Action = "execute"
	f.expect(f.bob, decision, "invalid_approval")
	f.expect(f.alice, decision, "")
	f.expect(f.alice, decision, "conflict")
	if rows := f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge; len(rows) != 1 || rows[0].Revision != 1 || rows[0].Summary != "Reviewed summary" {
		t.Fatalf("approved payload was not applied exactly once: %+v", rows)
	}

	revoked := newProposal(1)
	f.expect(f.bob, revoked, "")
	f.grant(f.bob, View|Operate|Audit, 1)
	revoked.Action = "execute"
	f.expect(f.alice, revoked, "invalid_approval")
	f.grant(f.bob, AllPermissions, 2)
	f.expect(f.alice, revoked, "invalid_approval")

	expired := newProposal(1)
	f.expect(f.bob, expired, "")
	f.now.Add(int64(approvalLifetime / time.Second))
	expired.Action = "execute"
	f.expect(f.alice, expired, "invalid_approval")
	f.expect(f.alice, Request{Action: "proposals"}, "")

	first, stale := newProposal(1), newProposal(1)
	f.expect(f.bob, first, "")
	f.expect(f.bob, stale, "")
	first.Action, stale.Action = "execute", "execute"
	f.expect(f.alice, first, "")
	f.expect(f.alice, stale, "conflict")

	policy := newProposal(2)
	f.expect(f.bob, policy, "")
	f.expect(f.owner, Request{Action: "set-policy", Revision: 2}, "")
	f.expect(f.owner, Request{Action: "set-policy", Revision: 3, Separation: true}, "")
	policy.Action = "execute"
	f.expect(f.alice, policy, "invalid_approval")
	if rows := f.expect(f.bob, Request{Action: "knowledge"}, "").Knowledge; len(rows) != 1 || rows[0].Revision != 2 {
		t.Fatalf("failed approvals mutated knowledge: %+v", rows)
	}

	audit := f.expect(f.bob, Request{Action: "audit", Actor: Identity(f.alice)}, "").Audit
	found := map[string]bool{}
	for _, event := range audit {
		if event.Actor != Identity(f.alice) {
			t.Fatalf("wrong actor in filtered audit: %+v", event)
		}
		if event.Target == target {
			found[event.Action+":"+event.Result] = true
		}
	}
	for _, expected := range []string{"publish:ok", "approve:self_approval", "execute:ok", "execute:invalid_approval", "execute:conflict"} {
		if !found[expected] {
			t.Errorf("audit is missing %s: %+v", expected, audit)
		}
	}
	if audit := f.expect(f.other, Request{Action: "audit", Project: f.otherProject, Actor: Identity(f.alice)}, "").Audit; len(audit) != 0 {
		t.Fatalf("another project's audit leaked: %+v", audit)
	}
	f.expect(f.alice, Request{Action: "audit"}, "forbidden")
}

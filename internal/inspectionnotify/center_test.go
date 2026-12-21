package inspectionnotify

import (
	"sync"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"
)

type fixture struct {
	state    string
	sent     []message
	fail     bool
	requests int
}

func (f *fixture) permission() string { return f.state }
func (f *fixture) request()           { f.requests++ }
func (f *fixture) close()             {}
func (f *fixture) send(m message) bool {
	f.sent = append(f.sent, m)
	return !f.fail
}

func TestInspectionClickDuringLaunch(t *testing.T) {
	c := &Center{platform: &fixture{state: denied}}
	first, second := uuid.NewString(), uuid.NewString()
	c.activate(first)
	clicks := 0
	c.Bind(func() {}, func() { clicks++ })
	if got := c.Status(); got.EventID != first || got.Sequence != 1 || clicks != 0 {
		t.Fatalf("lost or replayed cold launch click: %+v, callbacks %d", got, clicks)
	}
	c.activate(second)
	if got := c.Status(); got.EventID != second || got.Sequence != 2 || clicks != 1 {
		t.Fatalf("missed live click: %+v, callbacks %d", got, clicks)
	}
}

func TestInspectionNativeDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{state: prompt}
		clicks, changes := 0, 0
		c := &Center{platform: f, clicked: func() { clicks++ }, changed: func() { changes++ },
			queue: make(chan message, 300), stop: make(chan struct{}), done: make(chan struct{})}
		go c.run()
		defer c.Close()
		if c.Status().Permission != prompt || f.requests != 0 {
			t.Fatal("unexpected automatic permission request")
		}
		c.RequestPermission()
		f.state = denied
		c.RequestPermission()
		suppressed := uuid.NewString()
		c.Post(suppressed, "alarm")
		synctest.Wait()
		if c.Status().Permission != denied || len(f.sent) != 0 || f.requests != 1 {
			t.Fatal("denied notification escaped")
		}
		f.state = allowed
		c.Post(suppressed, "alarm")
		c.Post("https://private.invalid/?token=secret", "alarm")
		c.Post(uuid.NewString(), "alarm: user@host")
		c.Post(uuid.NewString(), "repair_started")
		c.Post(uuid.NewString(), "repair_succeeded")
		id := uuid.NewString()
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { c.Post(id, "alarm") })
		}
		wg.Wait()
		recovered, failed := uuid.NewString(), uuid.NewString()
		c.Post(recovered, "recovered")
		c.Post(failed, "repair_failed")
		synctest.Wait()
		if len(f.sent) != 3 || f.sent[0].id != id || f.sent[1].id != recovered || f.sent[2].id != failed {
			t.Fatalf("duplicated or unexpected delivery: %+v", f.sent)
		}
		for i, title := range []string{"巡检异常", "巡检已恢复", "巡检修复失败"} {
			if f.sent[i].title != "TermFerry · "+title || f.sent[i].body != "点击查看应用内的巡检记录。" {
				t.Fatal(f.sent[i])
			}
		}
		c.activate("repair://start")
		c.activate(id)
		if s := c.Status(); s.Sequence != 1 || s.EventID != id || clicks != 1 {
			t.Fatal(s)
		}
		c.activate(recovered)
		if s := c.Status(); s.Sequence != 2 || s.EventID != recovered || clicks != 2 {
			t.Fatal(s)
		}
		f.fail = true
		c.Post(uuid.NewString(), "unavailable")
		synctest.Wait()
		if c.Status().Permission != "failed" || changes != 1 {
			t.Fatal("missing send failure warning")
		}
		f.fail = false
		c.Post(uuid.NewString(), "data_resumed")
		synctest.Wait()
		if c.Status().Permission != allowed || len(f.sent) != 5 || changes != 2 {
			t.Fatal("delivery did not resume")
		}
	})
}

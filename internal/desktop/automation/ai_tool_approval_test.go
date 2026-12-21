package automation

import (
	"context"
	"sync"
	"testing"

	"termferry/internal/service"
)

func TestToolApprovalReplyConsumedOnce(t *testing.T) {
	var reply func(...interface{})
	var previous func(...interface{})
	var eventID, previousID string
	for _, want := range []bool{false, true} {
		stopped := false
		got := awaitToolApproval(t.Context(), service.ToolApproval{}, func(name string, callback func(...interface{})) func() {
			eventID, reply = name, callback
			return func() { stopped = true }
		}, func(name string, data ...interface{}) {
			if name != "tool:approval" {
				return
			}
			if eventID == previousID || data[0] != eventID {
				t.Fatal("wrong approval identity")
			}
			if previous != nil {
				previous(true)
			}
			reply("true") // A malformed client response cannot approve.
			reply(want)
			var wg sync.WaitGroup
			for i := 0; i < 10; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); reply(!want) }()
			}
			wg.Wait()
		})
		if got != want || !stopped {
			t.Fatalf("decision=%v stopped=%v", got, stopped)
		}
		previous, previousID = reply, eventID
	}
	ctx, cancel := context.WithCancel(t.Context())
	got := awaitToolApproval(ctx, service.ToolApproval{}, func(_ string, callback func(...interface{})) func() {
		reply = callback
		return func() {}
	}, func(name string, _ ...interface{}) {
		if name == "tool:approval" {
			cancel()
			reply(true)
		}
	})
	if got {
		t.Fatal("expired decision accepted")
	}
}

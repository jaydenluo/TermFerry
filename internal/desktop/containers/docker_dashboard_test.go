package containers

import (
	"context"
	"errors"
	"testing"
)

func TestContainerQueryCancellation(t *testing.T) {
	app := &Containers{ctx: context.Background}
	app.CancelContainerQuery("early")
	if _, err := app.QueryRemoteCollectorRequest("workspace", "", 0, "early"); !errors.Is(err, context.Canceled) {
		t.Fatalf("early cancellation = %v", err)
	}
	if _, ok := app.dockerQueries.Load("early"); ok {
		t.Fatal("cancelled request retained")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.dockerQueries.Store("running", &containerQuery{cancel: cancel})
	app.CancelContainerQuery("running")
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("running command was not cancelled")
	}
	app.dockerQueries.Delete("running")
}

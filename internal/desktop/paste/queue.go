package paste

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Every invocation snapshots the clipboard before joining the queue. Only
// empty lock files are shared; closing a process also releases its ticket.
func waitLock(ctx context.Context, f *os.File) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ok, err := tryLock(f); err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func enqueue(ctx context.Context, dir string) (*os.File, []os.DirEntry, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	gate, err := os.OpenFile(filepath.Join(dir, "gate"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, err
	}
	defer gate.Close()
	if err := waitLock(ctx, gate); err != nil {
		return nil, nil, err
	}
	earlier, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	ticket, err := os.CreateTemp(dir, "job-")
	if err != nil {
		return nil, nil, err
	}
	if err := waitLock(ctx, ticket); err != nil {
		release(ticket)
		return nil, nil, err
	}
	return ticket, earlier, nil
}

func release(file *os.File) {
	file.Close()
	_ = os.Remove(file.Name())
}

func queued(ctx context.Context, base string, run func() error) error {
	dir := filepath.Join(base, "paste-queue")
	ticket, earlier, err := enqueue(ctx, dir)
	if err != nil {
		return err
	}
	defer release(ticket)
	for _, entry := range earlier {
		if !strings.HasPrefix(entry.Name(), "job-") || !entry.Type().IsRegular() {
			continue
		}
		prev, err := os.OpenFile(filepath.Join(dir, entry.Name()), os.O_RDWR, 0)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := waitLock(ctx, prev); err != nil {
			prev.Close()
			return err
		}
		release(prev)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return run()
}

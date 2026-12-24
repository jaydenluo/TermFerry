package paste

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"termferry/internal/filesync"
)

//go:embed ui
var assets embed.FS

type Status struct {
	Progress                          filesync.PasteProgress
	Source, Destination, Phase, Error string
	Count                             int
	Conflict                          *filesync.PasteConflict
	Question                          int
	Paused, Retryable, AutoClose      bool
}

type Window struct {
	mu     sync.Mutex
	status Status
	base   string
	job    filesync.Paste
	open   func(string) error
	op     *filesync.Operation
	answer chan string
	choice string
	ready  chan struct{}
	done   chan struct{}
}

func (w *Window) Snapshot() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *Window) OpenDestination() error {
	return w.open(w.job.Directory)
}

func (w *Window) Pause(paused bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.op != nil && w.status.Conflict == nil && w.op.SetPaused(paused) {
		w.status.Paused = paused
	}
}

func (w *Window) Cancel() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.op != nil {
		w.status.Phase = "stopping"
		w.status.Paused = false
		w.status.Conflict = nil
		w.op.Stop()
	}
}

func (w *Window) Choose(id int, choice string, all bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status.Conflict == nil || w.status.Question != id {
		return
	}
	switch choice {
	case "replace", "skip", "newer":
		if all {
			w.choice = choice
		}
		w.status.Conflict = nil
		w.answer <- choice
	}
}

func (w *Window) decide(ctx context.Context, c filesync.PasteConflict) string {
	w.mu.Lock()
	for w.status.Paused {
		w.mu.Unlock()
		if filesync.Checkpoint(ctx) != nil {
			return "cancel"
		}
		w.mu.Lock()
	}
	if ctx.Err() != nil {
		w.mu.Unlock()
		return "cancel"
	}
	if w.choice != "" {
		defer w.mu.Unlock()
		return w.choice
	}
	w.status.Conflict = &c
	w.status.Question++
	ch := make(chan string, 1)
	w.answer = ch
	w.mu.Unlock()
	select {
	case w.ready <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return "cancel"
	case choice := <-ch:
		return choice
	}
}

func (w *Window) update(p filesync.PasteProgress) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status.Phase == "stopping" {
		return
	}
	if p.Scanning {
		w.status.Phase = "scanning"
	} else {
		w.status.Phase = "copying"
	}
	p.Errors = slices.Clone(p.Errors)
	w.status.Progress = p
}

func (w *Window) Retry() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status.Retryable {
		w.start()
	}
}

// start runs before the window is shown or with mu held on retry.
func (w *Window) start() {
	ctx, op := filesync.NewOperation(0)
	w.op = op
	w.done = make(chan struct{})
	w.status.Phase = "waiting"
	w.status.Retryable = false
	w.status.Error = ""
	w.status.Progress = filesync.PasteProgress{}
	w.choice = ""
	w.job.Decide = func(c filesync.PasteConflict) string { return w.decide(ctx, c) }
	w.job.Update = w.update
	go func() {
		err := queued(ctx, w.base, func() error { return w.job.Run(ctx) })
		op.Stop()
		w.mu.Lock()
		defer w.mu.Unlock()
		w.op = nil
		w.status.Conflict = nil
		w.status.Paused = false
		switch {
		case errors.Is(err, context.Canceled):
			w.status.Phase = "cancelled"
		case err != nil:
			w.status.Phase = "failed"
			w.status.Error = err.Error()
			w.status.Retryable = true
		default:
			w.status.Phase = "complete"
		}
		close(w.done)
	}()
}

func (w *Window) beforeClose(ctx context.Context) bool {
	w.mu.Lock()
	if w.op == nil {
		w.mu.Unlock()
		return false
	}
	done := w.done
	w.mu.Unlock()
	w.Cancel()
	go func() { <-done; runtime.Quit(ctx) }()
	return true
}

func Run(base, destination string, open func(string) error) error {
	paths, err := clipboardPaths()
	prefs := ReadPreferences(base)
	w := &Window{
		base: base, open: open, ready: make(chan struct{}, 1),
		job:    filesync.Paste{Paths: paths, Directory: destination, Verify: prefs.Verify},
		status: Status{Destination: destination, Count: len(paths), AutoClose: prefs.AutoClose},
	}
	if err != nil || len(paths) == 0 {
		w.status.Phase = "failed"
		w.status.Error = "请先复制文件或文件夹"
		if err != nil {
			w.status.Error = err.Error()
		}
	} else {
		w.status.Source = filepath.Base(paths[0])
		w.start()
		select {
		case <-w.done:
			if w.Snapshot().Phase == "complete" && prefs.AutoClose {
				return nil
			}
		case <-w.ready:
		case <-time.After(400 * time.Millisecond):
		}
	}
	ui, err := fs.Sub(assets, "ui")
	if err != nil {
		return err
	}
	err = wails.Run(&options.App{
		Title: "TermFerry", Width: 520, Height: 370, MinWidth: 460, MinHeight: 340,
		AssetServer: &assetserver.Options{Assets: ui},
		Bind:        []interface{}{w}, OnBeforeClose: w.beforeClose,
	})
	w.Cancel()
	if w.done != nil {
		<-w.done
	}
	return err
}

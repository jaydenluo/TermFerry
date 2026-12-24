package filesync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
)

// Route is scoped to one direction and one authenticated pair. Failing optional
// accelerators are retired for the run; explicit transport choices fail visibly.
type Route struct {
	from, to   RsyncEndpoint
	transport  string
	sameServer bool
	plan       *NetworkPlan
	once       sync.Once
	rsync      rsyncRunner
	close      func()
	setupErr   error
	disabled   atomic.Bool
	noTar      atomic.Bool
}

func NewRoute(from, to RsyncEndpoint, transport string, sameServer bool, p *NetworkPlan) *Route {
	return &Route{from: from, to: to, transport: transport, sameServer: sameServer, plan: p}
}
func (r *Route) Close() {
	if r.close != nil {
		r.close()
	}
}

func (r *Route) method(items []Change) string {
	if len(items) == 0 || items[0].Action != "copy" && items[0].Action != "replace" {
		return ""
	}
	switch r.transport {
	case "direct", "rsync":
		return r.transport
	case "auto":
		// A retry with a confirmed SFTP prefix must not restart via a different accelerator.
		if r.plan.Resume != nil {
			if _, exists := r.plan.Resume.parts.Load(items[0].Path); exists {
				return ""
			}
		}
		if r.from.Conn != nil && r.to.Conn != nil {
			if r.disabled.Load() {
				return ""
			}
			if r.sameServer {
				return "server"
			}
			return "direct"
		}
		c := items[0]
		if !r.disabled.Load() && c.Action == "replace" && c.Bytes >= 8<<20 {
			return "rsync"
		}
		if !r.noTar.Load() && c.Bytes <= 256<<10 {
			return "tar"
		}
	}
	return ""
}

// Keep batches small, single-direction and within one destination directory.
// Only the explicit selected changes are ever passed to tar or rsync.
func (r *Route) BatchSize(items []Change) int {
	mode := r.method(items)
	if mode == "" || mode == "server" {
		return 1
	}
	n := 1
	total := items[0].Bytes
	for n < len(items) && n < 64 && items[n].Direction == items[0].Direction &&
		path.Dir(items[n].Path) == path.Dir(items[0].Path) && r.method(items[n:n+1]) == mode && total+items[n].Bytes <= 128<<20 {
		total += items[n].Bytes
		n++
	}
	if mode == "tar" && n < 12 {
		return 1
	}
	return n
}

func privateStage(target Tree, dir string) error {
	if local, ok := target.(*LocalTree); ok {
		return local.root.Mkdir(filepath.FromSlash(dir), 0700)
	}
	if err := target.Mkdir(dir); err != nil {
		return err
	}
	if remote, ok := target.(RemoteTree); ok {
		if err := remote.Client.Chmod(path.Join(remote.Root, dir), 0700); err != nil {
			_ = target.Remove(dir)
			return err
		}
	}
	return nil
}

func (r *Route) fallback() string {
	if r.from.Conn != nil && r.to.Conn != nil {
		return "relay"
	}
	return "sftp"
}

func (r *Route) Prepare(ctx context.Context, source, target Tree, items []Change) ([]Change, func(), error) {
	noop := func() {}
	if len(items) == 0 {
		return nil, noop, nil
	}
	mode := r.method(items)
	if mode == "" || mode == "tar" && len(items) < 12 {
		if items[0].Action == "copy" || items[0].Action == "replace" {
			r.plan.OnMethod(r.fallback())
		}
		return items, noop, nil
	}
	if err := Checkpoint(ctx); err != nil {
		return nil, noop, err
	}
	if mode == "direct" || mode == "rsync" {
		r.once.Do(func() { r.rsync, r.close, r.setupErr = newRsyncRunner(ctx, r.from, r.to, mode == "direct") })
		if r.setupErr != nil {
			if r.transport != "auto" {
				return nil, noop, r.setupErr
			}
			r.disabled.Store(true)
			r.plan.OnMethod(r.fallback())
			return items, noop, nil
		}
	}
	dir := path.Join(path.Dir(items[0].Path), ".termferry-sync-"+uuid.NewString())
	staged := slices.Clone(items)
	names := make([]string, len(items))
	for i, c := range items {
		if !validSyncPath(c.Path) || c.Path == "." || path.Dir(c.Path) != path.Dir(items[0].Path) || !c.source.Mode.IsRegular() || !c.source.Exists {
			return nil, noop, errors.New("传输清单包含无效路径")
		}
		names[i] = path.Base(c.Path)
		staged[i].staged = path.Join(dir, names[i])
	}
	if err := checkBatch(ctx, source, target, staged); err != nil {
		return nil, noop, err
	}
	exists := slices.ContainsFunc(staged, func(c Change) bool { return c.target.Exists })
	if err := privateStage(target, dir); err != nil {
		if r.transport != "auto" {
			return nil, noop, err
		}
		r.plan.OnMethod(r.fallback())
		return items, noop, nil
	}
	cleanup := func() {
		// Successful commits have already moved every member out of the directory.
		if target.Remove(dir) == nil {
			return
		}
		for _, c := range staged {
			_ = target.Remove(c.staged)
		}
		_ = target.Remove(dir)
	}
	compressed := mode == "tar" && compressBatch(items, r.plan.RTT)
	if compressed {
		r.plan.OnMethod("gzip")
	} else {
		r.plan.OnMethod(mode)
	}
	var err error
	switch mode {
	case "server":
		src := shellQuote(path.Join(r.from.Root, items[0].Path))
		dst := shellQuote(path.Join(r.to.Root, staged[0].staged))
		err = runRemote(ctx, r.from.Conn, "cp -p "+src+" "+dst)
	case "tar":
		err = r.archive(ctx, source, target, staged, compressed)
	default:
		var progress io.Writer
		counter := rsyncProgress{limit: items[0].Bytes, report: r.plan.OnStage}
		if len(items) == 1 && items[0].Bytes >= 8<<20 && counter.report != nil {
			progress = &counter
		}
		err = r.rsync(ctx, items[0].Path, staged[0].staged, exists, names, progress)
		if err != nil && counter.credited > 0 {
			counter.report(-counter.credited)
		} else {
			staged[0].credited = counter.credited
		}
	}
	if err != nil {
		cleanup()
		if r.transport != "auto" || ctx.Err() != nil {
			return nil, noop, err
		}
		if mode == "tar" {
			r.noTar.Store(true)
		} else {
			r.disabled.Store(true)
		}
		r.plan.OnMethod(r.fallback())
		return items, noop, nil
	}
	return staged, cleanup, nil
}

func (r *Route) NeedsStage(items []Change) bool {
	mode := r.method(items)
	return mode != "" && (mode != "tar" || len(items) >= 12)
}

func (r *Route) ReportStream(item Change) {
	if item.Action == "copy" || item.Action == "replace" {
		r.plan.OnMethod(r.fallback())
	}
}

// Check members in parallel to avoid serial SFTP round trips on high latency
// connections. Apply rechecks each snapshot immediately before committing it.
func checkBatch(ctx context.Context, source, target Tree, items []Change) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	workers := min(6, len(items))
	for i := range workers {
		wg.Go(func() {
			for j := i; j < len(items); j += workers {
				if err := Checkpoint(ctx); err != nil {
					return
				}
				c := &items[j]
				src, err := checkedPath(source, c.Path, false)
				if err == nil && src != c.source {
					err = errors.New("预览后文件已变更，请重新比较")
				}
				if err == nil {
					var dst stamp
					dst, err = checkedPath(target, c.Path, true)
					if err == nil && ((!c.upload && dst != c.target) || dst.Exists && !dst.Mode.IsRegular()) {
						err = errors.New("预览后目标文件已变更，请重新比较")
					}
					c.target = dst
				}
				if err != nil {
					cancel(fmt.Errorf("%s: %w", c.Path, err))
					return
				}
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

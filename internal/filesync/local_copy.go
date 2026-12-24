package filesync

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

type medium uint8

const (
	unknownDisk medium = iota
	rotatingDisk
	solidState
)

// A volume can share its physical device with other volumes.
type diskInfo struct {
	volume, device string
	kind           medium
}

const (
	largeFile = 128 << 20
	copyBlock = 8 << 20
)

type localCopyPlan struct {
	workers, lanes int
	clone          bool
}

type localPlanKey struct{}

// WithLocalCopy selects a bounded per-run plan from the selected changes only.
func WithLocalCopy(ctx context.Context, left, right string, changes []Change) (context.Context, int) {
	var count, large int
	for _, change := range changes {
		if change.Action == "delete" {
			continue
		}
		count++
		if change.Bytes >= largeFile {
			large++
		}
	}
	var a, b diskInfo
	if count > 2 || large > 0 {
		a, b = inspectDisks(ctx, left, right, count)
	}
	plan := chooseLocalCopy(a, b, count, large)
	return context.WithValue(ctx, localPlanKey{}, plan), plan.workers
}

func chooseLocalCopy(a, b diskInfo, count, large int) localCopyPlan {
	sameVolume := a.volume != "" && a.volume == b.volume
	separate := !sameVolume && a.device != "" && b.device != "" && a.device != b.device
	// The OS clone operation checks the actual files, including nested mounts.
	p := localCopyPlan{workers: 4, lanes: 1, clone: sameVolume || a.volume == "" || b.volume == ""}
	switch {
	case a.kind == rotatingDisk || b.kind == rotatingDisk:
		p.workers = 1
		if separate && large == 0 {
			p.workers = 2
		}
	case a.kind == solidState && b.kind == solidState:
		p.workers = 8
		if separate {
			p.workers = 12
		}
		if large > 0 {
			p.workers = 2
			if separate {
				p.workers = 4
			}
			if large == 1 {
				p.lanes = 2
			}
		}
	case large > 0:
		p.workers = 2
	}
	p.workers = min(p.workers, max(1, count))
	return p
}

var smallBuffers = sync.Pool{New: func() any { return new([64 << 10]byte) }}
var largeBuffers = sync.Pool{New: func() any { return new([1 << 20]byte) }}

// Use bounded ranges so *os.File.WriteTo cannot bypass the selected buffer.
// A short read must fail even when another lane has already extended the file.
func copyLocalData(ctx context.Context, input, output *os.File, size int64, lanes int, report func(int64)) error {
	if size == 0 {
		return nil
	}
	copyLane := func(ctx context.Context, lane int) error {
		var buf []byte
		if size <= 64<<10 {
			b := smallBuffers.Get().(*[64 << 10]byte)
			defer smallBuffers.Put(b)
			buf = b[:]
		} else {
			b := largeBuffers.Get().(*[1 << 20]byte)
			defer largeBuffers.Put(b)
			buf = b[:]
		}
		for off := int64(lane * copyBlock); off < size; off += int64(lanes * copyBlock) {
			if err := Checkpoint(ctx); err != nil {
				return err
			}
			length := min(int64(copyBlock), size-off)
			reader := io.NewSectionReader(input, off, length)
			writer := progressWriter{ctx, io.NewOffsetWriter(output, off), report}
			n, err := io.CopyBuffer(writer, reader, buf)
			if err != nil {
				return err
			}
			if n != length {
				return io.ErrUnexpectedEOF
			}
		}
		return nil
	}
	if lanes <= 1 {
		return copyLane(ctx, 0)
	}
	// Keep the existing per-file progress callback serial.
	var mu sync.Mutex
	callback := report
	report = func(n int64) { mu.Lock(); defer mu.Unlock(); callback(n) }
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for lane := range lanes {
		wg.Go(func() {
			if err := copyLane(ctx, lane); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

func streamLocal(ctx context.Context, input *os.File, target *LocalTree, temp string, src stamp, report func(int64), p localCopyPlan) (err error) {
	if err = Checkpoint(ctx); err != nil {
		return err
	}
	// macOS clones into a new directory entry. Linux clones into an open file.
	clone := p.clone && src.Size >= 64<<10
	cloned := clone && cloneToPath(input, target, temp)
	if !cloned {
		output, createErr := target.root.OpenFile(filepath.FromSlash(temp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, src.Mode.Perm())
		if createErr != nil {
			return createErr
		}
		cloned = clone && cloneToFile(input, output)
		if !cloned {
			lanes := 1
			if src.Size >= largeFile {
				lanes = max(1, p.lanes)
			}
			err = copyLocalData(ctx, input, output, src.Size, lanes, report)
		}
		err = errors.Join(err, output.Close())
	}
	if err == nil && cloned {
		info, statErr := target.Lstat(temp)
		if statErr != nil {
			err = statErr
		} else if !info.Mode().IsRegular() || info.Size() != src.Size {
			err = errors.New("传输后的文件类型或大小与预览不一致")
		} else {
			report(src.Size)
		}
	}
	if err != nil {
		_ = target.Remove(temp)
	}
	return err
}

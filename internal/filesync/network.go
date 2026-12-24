package filesync

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"
)

// ResumeSet belongs to a retry chain, never to a filename shared across tasks.
// Only a fully acknowledged prefix is reusable, even if later writes succeeded.
type ResumeSet struct{ parts sync.Map }
type partial struct {
	temp   string
	offset int64
	source stamp
	roots  [4]string
}
type NetworkPlan struct {
	RTT      time.Duration
	Roots    [4]string
	Resume   *ResumeSet
	OnStage  func(int64)
	OnResume func(int64)
	OnMethod func(string)
}
type networkKey struct{}

func WithNetwork(ctx context.Context, p *NetworkPlan) context.Context {
	return context.WithValue(ctx, networkKey{}, p)
}

func NetworkWorkers(changes []Change, rtt time.Duration) int {
	var files, big int
	for _, c := range changes {
		if c.Action == "delete" {
			continue
		}
		files++
		if c.Bytes >= 8<<20 {
			big++
		}
	}
	workers := 4
	if big > 0 {
		workers = 2
	} else if rtt >= 60*time.Millisecond {
		workers = 10
	} else if rtt >= 15*time.Millisecond {
		workers = 6
	}
	return min(workers, max(files, 1))
}

const packetSize = 32 << 10
const checkpointSize = 8 << 20

type requestWindow struct {
	size int
	rate float64
}

func initialWindow(rtt time.Duration) int {
	switch {
	case rtt >= 80*time.Millisecond:
		return 128
	case rtt >= 25*time.Millisecond:
		return 64
	default:
		return 32
	}
}
func (w *requestWindow) sample(elapsed time.Duration) {
	if elapsed <= 0 {
		return
	}
	rate := checkpointSize / elapsed.Seconds()
	switch {
	case w.rate == 0 || rate > w.rate*1.05:
		w.size = min(192, w.size+w.size/2)
	case rate < w.rate*0.75:
		w.size = max(8, w.size/2)
	}
	w.rate = rate
}

var packetPool = sync.Pool{New: func() any { return new([packetSize]byte) }}

// Each slot owns one packet across read and write. Slow destinations exert
// backpressure directly, including server-to-server transfers through the app.
func pipeRange(ctx context.Context, in io.ReaderAt, out io.WriterAt, start, end int64, slots int, report func(int64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	var progress sync.Mutex
	stride := int64(slots * packetSize)
	for i := 0; i < slots && start+int64(i*packetSize) < end; i++ {
		wg.Go(func() {
			buf := packetPool.Get().(*[packetSize]byte)
			defer packetPool.Put(buf)
			for off := start + int64(i*packetSize); off < end; off += stride {
				if err := Checkpoint(ctx); err != nil {
					return
				}
				block := buf[:min(int64(packetSize), end-off)]
				n, err := in.ReadAt(block, off)
				if n != len(block) || (err != nil && err != io.EOF) {
					if err == nil || err == io.EOF {
						err = io.ErrUnexpectedEOF
					}
					cancel(err)
					return
				}
				if ctx.Err() != nil {
					return
				}
				n, err = out.WriteAt(block, off)
				if n != len(block) && err == nil {
					err = io.ErrShortWrite
				}
				if err != nil {
					cancel(err)
					return
				}
				progress.Lock()
				report(int64(n))
				progress.Unlock()
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

type randomOutput interface {
	io.WriterAt
	io.Closer
}

func reopenPartial(tree Tree, name string, offset, size int64) (randomOutput, error) {
	info, err := checkedPath(tree, name, false)
	if err != nil || !info.Exists || !info.Mode.IsRegular() || info.Size < offset || info.Size > size {
		return nil, os.ErrInvalid
	}
	switch t := tree.(type) {
	case *LocalTree:
		before, err := t.Lstat(name)
		if err != nil || !before.Mode().IsRegular() {
			return nil, os.ErrInvalid
		}
		f, err := t.root.OpenFile(filepath.FromSlash(name), os.O_WRONLY, 0)
		if err != nil {
			return nil, err
		}
		actual, err := f.Stat()
		if err != nil || !os.SameFile(before, actual) {
			f.Close()
			return nil, os.ErrInvalid
		}
		return f, nil
	case RemoteTree:
		return t.Client.OpenFile(path.Join(t.Root, name), os.O_WRONLY)
	}
	return nil, os.ErrInvalid
}

func (p *NetworkPlan) stream(ctx context.Context, source, target Tree, name, temp string, src stamp, report func(int64)) (string, error) {
	input, err := source.Open(name)
	if err != nil {
		return "", err
	}
	defer input.Close()
	in, ok := input.(io.ReaderAt)
	if !ok {
		return "", os.ErrInvalid
	}
	var out randomOutput
	var offset int64
	if p.Resume != nil {
		if saved, ok := p.Resume.parts.LoadAndDelete(name); ok {
			part := saved.(partial)
			if part.roots == p.Roots && part.source == src && part.offset < src.Size && path.Dir(part.temp) == path.Dir(name) && isSyncTemporary(path.Base(part.temp)) {
				if f, e := reopenPartial(target, part.temp, part.offset, src.Size); e == nil {
					temp, out, offset = part.temp, f, part.offset
					if p.OnResume != nil {
						p.OnResume(offset)
					}
					report(offset)
				}
			}
		}
	}
	resumed := offset > 0
	if out == nil {
		f, err := target.Create(temp, src.Mode.Perm())
		if err != nil {
			return "", err
		}
		var ok bool
		out, ok = f.(randomOutput)
		if !ok {
			f.Close()
			target.Remove(temp)
			return "", os.ErrInvalid
		}
	}
	window := requestWindow{size: initialWindow(p.RTT)}
	for offset < src.Size {
		started := time.Now()
		end := min(offset+checkpointSize, src.Size)
		err = pipeRange(ctx, in, out, offset, end, window.size, report)
		if err != nil {
			break
		}
		window.sample(time.Since(started))
		offset = end
	}
	err = errors.Join(err, out.Close())
	if err != nil && ctx.Err() == nil && p.Resume != nil && offset > 0 && offset < src.Size {
		p.Resume.parts.Store(name, partial{temp, offset, src, p.Roots})
		return "", err
	}
	if err == nil && resumed {
		// Never commit a resumed file based only on timestamp and length.
		var expected, actual string
		expected, err = checkedDigest(ctx, source, name, src)
		if err == nil {
			actual, err = digestFile(ctx, target, temp, src.Size)
		}
		if err == nil && actual != expected {
			err = errors.New("断点续传校验失败，请重试完整传输")
		}
	}
	if err != nil {
		_ = target.Remove(temp)
		return "", err
	}
	return temp, nil
}

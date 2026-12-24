package filesync

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"
)

func compressBatch(items []Change, rtt time.Duration) bool {
	if rtt < 10*time.Millisecond {
		return false
	}
	var text, total int64
	for _, item := range items {
		total += item.Bytes
		switch strings.ToLower(path.Ext(item.Path)) {
		case ".log", ".txt", ".sql", ".xml", ".csv", ".json", ".yaml", ".yml", ".html", ".js", ".css", ".ts", ".go", ".py", ".md", ".conf", ".svg":
			text += item.Bytes
		}
	}
	return total > 0 && text > total/2
}

func writeArchive(ctx context.Context, w io.Writer, source Tree, items []Change, compress bool) error {
	var z *gzip.Writer
	if compress {
		z, _ = gzip.NewWriterLevel(w, gzip.BestSpeed)
		w = z
	}
	tw := tar.NewWriter(w)
	for _, item := range items {
		if err := Checkpoint(ctx); err != nil {
			return err
		}
		f, err := source.Open(item.Path)
		if err != nil {
			return err
		}
		err = tw.WriteHeader(&tar.Header{Name: path.Base(item.Path), Size: item.Bytes, Mode: int64(item.source.Mode.Perm()), Typeflag: tar.TypeReg})
		if err == nil {
			_, err = io.CopyN(tw, f, item.Bytes)
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if z != nil {
		return z.Close()
	}
	return nil
}

// Never extract arbitrary archive paths. Only the expected ordinary files can
// be written, in the supplied order, into the private staging directory.
func readArchive(ctx context.Context, r io.Reader, target Tree, items []Change, compressed bool) error {
	var raw *bufio.Reader
	if compressed {
		raw = bufio.NewReader(r)
		z, err := gzip.NewReader(raw)
		if err != nil {
			return err
		}
		// BSD tar pads the compressed stream to its record size with zeros.
		z.Multistream(false)
		defer z.Close()
		r = z
	}
	tr := tar.NewReader(r)
	for _, item := range items {
		if err := Checkpoint(ctx); err != nil {
			return err
		}
		h, err := tr.Next()
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || strings.TrimPrefix(h.Name, "./") != path.Base(item.Path) || h.Size != item.Bytes {
			return errors.New("打包传输清单与预览不一致")
		}
		out, err := target.Create(item.staged, item.source.Mode.Perm())
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, tr, item.Bytes)
		if err = errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
	if _, err := tr.Next(); err != io.EOF {
		return errors.New("打包传输包含未选择的文件")
	}
	// Drain tar's final record and check the gzip trailer, with a padding bound.
	if raw != nil {
		r = io.MultiReader(r, raw)
	}
	tail, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return err
	}
	if len(tail) == 1<<20 || len(bytes.Trim(tail, "\x00")) != 0 {
		return errors.New("打包传输尾部无效")
	}
	return nil
}

func (r *Route) archive(ctx context.Context, source, target Tree, items []Change, compressed bool) error {
	upload := r.to.Conn != nil
	conn := r.from.Conn
	if upload {
		conn = r.to.Conn
	}
	s, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { _ = s.Close() })
	defer stop()
	flags := "f"
	if compressed {
		flags = "zf"
	}
	if upload {
		w, err := s.StdinPipe()
		if err != nil {
			return err
		}
		dir := path.Join(r.to.Root, path.Dir(items[0].staged))
		if err = s.Start("cd " + shellQuote(dir) + " && tar -x" + flags + " -"); err != nil {
			return err
		}
		if err = writeArchive(ctx, w, source, items, compressed); err != nil {
			return err
		}
		if err = w.Close(); err != nil {
			return err
		}
	} else {
		reader, err := s.StdoutPipe()
		if err != nil {
			return err
		}
		names := make([]string, 0, len(items))
		for _, c := range items {
			names = append(names, "./"+path.Base(c.Path))
		}
		dir := path.Join(r.from.Root, path.Dir(items[0].Path))
		if err = s.Start("cd " + shellQuote(dir) + " && COPYFILE_DISABLE=1 tar -c" + flags + " - " + shellWords(names)); err != nil {
			return err
		}
		if err = readArchive(ctx, reader, target, items, compressed); err != nil {
			return err
		}
	}
	return s.Wait()
}

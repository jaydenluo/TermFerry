package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
)

type DorisShard struct {
	First      int    `json:"first"`
	Last       int    `json:"last"`
	Bytes      int    `json:"bytes"`
	Digest     string `json:"digest"`
	Label      string `json:"label"`
	State      string `json:"state"`
	Status     string `json:"status"`
	TotalRows  int64  `json:"totalRows"`
	LoadedRows int64  `json:"loadedRows"`
	Filtered   int64  `json:"filtered"`
	Unselected int64  `json:"unselected"`
}

// Keep the exact bytes approved for this request off heap. A restart stages
// the source again and must match the persisted manifest before any PUT.
type dorisSnapshot struct {
	file    *os.File
	offsets []int64
	parts   []DorisShard
	plan    *dorisPlan
}

func (s *dorisSnapshot) close() {
	s.file.Close()
	os.Remove(s.file.Name())
}

func (s *dorisSnapshot) payload(i int) ([]byte, error) {
	p := s.parts[i]
	data := make([]byte, p.Bytes)
	if _, err := s.file.ReadAt(data, s.offsets[i]); err != nil {
		return nil, err
	}
	if dorisDigest(data) != p.Digest {
		return nil, fmt.Errorf("Doris 分片 %d 摘要不匹配", i+1)
	}
	return data, nil
}

func stageDorisRows(ctx context.Context, meta DorisTable, in DorisStreamLoadInput) (*dorisSnapshot, error) {
	if err := validateDorisLoadColumns(meta, in.Columns); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp("", "termferry-doris-*")
	if err != nil {
		return nil, err
	}
	s := &dorisSnapshot{file: file}
	// Unlink immediately where supported so even a crash leaves no data file.
	_ = os.Remove(file.Name())
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	var check func(map[string]any) error
	if in.transfer != nil {
		s.plan, err = newDorisPlan(meta, nil)
		if err != nil {
			return nil, err
		}
		cols := map[string]DorisColumn{}
		for _, c := range meta.Columns {
			cols[c.Name] = c
		}
		check, err = dorisPartitionCheck(meta, cols)
		if err != nil {
			return nil, err
		}
	}
	// Transfer plans already track normalized keys across all shards.
	var keys map[string]bool
	if s.plan == nil && meta.Model == "unique" {
		keys = map[string]bool{}
	}
	var buf bytes.Buffer
	first, count := 1, 0
	var offset int64
	flush := func() error {
		buf.WriteByte(']')
		if _, err := file.Write(buf.Bytes()); err != nil {
			return err
		}
		s.parts = append(s.parts, DorisShard{First: first, Last: count, Bytes: buf.Len(), Digest: dorisDigest(buf.Bytes()), State: "NEW"})
		s.offsets = append(s.offsets, offset)
		offset += int64(buf.Len())
		buf.Reset()
		first = count + 1
		return nil
	}
	visit := func(row map[string]any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, err := encodeDorisRow(meta, in.Columns, row, keys, count+1)
		if err != nil {
			return err
		}
		if len(entry)+2 > dorisMaxBatchBytes {
			return fmt.Errorf("Doris 第 %d 行单行 JSON 超过 16 MiB，整批未写入", count+1)
		}
		if p := s.plan; p != nil {
			normalized, err := p.normalize(row)
			if err == nil {
				err = check(normalized)
			}
			if err != nil {
				return fmt.Errorf("第 %d 行 %w", count+1, err)
			}
			k, values := p.key(normalized)
			if _, found := p.keys[k]; found && meta.Model == "unique" {
				return fmt.Errorf("第 %d 行 Unique Key 重复，请按目标类型去重", count+1)
			}
			p.keys[k] = values
		}
		if count-first+1 == 50000 || buf.Len()+len(entry)+2 > dorisMaxBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		if buf.Len() == 0 {
			buf.WriteByte('[')
		} else {
			buf.WriteByte(',')
		}
		buf.Write(entry)
		count++
		return nil
	}
	if in.scan != nil {
		err = in.scan(visit)
	} else {
		for _, row := range in.Rows {
			if err = visit(row); err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, fmt.Errorf("Doris 导入至少需要 1 行")
	}
	if err = flush(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *dorisSnapshot) walk(ctx context.Context, from int, visit func(map[string]any) error) error {
	for i := from; i < len(s.parts); i++ {
		data, err := s.payload(i)
		if err != nil {
			return err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if _, err := dec.Token(); err != nil {
			return err
		}
		for dec.More() {
			if err := ctx.Err(); err != nil {
				return err
			}
			var row map[string]any
			if err := dec.Decode(&row); err != nil {
				return err
			}
			if err := visit(row); err != nil {
				return err
			}
		}
	}
	return nil
}

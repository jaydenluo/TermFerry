package service

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

type databaseTransferReader struct {
	ctx context.Context
	io.Reader
}

func (r databaseTransferReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func databaseTransferText(ctx context.Context, source io.Reader, encoding string) (*bufio.Reader, error) {
	var reader io.Reader = databaseTransferReader{ctx, source}
	switch encoding {
	case "", "utf8":
	case "gb18030":
		reader = transform.NewReader(reader, simplifiedchinese.GB18030.NewDecoder())
	case "utf16le":
		reader = transform.NewReader(reader, unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder())
	case "utf16be":
		reader = transform.NewReader(reader, unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder())
	default:
		return nil, errors.New("不支持的文件编码")
	}
	buf := bufio.NewReader(reader)
	if prefix, _ := buf.Peek(3); string(prefix) == "\ufeff" {
		_, _ = buf.Discard(3)
	}
	return buf, nil
}

type databaseImportSource struct {
	names []string
	next  func() ([]*string, error)
	close func()
}

func openDatabaseImportSource(ctx context.Context, file *os.File, input DatabaseImportInput) (databaseImportSource, error) {
	source := databaseImportSource{close: func() {}}
	if input.Format == "xlsx" {
		info, err := file.Stat()
		if err != nil {
			return source, err
		}
		next, part, err := openDatabaseXLSX(file, info.Size())
		if err != nil {
			return source, err
		}
		source.next = next
		source.close = func() { _ = part.Close() }
	} else {
		reader, err := databaseTransferText(ctx, file, input.Encoding)
		if err != nil {
			return source, err
		}
		switch input.Format {
		case "csv":
			parser := csv.NewReader(reader)
			source.next = func() ([]*string, error) {
				record, err := parser.Read()
				if err != nil {
					return nil, err
				}
				row := make([]*string, len(record))
				for i, value := range record {
					if !utf8.ValidString(value) {
						return nil, errors.New("文件包含无效的 UTF-8 字符")
					}
					row[i] = decodeDatabaseCSVCell(value)
				}
				return row, nil
			}
		case "json":
			return openDatabaseJSON(reader)
		default:
			return source, errors.New("不支持的导入格式")
		}
	}
	first, err := source.next()
	if err != nil {
		source.close()
		return source, err
	}
	source.names = make([]string, len(first))
	for i, value := range first {
		if input.Header && value != nil {
			source.names[i] = *value
		} else {
			source.names[i] = "Column " + strconv.Itoa(i+1)
		}
	}
	if !input.Header {
		next := source.next
		source.next = func() ([]*string, error) {
			if first == nil {
				return next()
			}
			row := first
			first = nil
			return row, nil
		}
	}
	return source, nil
}

func openDatabaseJSON(reader io.Reader) (databaseImportSource, error) {
	source := databaseImportSource{close: func() {}}
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return source, errors.New("JSON 文件应为对象数组")
	}
	if !decoder.More() {
		return source, errors.New("JSON 文件没有数据行")
	}
	var first map[string]any
	if err := decoder.Decode(&first); err != nil || first == nil {
		return source, errors.New("JSON 第 1 行应为对象")
	}
	for name := range first {
		source.names = append(source.names, name)
	}
	slices.Sort(source.names)
	names := source.names
	source.next = func() ([]*string, error) {
		record := first
		first = nil
		if record == nil {
			if !decoder.More() {
				if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
					return nil, errors.New("JSON 数组没有正确结束")
				}
				if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
					return nil, errors.New("JSON 数组后还有数据")
				}
				return nil, io.EOF
			}
			if err := decoder.Decode(&record); err != nil {
				return nil, err
			}
		}
		if record == nil {
			return nil, errors.New("JSON 数据行应为对象")
		}
		for key := range record {
			if _, exists := slices.BinarySearch(names, key); !exists {
				return nil, fmt.Errorf("JSON 字段 %q 缺少首行定义", key)
			}
		}
		row := make([]*string, len(names))
		for i, name := range names {
			switch value := record[name].(type) {
			case nil:
			case string:
				row[i] = &value
			case json.Number:
				text := value.String()
				row[i] = &text
			case bool:
				text := strconv.FormatBool(value)
				row[i] = &text
			default:
				return nil, fmt.Errorf("JSON 字段 %q 应为标量或 NULL", name)
			}
		}
		return row, nil
	}
	return source, nil
}

type databaseSQLImportReader struct {
	reader      *bufio.Reader
	engine      string
	mysqlMode   string
	pgBackslash bool
	lines       int
}

func (r *databaseSQLImportReader) next() (string, int, error) {
	var statement strings.Builder
	for {
		part, err := r.reader.ReadSlice(';')
		if statement.Len()+len(part) > 8<<20 {
			return "", r.lines + 1, errors.New("单条 SQL 超过 8 MiB")
		}
		statement.Write(part)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return "", r.lines + 1, err
		}
		source := statement.String()
		spans := splitDatabaseSQL(source, r.engine, r.mysqlMode, r.pgBackslash)
		if len(spans) > 0 && (spans[0].end < len(source) || errors.Is(err, io.EOF)) {
			span := spans[0]
			line := r.lines + strings.Count(source[:span.first], "\n") + 1
			r.lines += strings.Count(source, "\n")
			return source[span.first:span.end], line, nil
		}
		if errors.Is(err, io.EOF) {
			return "", r.lines + 1, io.EOF
		}
		if len(spans) == 0 && strings.TrimSpace(strings.TrimSuffix(source, ";")) == "" {
			r.lines += strings.Count(source, "\n")
			statement.Reset()
		}
	}
}

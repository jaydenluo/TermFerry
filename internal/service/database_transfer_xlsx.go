package service

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

const xlsxMain = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
const xlsxOfficeRel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
const xlsxPackageRel = "http://schemas.openxmlformats.org/package/2006/relationships"

func databaseXLSXWriter(names []string, out io.Writer) (func([]*string) error, func() error, error) {
	if len(names) > 16384 {
		return nil, nil, errors.New("Excel 最多支持 16384 列")
	}
	book := zip.NewWriter(out)
	files := []struct{ name, data string }{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`},
		{"_rels/.rels", `<Relationships xmlns="` + xlsxPackageRel + `"><Relationship Id="rId1" Type="` + xlsxOfficeRel + `/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", `<workbook xmlns="` + xlsxMain + `" xmlns:r="` + xlsxOfficeRel + `"><sheets><sheet name="Data" sheetId="1" r:id="rId1"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", `<Relationships xmlns="` + xlsxPackageRel + `"><Relationship Id="rId1" Type="` + xlsxOfficeRel + `/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`},
	}
	for _, file := range files {
		part, err := book.Create(file.name)
		if err != nil {
			return nil, nil, err
		}
		if _, err = io.WriteString(part, file.data); err != nil {
			return nil, nil, err
		}
	}
	sheet, err := book.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		return nil, nil, err
	}
	if _, err := io.WriteString(sheet, `<worksheet xmlns="`+xlsxMain+`"><sheetData>`); err != nil {
		return nil, nil, err
	}
	rowNumber := 0
	write := func(row []*string) error {
		rowNumber++
		if rowNumber > 1048576 {
			return errors.New("Excel 单工作表最多支持 1048576 行，含表头")
		}
		var line strings.Builder
		fmt.Fprintf(&line, "<row r=\"%d\">", rowNumber)
		for i, value := range row {
			if value == nil {
				continue
			}
			if len(utf16.Encode([]rune(*value))) > 32767 {
				return fmt.Errorf("Excel 单元格超过 32767 字符，列 %s", names[i])
			}
			fmt.Fprintf(&line, `<c r="%s%d" t="inlineStr"><is><t xml:space="preserve">`, xlsxColumnName(i), rowNumber)
			if err := xml.EscapeText(&line, []byte(encodeXLSXText(*value))); err != nil {
				return err
			}
			line.WriteString("</t></is></c>")
		}
		line.WriteString("</row>")
		_, err := io.WriteString(sheet, line.String())
		return err
	}
	header := make([]*string, len(names))
	for i := range names {
		header[i] = &names[i]
	}
	return write, func() error {
		_, err := io.WriteString(sheet, "</sheetData></worksheet>")
		if err != nil {
			return err
		}
		return book.Close()
	}, write(header)
}

var xlsxEscape = regexp.MustCompile(`_x[0-9a-fA-F]{4}_`)

func encodeXLSXText(s string) string {
	s = xlsxEscape.ReplaceAllStringFunc(s, func(seq string) string { return "_x005F_" + seq[1:] })
	var encoded strings.Builder
	for _, r := range s {
		if r < 32 && r != '\n' && r != '\t' || r == 0xfffe || r == 0xffff {
			fmt.Fprintf(&encoded, "_x%04X_", r)
		} else {
			encoded.WriteRune(r)
		}
	}
	return encoded.String()
}

func decodeXLSXText(s string) string {
	return xlsxEscape.ReplaceAllStringFunc(s, func(seq string) string {
		value, _ := strconv.ParseUint(seq[2:6], 16, 16)
		return string(rune(value))
	})
}

func xlsxColumnName(index int) string {
	var column [3]byte
	pos := len(column)
	for index++; index > 0; index = (index - 1) / 26 {
		pos--
		column[pos] = byte((index-1)%26) + 'A'
	}
	return string(column[pos:])
}

func xlsxColumnIndex(ref string) int {
	n := 0
	for _, c := range ref {
		if c < 'A' || c > 'Z' {
			break
		}
		n = n*26 + int(c-'A') + 1
		if n > 16384 {
			return -1
		}
	}
	return n - 1
}

type xlsxText struct {
	Text string `xml:"t"`
	Runs []struct {
		Text string `xml:"t"`
	} `xml:"r"`
}

func (s xlsxText) String() string {
	var text strings.Builder
	text.WriteString(s.Text)
	for _, run := range s.Runs {
		text.WriteString(run.Text)
	}
	return decodeXLSXText(text.String())
}

func openDatabaseXLSX(file io.ReaderAt, size int64) (func() ([]*string, error), io.Closer, error) {
	book, err := zip.NewReader(file, size)
	if err != nil {
		return nil, nil, err
	}
	var workbook struct {
		Sheets []struct {
			ID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := readXLSXPart(book, "xl/workbook.xml", &workbook); err != nil {
		return nil, nil, err
	}
	var relationships struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Type   string `xml:"Type,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := readXLSXPart(book, "xl/_rels/workbook.xml.rels", &relationships); err != nil {
		return nil, nil, err
	}
	var sheet string
	var shared []string
	for _, rel := range relationships.Items {
		target := path.Clean(path.Join("xl", rel.Target))
		if strings.HasPrefix(rel.Target, "/") {
			target = strings.TrimPrefix(path.Clean(rel.Target), "/")
		}
		if len(workbook.Sheets) > 0 && rel.ID == workbook.Sheets[0].ID && strings.HasSuffix(rel.Type, "/worksheet") {
			sheet = target
		}
		if strings.HasSuffix(rel.Type, "/sharedStrings") {
			if err := readXLSXStrings(book, target, &shared); err != nil {
				return nil, nil, err
			}
		}
	}
	part, err := book.Open(sheet)
	if err != nil {
		return nil, nil, fmt.Errorf("无法打开 Excel 的首个工作表: %w", err)
	}
	decoder := xml.NewDecoder(part)
	next := func() ([]*string, error) {
		for {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			start, ok := token.(xml.StartElement)
			if !ok || start.Name.Local != "row" {
				continue
			}
			return readXLSXRow(decoder, &start, shared)
		}
	}
	return next, part, nil
}

func readXLSXPart(book *zip.Reader, name string, output any) error {
	part, err := book.Open(name)
	if err != nil {
		return err
	}
	defer part.Close()
	return xml.NewDecoder(io.LimitReader(part, 4<<20)).Decode(output)
}

func readXLSXStrings(book *zip.Reader, name string, shared *[]string) error {
	part, err := book.Open(name)
	if err != nil {
		return err
	}
	defer part.Close()
	limited := &io.LimitedReader{R: part, N: 128 << 20}
	decoder := xml.NewDecoder(limited)
	for {
		token, err := decoder.Token()
		if limited.N <= 0 {
			return errors.New("Excel 共享字符串表超过 128 MiB")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if start, ok := token.(xml.StartElement); ok && start.Name.Local == "si" {
			var item xlsxText
			if err := decoder.DecodeElement(&item, &start); err != nil {
				return err
			}
			*shared = append(*shared, item.String())
		}
	}
}

func readXLSXRow(decoder *xml.Decoder, start *xml.StartElement, shared []string) ([]*string, error) {
	var row struct {
		Cells []struct {
			Ref    string   `xml:"r,attr"`
			Kind   string   `xml:"t,attr"`
			Value  *string  `xml:"v"`
			Inline xlsxText `xml:"is"`
		} `xml:"c"`
	}
	if err := decoder.DecodeElement(&row, start); err != nil {
		return nil, err
	}
	values := make([]*string, 0, len(row.Cells))
	for _, cell := range row.Cells {
		index := len(values)
		if cell.Ref != "" {
			index = xlsxColumnIndex(cell.Ref)
		}
		if index < len(values) || index >= 16384 {
			return nil, fmt.Errorf("Excel 单元格地址无效 %q", cell.Ref)
		}
		values = append(values, make([]*string, index-len(values)+1)...)
		switch cell.Kind {
		case "inlineStr":
			value := cell.Inline.String()
			values[index] = &value
		case "s":
			if cell.Value == nil {
				continue
			}
			id, err := strconv.Atoi(*cell.Value)
			if err != nil || id < 0 || id >= len(shared) {
				return nil, fmt.Errorf("Excel 共享字符串索引无效 %q", *cell.Value)
			}
			values[index] = &shared[id]
		case "e":
			return nil, fmt.Errorf("Excel 单元格 %s 包含错误", cell.Ref)
		default:
			values[index] = cell.Value
		}
	}
	return values, nil
}

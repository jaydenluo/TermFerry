package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type crossType struct {
	ddl        string
	conversion string
	bits       int
	unsigned   bool
	precision  int
	scale      int
}

func databaseCrossType(engine string, column DatabaseColumn, meta databaseCompareColumnMeta) (crossType, error) {
	name := strings.ToLower(column.Type)
	length, scale := databaseCrossTypeSize(name)
	if engine == DatabaseMySQL {
		switch meta.dataType {
		case "tinyint", "smallint", "mediumint", "int", "bigint":
			bits := map[string]int{"tinyint": 8, "smallint": 16, "mediumint": 24, "int": 32, "bigint": 64}[meta.dataType]
			unsigned := strings.Contains(name, "unsigned")
			width := bits
			if unsigned {
				width++
			}
			switch {
			case width <= 16:
				return crossType{ddl: "SMALLINT", conversion: "integer", bits: bits, unsigned: unsigned}, nil
			case width <= 32:
				return crossType{ddl: "INTEGER", conversion: "integer", bits: bits, unsigned: unsigned}, nil
			case width <= 64:
				return crossType{ddl: "BIGINT", conversion: "integer", bits: bits, unsigned: unsigned}, nil
			default:
				return crossType{ddl: "NUMERIC(20,0)", conversion: "decimal", precision: 20}, nil
			}
		case "decimal":
			return crossNumericType("NUMERIC", length, scale), nil
		case "char", "varchar", "text", "tinytext", "mediumtext", "longtext":
			return crossType{ddl: "TEXT", conversion: "text"}, nil
		case "binary", "varbinary", "blob", "tinyblob", "mediumblob", "longblob":
			return crossType{ddl: "BYTEA", conversion: "binary"}, nil
		case "date":
			return crossType{ddl: "DATE", conversion: "date"}, nil
		case "datetime":
			return crossType{ddl: "TIMESTAMP(6) WITHOUT TIME ZONE", conversion: "wallTime"}, nil
		case "timestamp":
			return crossType{ddl: "TIMESTAMP(6) WITH TIME ZONE", conversion: "instant"}, nil
		case "json":
			return crossType{ddl: "JSONB", conversion: "json"}, nil
		case "float":
			return crossType{ddl: "REAL", conversion: "float", bits: 32}, nil
		case "double":
			return crossType{ddl: "DOUBLE PRECISION", conversion: "float", bits: 64}, nil
		}
	} else {
		switch meta.dataType {
		case "bool":
			return crossType{ddl: "BOOLEAN", conversion: "boolean"}, nil
		case "int2":
			return crossType{ddl: "SMALLINT", conversion: "integer", bits: 16}, nil
		case "int4":
			return crossType{ddl: "INT", conversion: "integer", bits: 32}, nil
		case "int8":
			return crossType{ddl: "BIGINT", conversion: "integer", bits: 64}, nil
		case "numeric":
			if length == 0 {
				length, scale = 65, 30
			}
			if length > 65 || scale > 30 || scale < 0 {
				return crossType{}, errors.New("精度或小数位超出 MySQL DECIMAL 范围")
			}
			return crossNumericType("DECIMAL", length, scale), nil
		case "varchar", "bpchar":
			if length > 0 && length <= 1024 {
				return crossType{ddl: fmt.Sprintf("VARCHAR(%d) COLLATE utf8mb4_0900_bin", length), conversion: "text"}, nil
			}
			fallthrough
		case "text":
			return crossType{ddl: "LONGTEXT COLLATE utf8mb4_0900_bin", conversion: "text"}, nil
		case "uuid":
			return crossType{ddl: "CHAR(36) COLLATE utf8mb4_0900_bin", conversion: "text"}, nil
		case "bytea":
			return crossType{ddl: "LONGBLOB", conversion: "binary"}, nil
		case "date":
			return crossType{ddl: "DATE", conversion: "date"}, nil
		case "timestamp":
			return crossType{ddl: "DATETIME(6)", conversion: "wallTime"}, nil
		case "timestamptz":
			return crossType{ddl: "DATETIME(6)", conversion: "instant"}, nil
		case "json", "jsonb":
			return crossType{ddl: "JSON", conversion: "json"}, nil
		case "float4":
			return crossType{ddl: "FLOAT", conversion: "float", bits: 32}, nil
		case "float8":
			return crossType{ddl: "DOUBLE", conversion: "float", bits: 64}, nil
		}
		if strings.HasSuffix(name, "[]") {
			return crossType{ddl: "JSON", conversion: "arrayJSON"}, nil
		}
	}
	return crossType{}, fmt.Errorf("缺少 %q 的等价转换，请跳过该列", column.Type)
}

func crossNumericType(name string, precision, scale int) crossType {
	return crossType{ddl: fmt.Sprintf("%s(%d,%d)", name, precision, scale), conversion: "decimal", precision: precision, scale: scale}
}

func databaseCrossTypeSize(name string) (int, int) {
	_, params, found := strings.Cut(name, "(")
	if !found {
		return 0, 0
	}
	params, _, _ = strings.Cut(params, ")")
	first, second, _ := strings.Cut(params, ",")
	width, _ := strconv.Atoi(strings.TrimSpace(first))
	scale, _ := strconv.Atoi(strings.TrimSpace(second))
	return width, scale
}

func convertDatabaseCrossValue(value []byte, kind crossType, targetEngine string, targetRead bool) (any, []byte, error) {
	if value == nil {
		return nil, nil, nil
	}
	text := string(value)
	switch kind.conversion {
	case "binary":
		return value, value, nil
	case "text":
		if !utf8.Valid(value) || strings.ContainsRune(text, 0) {
			return nil, nil, errors.New("文本包含无效 UTF-8 或零字节")
		}
	case "integer":
		number, ok := new(big.Int).SetString(text, 10)
		if !ok {
			return nil, nil, errors.New("整数格式无效")
		}
		bits := kind.bits - 1
		if kind.unsigned {
			bits = kind.bits
		}
		minimum := new(big.Int)
		maximum := new(big.Int).Lsh(big.NewInt(1), uint(bits))
		if !kind.unsigned {
			minimum.Neg(maximum)
		}
		if number.Cmp(minimum) < 0 || number.Cmp(maximum) >= 0 {
			return nil, nil, errors.New("整数超出范围")
		}
		text = number.String()
	case "decimal":
		var err error
		text, err = normalizeDatabaseCrossDecimal(text, kind.precision, kind.scale)
		if err != nil {
			return nil, nil, err
		}
	case "boolean":
		switch strings.ToLower(text) {
		case "true", "t", "1":
			return 1, []byte("1"), nil
		case "false", "f", "0":
			return 0, []byte("0"), nil
		default:
			return nil, nil, errors.New("布尔值无效")
		}
	case "date", "wallTime", "instant":
		var err error
		text, err = normalizeDatabaseCrossTime(text, kind.conversion, targetEngine, targetRead)
		if err != nil {
			return nil, nil, err
		}
	case "json", "arrayJSON":
		encoded, err := canonicalDatabaseCrossJSON(value)
		if err != nil {
			return nil, nil, err
		}
		return string(encoded), encoded, nil
	case "float":
		number, err := strconv.ParseFloat(text, kind.bits)
		if err != nil || strings.Contains(strings.ToLower(text), "inf") || strings.EqualFold(text, "nan") {
			return nil, nil, errors.New("非有限浮点数或超出范围")
		}
		if number == 0 {
			number = 0
		}
		text = strconv.FormatFloat(number, 'g', -1, kind.bits)
	default:
		return nil, nil, errors.New("未知迁移转换")
	}
	return text, []byte(text), nil
}

func normalizeDatabaseCrossDecimal(value string, precision, scale int) (string, error) {
	minus := strings.HasPrefix(value, "-")
	value = strings.TrimPrefix(strings.TrimPrefix(value, "-"), "+")
	integral, fraction, _ := strings.Cut(value, ".")
	if integral == "" && fraction == "" {
		return "", errors.New("数值格式无效")
	}
	for _, part := range []string{integral, fraction} {
		for _, digit := range part {
			if digit < '0' || digit > '9' {
				return "", errors.New("数值格式无效")
			}
		}
	}
	integral = strings.TrimLeft(integral, "0")
	fraction = strings.TrimRight(fraction, "0")
	if len(integral) > precision-scale || len(fraction) > scale {
		return "", errors.New("数值超出目标精度或小数位")
	}
	if integral == "" {
		integral = "0"
	}
	if fraction != "" {
		integral += "." + fraction
	}
	if minus && integral != "0" {
		integral = "-" + integral
	}
	return integral, nil
}

func normalizeDatabaseCrossTime(value, mode, engine string, _ bool) (string, error) {
	if mode == "date" {
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil || parsed.Year() < 1000 || parsed.Year() > 9999 {
			return "", errors.New("日期超出共同支持范围")
		}
		return parsed.Format("2006-01-02"), nil
	}
	var result time.Time
	var err error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999Z07", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999"} {
		result, err = time.Parse(layout, value)
		if err == nil {
			break
		}
	}
	if err != nil || result.Year() < 1000 || result.Year() > 9999 || result.Nanosecond()%1000 != 0 {
		return "", errors.New("日期时间或微秒精度超出目标范围")
	}
	if mode == "instant" {
		result = result.UTC()
	}
	text := result.Format("2006-01-02 15:04:05.999999")
	if mode == "instant" && engine == DatabasePostgres {
		text += "Z"
	}
	return text, nil
}

func canonicalDatabaseCrossJSON(value []byte) ([]byte, error) {
	if !utf8.Valid(value) {
		return nil, errors.New("JSON 文档含无效 UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	parsed, err := readDatabaseCrossJSON(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("JSON 文档含多余输入")
	}
	return json.Marshal(parsed)
}

func readDatabaseCrossJSON(decoder *json.Decoder, depth int) (any, error) {
	if depth > 100 {
		return nil, errors.New("JSON 文档超过目标嵌套深度")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		result := map[string]any{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, errors.New("JSON 属性名无效")
			}
			if _, present := result[name]; present {
				return nil, errors.New("JSON 包含重复属性")
			}
			result[name], err = readDatabaseCrossJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err = decoder.Token()
		return result, err
	case json.Delim('['):
		result := []any{}
		for decoder.More() {
			item, err := readDatabaseCrossJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			result = append(result, item)
		}
		_, err = decoder.Token()
		return result, err
	default:
		return token, nil
	}
}

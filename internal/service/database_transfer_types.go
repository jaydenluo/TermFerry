package service

import (
	"encoding/hex"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var importDecimal = regexp.MustCompile(`^[+-]?([0-9]+)(?:\.([0-9]*))?(?:[eE]([+-]?[0-9]+))?$`)
var importNumericType = regexp.MustCompile(`^(?:decimal|numeric)\(([0-9]+)(?:,\s*(-?[0-9]+))?\)`)
var importCharacterType = regexp.MustCompile(`^(?:varchar|character varying|character|char|nchar|nvarchar)\(([0-9]+)\)`)

func validateDatabaseImportValue(column DatabaseColumn, value *string) error {
	if value == nil {
		if !column.Nullable && !column.AutoIncrement {
			return errors.New("此列不允许 NULL")
		}
		return nil
	}
	text := *value
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || len(text) > 4<<20 {
		return errors.New("文本无效或超过 4 MiB")
	}
	kind := strings.ToLower(column.Type)
	base, _, _ := strings.Cut(kind, "(")
	base = strings.TrimSuffix(base, " unsigned")
	if bits := importIntegerBits(base); bits != 0 {
		if strings.HasSuffix(kind, " unsigned") {
			if _, err := strconv.ParseUint(text, 10, bits); err != nil {
				return errors.New("无符号整数格式错误或超出范围")
			}
		} else if _, err := strconv.ParseInt(text, 10, bits); err != nil {
			return errors.New("整数格式错误或超出范围")
		}
		return nil
	}
	switch base {
	case "decimal", "numeric":
		return validateDatabaseImportDecimal(text, kind)
	case "bool", "boolean":
		switch strings.ToLower(text) {
		case "true", "false", "t", "f", "1", "0":
			return nil
		default:
			return errors.New("布尔值格式错误")
		}
	case "real", "double", "double precision", "float":
		number, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return errors.New("浮点数格式错误或超出范围")
		}
	case "date":
		if _, err := time.Parse(time.DateOnly, text); err != nil {
			return errors.New("日期须使用 YYYY-MM-DD")
		}
	default:
		if strings.HasPrefix(base, "timestamp") || base == "datetime" {
			if !databaseImportTimeMatches(text, time.RFC3339Nano, time.DateTime, "2006-01-02T15:04:05", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05Z07") {
				return errors.New("时间戳须使用 ISO 8601 日期时间")
			}
		} else if strings.HasPrefix(base, "time") {
			if !databaseImportTimeMatches(text, time.TimeOnly, "15:04:05Z07:00", "15:04:05Z07") {
				return errors.New("时间须使用 HH:MM:SS，可带小数秒和时区")
			}
		}
	}
	if match := importCharacterType.FindStringSubmatch(kind); match != nil {
		maximum, _ := strconv.Atoi(match[1])
		if utf8.RuneCountInString(text) > maximum {
			return errors.New("文本长度超过目标列限制")
		}
	}
	return nil
}

func importIntegerBits(kind string) int {
	switch kind {
	case "tinyint":
		return 8
	case "smallint", "int2":
		return 16
	case "mediumint":
		return 24
	case "int", "integer", "int4":
		return 32
	case "bigint", "int8":
		return 64
	default:
		return 0
	}
}

func databaseImportTimeMatches(text string, layouts ...string) bool {
	for _, layout := range layouts {
		if _, err := time.Parse(layout, text); err == nil {
			return true
		}
	}
	return false
}

func validateDatabaseImportDecimal(text, kind string) error {
	number := importDecimal.FindStringSubmatch(text)
	if number == nil {
		return errors.New("小数格式错误")
	}
	exponent := 0
	if number[3] != "" {
		var err error
		exponent, err = strconv.Atoi(number[3])
		if err != nil || exponent < -16383 || exponent > 131072 {
			return errors.New("小数指数超出范围")
		}
	}
	digits := number[1] + number[2]
	significant := strings.TrimLeft(digits, "0")
	if significant == "" {
		return nil
	}
	decimalPoint := len(number[1]) + exponent
	integerDigits := decimalPoint - (len(digits) - len(significant))
	lastDigit := len(strings.TrimRight(digits, "0"))
	fractionalDigits := lastDigit - decimalPoint
	if limits := importNumericType.FindStringSubmatch(kind); limits != nil {
		precision, _ := strconv.Atoi(limits[1])
		scale, _ := strconv.Atoi(limits[2])
		if integerDigits > precision-scale || fractionalDigits > scale {
			return errors.New("小数超出目标列精度或位数")
		}
	}
	return nil
}

// Binary cells use the same representation in table selections, streamed
// exports and imported files. A text column containing "0x..." stays text.
func databaseTransferBinary(kind string) bool {
	base, _, _ := strings.Cut(strings.ToLower(kind), "(")
	switch base {
	case "binary", "varbinary", "blob", "tinyblob", "mediumblob", "longblob", "bytea":
		return true
	}
	return false
}

func databaseTransferBytes(text string) ([]byte, error) {
	if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		if data, err := hex.DecodeString(text[2:]); err == nil {
			return data, nil
		}
	}
	return nil, errors.New("二进制列需要以 0x 开头的偶数位十六进制值")
}

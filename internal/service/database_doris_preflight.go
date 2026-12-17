package service

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type dorisPlan struct {
	table    DorisTable
	rows     []map[string]any
	ops      map[string]string
	keys     map[string][]any
	strategy string
}

var (
	dorisHash        = regexp.MustCompile("(?i)^DISTRIBUTED BY\\s+HASH\\s*\\(([^)]+)\\)")
	dorisRandom      = regexp.MustCompile("(?i)^DISTRIBUTED BY\\s+RANDOM\\b")
	dorisPartitionBy = regexp.MustCompile(`(?i)\bPARTITION\s+BY\b`)
	dorisPartition   = regexp.MustCompile("(?i)PARTITION\\s+BY\\s+(RANGE|LIST)\\s*\\(\\s*`([^`]+)`\\s*\\)")
	dorisRange       = regexp.MustCompile("(?i)PARTITION\\s+`?([\\w-]+)`?\\s+VALUES\\s*(?:\\[\\s*\\(\\s*\"?([^\",)]+)\"?\\s*\\)\\s*,\\s*\\(\\s*\"?([^\",)]+)\"?\\s*\\)\\s*\\)|LESS THAN\\s*\\(\"?([^\",)]+)\"?\\))")
	dorisList        = regexp.MustCompile("(?i)PARTITION\\s+`?([\\w-]+)`?\\s+VALUES\\s+IN\\s*\\(([^()]+)\\)")
	dorisAgg         = regexp.MustCompile("(?im)^\\s*`([^`]+)`\\s+\\w+(?:\\([^)]*\\))?\\s+(SUM|MIN|MAX|REPLACE_IF_NOT_NULL|REPLACE)\\b")
)

func newDorisPlan(t DorisTable, rows []map[string]any) (*dorisPlan, error) {
	p := &dorisPlan{table: t, ops: map[string]string{}, keys: map[string][]any{}}
	cols := map[string]DorisColumn{}
	for _, c := range t.Columns {
		cols[c.Name] = c
	}
	if len(t.Keys) == 0 {
		return nil, fmt.Errorf("缺少 Doris 键，请检查目标表定义")
	}
	for _, k := range t.Keys {
		if !cols[k].IsKey {
			return nil, fmt.Errorf("键 %s 不存在，请刷新目标结构和映射", k)
		}
	}
	switch t.Model {
	case "unique":
		p.strategy = "Unique Key · 按键覆盖，逐键核对全部列"
	case "duplicate":
		p.strategy = "Duplicate Key · 追加，按键核对原有行与新增行的内容及重复次数"
	case "aggregate":
		p.strategy = "Aggregate Key · 按键合并，核对原值与本批计算的聚合值"
		for _, m := range dorisAgg.FindAllStringSubmatch(t.DDL, -1) {
			p.ops[m[1]] = strings.ToUpper(m[2])
		}
		for _, c := range t.Columns {
			if !c.IsKey {
				if p.ops[c.Name] == "" {
					return nil, fmt.Errorf("无法核对列 %s 的聚合函数，请使用 SUM、MIN、MAX 或 REPLACE 系列", c.Name)
				}
				if p.ops[c.Name] == "SUM" {
					base, _, _ := strings.Cut(dorisKind(c), "(")
					if base != "decimal" && base != "largeint" && importIntegerBits(base) == 0 {
						return nil, fmt.Errorf("列 %s 无法精确累加，请将 SUM 列改为整数或 DECIMAL", c.Name)
					}
				}
				p.strategy += " · " + c.Name + " " + p.ops[c.Name]
			}
		}
	default:
		return nil, fmt.Errorf("无法识别 Doris 模型，请检查目标表")
	}
	if len(t.Partitions) == 0 {
		return nil, fmt.Errorf("目标缺少分区，请先创建可写分区")
	}
	var buckets []string
	if m := dorisHash.FindStringSubmatch(t.Distribution); m != nil {
		for _, v := range strings.Split(m[1], ",") {
			name := strings.Trim(strings.TrimSpace(v), "`")
			c, ok := cols[name]
			if !ok || slices.Contains(buckets, name) || (!c.IsKey && t.Model != "duplicate") {
				return nil, fmt.Errorf("分桶字段 %s 无效，请检查 HASH 键和字段映射", name)
			}
			buckets = append(buckets, name)
		}
	} else if !dorisRandom.MatchString(t.Distribution) || t.Model == "unique" {
		return nil, fmt.Errorf("分桶定义无效，请检查 HASH 或 RANDOM 配置")
	}
	for _, part := range t.Partitions {
		if n := dorisRowText(part, "Buckets"); n == "0" {
			return nil, fmt.Errorf("分桶数量为零，请检查分区 BUCKETS 设置")
		}
		if key := dorisRowText(part, "DistributionKey"); len(buckets) > 0 && key != "" && !strings.EqualFold(strings.NewReplacer(" ", "", "`", "").Replace(key), strings.Join(buckets, ",")) {
			return nil, fmt.Errorf("分区 %s 分桶字段 %s 不一致，请检查 HASH 定义", dorisRowText(part, "PartitionName"), key)
		}
	}
	check, err := dorisPartitionCheck(t, cols)
	if err != nil {
		return nil, err
	}
	for i, r := range rows {
		row, err := p.normalize(r)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行 %w", i+1, err)
		}
		if err := check(row); err != nil {
			return nil, fmt.Errorf("第 %d 行 %w", i+1, err)
		}
		key, values := p.key(row)
		if _, ok := p.keys[key]; ok && t.Model == "unique" {
			return nil, fmt.Errorf("第 %d 行 Unique Key 重复，请按目标类型去重", i+1)
		}
		p.keys[key] = values
		p.rows = append(p.rows, row)
	}
	return p, nil
}

func dorisPartitionCheck(t DorisTable, cols map[string]DorisColumn) (func(map[string]any) error, error) {
	if !dorisPartitionBy.MatchString(t.DDL) {
		return func(map[string]any) error { return nil }, nil
	}
	m := dorisPartition.FindStringSubmatch(t.DDL)
	if m == nil || cols[m[2]].Name == "" {
		return nil, fmt.Errorf("无法验证分区字段，请检查单列 RANGE 或 LIST 分区")
	}
	name := m[2]
	live := map[string]bool{}
	for _, part := range t.Partitions {
		if state := dorisRowText(part, "State"); state == "" || strings.EqualFold(state, "normal") {
			live[dorisRowText(part, "PartitionName")] = true
		}
	}
	ranges := dorisRange.FindAllStringSubmatch(t.DDL, -1)
	lower := "MINVALUE"
	for _, r := range ranges {
		if r[4] != "" {
			r[2], r[3] = lower, r[4]
		}
		lower = r[3]
	}
	listed := map[string]bool{}
	for _, l := range dorisList.FindAllStringSubmatch(t.DDL, -1) {
		if live[l[1]] {
			for _, v := range strings.Split(l[2], ",") {
				listed[strings.Trim(strings.TrimSpace(v), "\"'")] = true
			}
		}
	}
	return func(row map[string]any) error {
		v := fmt.Sprint(row[name])
		if row[name] != nil {
			if listed[v] {
				return nil
			}
			for _, r := range ranges {
				if live[r[1]] && (r[2] == "MINVALUE" || dorisCompare(cols[name], v, r[2]) >= 0) && (r[3] == "MAXVALUE" || dorisCompare(cols[name], v, r[3]) < 0) {
					return nil
				}
			}
		}
		return fmt.Errorf("分区字段 %s 没有匹配的可写分区，请补建覆盖该值的分区或修正映射", name)
	}, nil
}

var dorisTypeAliases = strings.NewReplacer("decimalv3", "decimal", "decimalv2", "decimal", "datetimev2", "datetime", "datev2", "date", " ", "")

func dorisKind(c DorisColumn) string {
	return dorisTypeAliases.Replace(strings.ToLower(c.Type))
}

func dorisCompare(c DorisColumn, a, b string) int {
	base, _, _ := strings.Cut(dorisKind(c), "(")
	if importIntegerBits(base) > 0 || base == "decimal" || base == "largeint" || base == "double" || base == "float" {
		x, ok := new(big.Rat).SetString(a)
		y, valid := new(big.Rat).SetString(b)
		if ok && valid {
			return x.Cmp(y)
		}
	}
	return strings.Compare(a, b)
}

func dorisScalar(c DorisColumn, v string) (string, error) {
	kind := dorisKind(c)
	base, _, _ := strings.Cut(kind, "(")
	width, scale := databaseCrossTypeSize(kind)
	if err := validateDatabaseImportValue(DatabaseColumn{Type: kind}, &v); err != nil {
		return "", err
	}
	if importIntegerBits(base) > 0 || base == "largeint" {
		n, ok := new(big.Int).SetString(v, 10)
		if !ok || n.BitLen() > 127 && n.String() != "-170141183460469231731687303715884105728" {
			return "", fmt.Errorf("整数溢出")
		}
		return n.String(), nil
	}
	switch base {
	case "decimal":
		if width <= 0 || width > 76 || scale < 0 || scale > width || strings.ContainsAny(v, "Ee") {
			return "", fmt.Errorf("请确认小数精度并使用定点格式")
		}
		n, ok := new(big.Rat).SetString(v)
		if !ok {
			return "", fmt.Errorf("小数格式错误")
		}
		return n.FloatString(scale), nil
	case "datetime":
		tm, err := time.Parse(time.DateTime, v)
		_, fraction, _ := strings.Cut(v, ".")
		if err != nil || len(strings.TrimRight(fraction, "0")) > width {
			return "", fmt.Errorf("时间格式或小数秒精度不匹配")
		}
		return tm.Format("2006-01-02 15:04:05.999999"), nil
	case "varchar", "char":
		if width > 0 && len(v) > width {
			return "", fmt.Errorf("文本字节数超限")
		}
		if base == "char" && strings.HasSuffix(v, " ") {
			return "", fmt.Errorf("CHAR 尾空格会丢失")
		}
	case "date", "string", "text":
	case "bool", "boolean":
		if v == "1" || strings.EqualFold(v, "true") {
			return "1", nil
		}
		if v == "0" || strings.EqualFold(v, "false") {
			return "0", nil
		}
		return "", fmt.Errorf("请使用 true/false 或 1/0")
	case "float", "double":
		bits := 64
		if base == "float" {
			bits = 32
		}
		n, err := strconv.ParseFloat(v, bits)
		rounded := strconv.FormatFloat(n, 'g', -1, bits)
		if err != nil || dorisCompare(c, v, rounded) != 0 {
			return "", fmt.Errorf("浮点精度损失")
		}
		return rounded, nil
	default:
		return "", fmt.Errorf("不支持无损核对该类型")
	}
	return v, nil
}

func (p *dorisPlan) normalize(row map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for _, c := range p.table.Columns {
		v, ok := row[c.Name]
		if !ok || v == nil && (!c.Nullable || c.IsKey) {
			return nil, fmt.Errorf("列 %s 缺失或为空，请补齐键和必填映射", c.Name)
		}
		if v == nil {
			out[c.Name] = nil
			continue
		}
		text, err := dorisScalar(c, fmt.Sprint(v))
		if err != nil {
			return nil, fmt.Errorf("列 %s (%s) %w，请修正映射或扩大目标精度", c.Name, c.Type, err)
		}
		out[c.Name] = text
	}
	return out, nil
}

func (p *dorisPlan) key(row map[string]any) (string, []any) {
	var values []any
	for _, name := range p.table.Keys {
		values = append(values, row[name])
	}
	b, _ := json.Marshal(values)
	return string(b), values
}

func (p *dorisPlan) digest(rows []map[string]any) (string, error) {
	hashes := make([]string, 0, len(rows))
	for _, r := range rows {
		row, err := p.normalize(r)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(row)
		hashes = append(hashes, dorisDigest(data))
	}
	slices.Sort(hashes)
	return dorisDigest([]byte(strings.Join(hashes, ""))), nil
}

func (p *dorisPlan) expected(existing []map[string]any) (string, error) {
	if p.table.Model == "unique" {
		return p.digest(p.rows)
	}
	if p.table.Model == "duplicate" {
		return p.digest(append(existing, p.rows...))
	}
	groups := map[string]map[string]any{}
	for _, r := range append(existing, p.rows...) {
		if err := p.merge(groups, r); err != nil {
			return "", err
		}
	}
	var rows []map[string]any
	for _, r := range groups {
		rows = append(rows, r)
	}
	return p.digest(rows)
}
func (p *dorisPlan) merge(groups map[string]map[string]any, r map[string]any) error {
	row, err := p.normalize(r)
	if err != nil {
		return err
	}
	k, _ := p.key(row)
	prev := groups[k]
	groups[k] = row
	if prev == nil {
		return nil
	}
	for _, c := range p.table.Columns {
		n := c.Name
		op := p.ops[n]
		if c.IsKey || op == "REPLACE" || prev[n] == nil {
			continue
		}
		if row[n] == nil {
			row[n] = prev[n]
			continue
		}
		a, b := prev[n].(string), row[n].(string)
		switch op {
		case "SUM":
			x, ok := new(big.Rat).SetString(a)
			y, valid := new(big.Rat).SetString(b)
			if !ok || !valid {
				return fmt.Errorf("列 %s 请使用数值 SUM", n)
			}
			_, scale := databaseCrossTypeSize(dorisKind(c))
			row[n] = x.Add(x, y).FloatString(scale)
		case "MIN", "MAX":
			cmp := dorisCompare(c, a, b)
			if op == "MIN" && cmp < 0 || op == "MAX" && cmp > 0 {
				row[n] = a
			}
		}
	}
	return nil
}

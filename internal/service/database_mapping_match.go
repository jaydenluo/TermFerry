package service

import (
	"fmt"
	"slices"
	"strings"
)

func databaseMappingNames(side databaseMappingSide) []string {
	var names []string
	for _, table := range side.tables {
		if table.Kind == "BASE TABLE" || table.Kind == "TABLE" || table.Kind == "OLAP" {
			names = append(names, table.Name)
		}
	}
	return names
}

func databaseMappingCandidates(name string, names []string) []string {
	if slices.Contains(names, name) {
		return []string{name}
	}
	var candidates []string
	for _, candidate := range names {
		if strings.EqualFold(name, candidate) {
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

func suggestDatabaseMappingTables(source, target databaseMappingSide, input DatabaseMappingInput) ([]DatabaseMappingRule, []string) {
	fromNames, toNames := databaseMappingNames(source), databaseMappingNames(target)
	pairs := input.Rules
	if len(pairs) == 0 {
		for _, name := range fromNames {
			pairs = append(pairs, DatabaseMappingRule{Source: name})
		}
	}
	var result []DatabaseMappingRule
	var notes []string
	used := map[string]bool{}
	for _, pair := range pairs {
		if len(result) == 50 {
			notes = append(notes, "已达到 50 张表上限，请分批选择")
			break
		}
		if pair.Source == "" && pair.Target != "" {
			candidates := databaseMappingCandidates(pair.Target, fromNames)
			if len(candidates) != 1 {
				notes = append(notes, fmt.Sprintf("%s：源表候选为 %v，请手工指定", pair.Target, candidates))
				continue
			}
			pair.Source = candidates[0]
		}
		if pair.Target == "" {
			candidates := databaseMappingCandidates(pair.Source, toNames)
			switch {
			case len(candidates) == 1:
				pair.Target = candidates[0]
			case len(candidates) == 0 && input.Mode == "cross" && input.CreateTarget:
				pair.Target = pair.Source
			default:
				notes = append(notes, fmt.Sprintf("%s：目标表候选为 %v，请手工指定或跳过", pair.Source, candidates))
				continue
			}
		}
		sameScope := source.signature == target.signature && source.endpoint.Database == target.endpoint.Database && source.endpoint.Schema == target.endpoint.Schema
		if used[pair.Target] || (sameScope && pair.Source == pair.Target) {
			notes = append(notes, fmt.Sprintf("%s → %s：目标重复或与源表相同，请手工指定或跳过", pair.Source, pair.Target))
			continue
		}
		used[pair.Target] = true
		result = append(result, pair)
	}
	if len(result) == 0 && len(notes) == 0 {
		notes = append(notes, "当前范围没有可自动匹配的表，请手工选择")
	}
	return result, notes
}

func suggestDatabaseMappingFields(rule *DatabaseMappingRule, sourceEngine, mode string, from, to databaseMappingTable) {
	if mode == "schema" {
		return
	}
	targetColumns := comparisonColumnMap(to.layout.structure.Columns)
	targetNames := make([]string, 0, len(targetColumns))
	for _, column := range to.layout.structure.Columns {
		targetNames = append(targetNames, column.Name)
	}
	sourceNames := comparisonColumnMap(from.layout.structure.Columns)
	mapped, taken := map[string]string{}, map[string]bool{}
	for _, column := range from.layout.structure.Columns {
		candidates := []string{column.Name}
		if to.exists {
			candidates = databaseMappingCandidates(column.Name, targetNames)
		}
		if len(candidates) != 1 || taken[candidates[0]] || (candidates[0] != column.Name && sourceNames[candidates[0]].Name != "") {
			rule.Notes = append(rule.Notes, fmt.Sprintf("%s：目标字段候选为 %v，请手工指定或跳过", column.Name, candidates))
			continue
		}
		name := candidates[0]
		conversion, compatible := databaseMappingConversion(mode, sourceEngine, from.layout, column, targetColumns[name], to.exists)
		if !compatible || (mode == "full" && !sameDatabaseMappingCollation(from.layout, to.layout, column.Name, name)) {
			rule.Notes = append(rule.Notes, fmt.Sprintf("%s：类型不兼容（%s → %s），请选择兼容字段或跳过", column.Name, column.Type, targetColumns[name].Type))
			if mode == "cross" {
				rule.Skip = append(rule.Skip, column.Name)
			}
			continue
		}
		if conversion != "" {
			rule.Notes = append(rule.Notes, fmt.Sprintf("%s：%s", column.Name, conversion))
		}
		rule.Fields = append(rule.Fields, DatabaseCompareMapping{Source: column.Name, Target: name})
		mapped[column.Name], taken[name] = name, true
	}
	rule.Keys, rule.Notes = suggestDatabaseMappingKeys(from, to, mapped, rule.Notes)
	if (mode == "doris" || mode == "full" || (mode == "cross" && to.exists)) && len(rule.Fields) != len(targetColumns) {
		rule.Notes = append(rule.Notes, "当前方向需要覆盖目标表的全部字段，请补充映射或跳过整张表")
	}
}

func sameDatabaseMappingCollation(from, to databaseCompareLayout, source, target string) bool {
	left, right := from.metadata[source], to.metadata[target]
	return left.charset == right.charset && left.collation == right.collation
}

func databaseMappingConversion(mode, engine string, source databaseCompareLayout, from, to DatabaseColumn, exists bool) (string, bool) {
	switch mode {
	case "cross":
		kind, err := databaseCrossType(engine, from, source.metadata[from.Name])
		if err != nil || from.Generated || (exists && (databaseCrossDDLType(kind.ddl) != databaseCrossDDLType(to.Type) || (from.Nullable && !to.Nullable))) {
			return "", false
		}
		return fmt.Sprintf("%s → %s (%s)", from.Type, kind.ddl, kind.conversion), true
	case "doris":
		if !dorisObjectName(from.Name) || !dorisObjectName(to.Name) {
			return "", false
		}
		left, right := databaseDorisMappingFamily(from.Type), databaseDorisMappingFamily(to.Type)
		if left == "" || left != right {
			return "", false
		}
		if !strings.EqualFold(from.Type, to.Type) {
			return fmt.Sprintf("%s → %s (Doris)", from.Type, to.Type), true
		}
		return "", true
	default:
		return "", from.Type == to.Type
	}
}

func databaseDorisMappingFamily(name string) string {
	name = strings.ToLower(name)
	name, _, _ = strings.Cut(name, "(")
	name, _ = strings.CutSuffix(name, " unsigned")
	switch name {
	case "int", "integer", "smallint", "tinyint", "mediumint", "bigint", "largeint":
		return "integer"
	case "numeric", "decimal", "decimalv2", "decimalv3":
		return "decimal"
	case "varchar", "character varying", "char", "character", "text", "tinytext", "mediumtext", "longtext", "string":
		return "text"
	case "date", "datev2":
		return "date"
	case "datetime", "datetimev2", "timestamp", "timestamp without time zone", "timestamp with time zone":
		return "datetime"
	case "bool", "boolean":
		return "boolean"
	case "float", "real", "float4", "double", "double precision", "float8":
		return "float"
	case "json", "jsonb":
		return "json"
	}
	return ""
}

func suggestDatabaseMappingKeys(from, to databaseMappingTable, mapped map[string]string, notes []string) ([]DatabaseCompareMapping, []string) {
	var candidates [][]DatabaseCompareMapping
	primary := false
	for _, index := range from.layout.structure.Indexes {
		if len(index.Columns) == 0 || !index.orderable || !index.Unique || !databaseSyncSafeKey(from.layout.structure, index.Columns) {
			continue
		}
		keys := make([]DatabaseCompareMapping, 0, len(index.Columns))
		var names []string
		for _, name := range index.Columns {
			if mapped[name] != "" {
				names = append(names, mapped[name])
				keys = append(keys, DatabaseCompareMapping{Source: name, Target: mapped[name]})
			}
		}
		if len(keys) != len(index.Columns) || (to.exists && !databaseSyncSafeKey(to.layout.structure, names)) {
			continue
		}
		if index.Primary {
			if !primary {
				candidates = nil
			}
			primary = true
		} else if primary {
			continue
		}
		if !slices.ContainsFunc(candidates, func(candidate []DatabaseCompareMapping) bool { return slices.Equal(keys, candidate) }) {
			candidates = append(candidates, keys)
		}
	}
	switch len(candidates) {
	case 0:
		return nil, append(notes, "找不到可配对的非空主键或唯一键，请手工指定或跳过该表")
	case 1:
		return candidates[0], notes
	default:
		var choices []string
		for _, keys := range candidates {
			source, _ := mappingNames(keys)
			choices = append(choices, strings.Join(source, ", "))
		}
		return nil, append(notes, "存在多个匹配键候选，请按顺序手工指定："+strings.Join(choices, " / "))
	}
}

func validateDatabaseMappingRule(rule DatabaseMappingRule, mode, sourceEngine, targetEngine string, from, to databaseMappingTable) error {
	left, right := comparisonColumnMap(from.layout.structure.Columns), comparisonColumnMap(to.layout.structure.Columns)
	for _, name := range rule.Skip {
		if mode != "cross" || left[name].Name == "" || slices.ContainsFunc(rule.Fields, func(field DatabaseCompareMapping) bool { return field.Source == name }) {
			return fmt.Errorf("%s：跳过的字段不存在或已经映射", name)
		}
	}
	if mode == "schema" {
		return nil
	}
	if len(rule.Fields) == 0 {
		return fmt.Errorf("%s：请选择至少一个字段", rule.Source)
	}
	if !to.exists {
		right = map[string]DatabaseColumn{}
		for _, field := range rule.Fields {
			if err := validateDatabaseCrossName(targetEngine, field.Target); err != nil {
				return err
			}
			right[field.Target] = DatabaseColumn{Name: field.Target}
		}
	}
	if err := checkDatabaseCompareMappings(rule.Fields, left, right, false); err != nil {
		return err
	}
	for _, field := range rule.Fields {
		_, compatible := databaseMappingConversion(mode, sourceEngine, from.layout, left[field.Source], right[field.Target], to.exists)
		if !compatible {
			return fmt.Errorf("%s → %s：类型不兼容，请重新选择字段", field.Source, field.Target)
		}
	}
	if mode == "difference" {
		result := DatabaseDataCompareResult{KeyColumns: rule.Keys, ColumnMappings: rule.Fields}
		if err := checkDatabaseCompareMappings(rule.Keys, left, right, true); err != nil {
			return err
		}
		return validateDatabaseSyncLayouts(false, from.layout, to.layout, &result)
	}
	if mode == "full" {
		return databaseSyncFullMappings(DatabaseDataCompareInput{ColumnMappings: rule.Fields}, from.layout, to.layout, &DatabaseDataCompareResult{})
	}
	if to.exists && len(rule.Fields) != len(right) {
		return fmt.Errorf("%s：请选择完整的目标列映射", rule.Target)
	}
	return nil
}

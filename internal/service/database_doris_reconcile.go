package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Read only affected keys. Keep multiplicity for Duplicate Key and include
// existing values when predicting Aggregate Key merges.
func (p *dorisPlan) read(ctx context.Context, db *sql.DB, visit func(map[string]any) error) error {
	q := func(name string) string { return quoteDatabaseIdentifier(DatabaseMySQL, name) }
	var names, columns, conditions []string
	for _, c := range p.table.Columns {
		names = append(names, c.Name)
		columns = append(columns, q(c.Name))
	}
	for _, k := range p.table.Keys {
		conditions = append(conditions, q(k)+" = ?")
	}
	selectSQL := "SELECT " + strings.Join(columns, ",") + " FROM " + q(p.table.Database) + "." + q(p.table.Name) + " WHERE "
	clause := "(" + strings.Join(conditions, " AND ") + ")"

	var args []any
	var filters []string
	count := 0
	for _, values := range p.keys {
		count++
		args = append(args, values...)
		filters = append(filters, clause)
		if len(filters) < 128 && count < len(p.keys) {
			continue
		}
		if err := scanDorisRows(ctx, db, selectSQL+strings.Join(filters, " OR "), names, names, p.table.Columns, visit, args...); err != nil {
			return fmt.Errorf("回读目标键失败，请检查 SELECT 权限和数据范围: %w", err)
		}
		args = nil
		filters = nil
	}
	return nil
}

func (p *dorisPlan) verify(ctx context.Context, db *sql.DB, result *DorisStreamLoadResult) error {
	if result.ExpectedDigest == "" {
		return fmt.Errorf("缺少写入前核对摘要，请手动核对目标数据")
	}
	var err error
	result.ActualDigest, err = p.predict(ctx, db, nil, 0)
	if err != nil {
		return err
	}
	if result.ActualDigest != result.ExpectedDigest {
		return fmt.Errorf("目标数据与预期不符，请检查并发写入、键和聚合值")
	}
	return nil
}

// Hash individual rows as they arrive. Only aggregate predictions require
// retaining one merged value per affected key. On resume the database already
// contains the visible prefix, so fold only the unsent suffix into that base.
func (p *dorisPlan) predict(ctx context.Context, db *sql.DB, snapshot *dorisSnapshot, start int) (string, error) {
	var hashes []string
	groups := map[string]map[string]any{}
	hashRow := func(r map[string]any) error {
		n, err := p.normalize(r)
		if err != nil {
			return err
		}
		data, _ := json.Marshal(n)
		hashes = append(hashes, dorisDigest(data))
		return nil
	}
	visit := hashRow
	if snapshot != nil && p.table.Model == "aggregate" {
		visit = func(row map[string]any) error { return p.merge(groups, row) }
	}
	if snapshot == nil || p.table.Model != "unique" {
		if err := p.read(ctx, db, visit); err != nil {
			return "", err
		}
	}
	if snapshot != nil {
		if p.table.Model == "unique" {
			start = 0
		}
		if err := snapshot.walk(ctx, start, visit); err != nil {
			return "", err
		}
	}
	for _, row := range groups {
		if err := hashRow(row); err != nil {
			return "", err
		}
	}
	slices.Sort(hashes)
	return dorisDigest([]byte(strings.Join(hashes, ""))), nil
}

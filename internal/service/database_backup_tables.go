package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type restoreTableKey struct{ schema, name string }

func (k restoreTableKey) String() string                  { return k.schema + "." + k.name }
func restoreKeyOf(o DatabaseBackupObject) restoreTableKey { return restoreTableKey{o.Schema, o.Name} }

type restoreTables struct {
	tables    []DatabaseBackupObject
	selected  map[restoreTableKey]bool
	parents   map[restoreTableKey][]restoreTableKey
	mysql     map[string]*mysqlRestoreTable
	conflicts []restoreTableKey
}

func newRestoreTables(m DatabaseBackupManifest, selection *DatabaseRestoreSelection) (*restoreTables, error) {
	if m.Engine != DatabaseMySQL && m.Engine != DatabasePostgres {
		return nil, fmt.Errorf("该引擎不支持按表恢复")
	}
	if selection.SHA256 != m.Files[0].SHA256 {
		return nil, fmt.Errorf("备份包已变更，请重新校验并选择表")
	}
	if len(selection.Tables) == 0 {
		return nil, fmt.Errorf("请选择至少一张表")
	}
	catalog := map[restoreTableKey]DatabaseBackupObject{}
	for _, o := range m.Objects {
		if o.Kind != "TABLE" {
			continue
		}
		k := restoreKeyOf(o)
		if _, ok := catalog[k]; ok {
			return nil, fmt.Errorf("备份清单中表名重复 %s", k)
		}
		catalog[k] = o
	}
	r := &restoreTables{selected: map[restoreTableKey]bool{}, parents: map[restoreTableKey][]restoreTableKey{}}
	for _, o := range selection.Tables {
		k := restoreKeyOf(o)
		entry, ok := catalog[k]
		if !ok || o.Kind != "TABLE" || k.name == "" || k.schema == "" || strings.ContainsAny(k.name+k.schema, "\x00\n\r") || m.Engine == DatabaseMySQL && k.schema != m.Database {
			return nil, fmt.Errorf("所选表与归档清单不符 %s", k)
		}
		if r.selected[k] {
			return nil, fmt.Errorf("重复选择表 %s", k)
		}
		r.selected[k] = true
		r.tables = append(r.tables, entry)
	}
	return r, nil
}

func limitedTableRestore(reason string) error {
	return fmt.Errorf("此备份无法安全按表恢复（%s）。请先整包恢复到隔离空库，再从临时库导出所需表和依赖。", reason)
}

func (p *databaseRestorePlan) prepareTables(ctx context.Context) error {
	r := p.selection
	pg := p.preview.Manifest.Engine == DatabasePostgres
	p.preview.Objects = slices.Clone(r.tables)
	if pg {
		if err := p.indexPostgresTables(); err != nil {
			return err
		}
	} else {
		if err := p.indexMySQLTables(ctx); err != nil {
			return err
		}
	}
	for _, o := range p.preview.Objects {
		k := restoreKeyOf(o)
		var conflict bool
		if pg {
			var schema bool
			err := p.pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_namespace WHERE nspname=$1),
 EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname=$1 AND c.relname=$2
 UNION ALL SELECT FROM pg_type t JOIN pg_namespace n ON t.typnamespace=n.oid WHERE n.nspname=$1 AND t.typname=$2)`, k.schema, k.name).Scan(&schema, &conflict)
			if err != nil {
				return err
			}
			if !schema {
				return fmt.Errorf("目标缺少 Schema %s，请先创建", k.schema)
			}
		} else {
			if err := p.pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?)", k.name).Scan(&conflict); err != nil {
				return err
			}
		}
		if conflict {
			return fmt.Errorf("目标已有同名对象 %s，不能覆盖", k)
		}
		for _, parent := range r.parents[k] {
			source := "随所选表恢复"
			if !r.selected[parent] {
				var found bool
				var err error
				if pg {
					err = p.pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname=$1 AND c.relname=$2 AND c.relkind IN ('r','p'))`, parent.schema, parent.name).Scan(&found)
				} else {
					err = p.pool.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND BINARY table_name=? AND table_type='BASE TABLE')", parent.name).Scan(&found)
				}
				if err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("%s 缺少外键依赖 %s，请同时选择父表或先在目标库准备父表", k, parent)
				}
				source = "使用目标库已有表，请核对键和数据"
			}
			p.preview.Warnings = append(p.preview.Warnings, fmt.Sprintf("%s → %s（外键，%s）", k, parent, source))
		}
	}
	// PostgreSQL indexes (including those backing unique constraints)
	// and MySQL foreign-key names share a schema-wide namespace.
	for _, k := range r.conflicts {
		var conflict bool
		var err error
		if pg {
			err = p.pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname=$1 AND c.relname=$2)`, k.schema, k.name).Scan(&conflict)
		} else {
			err = p.pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.referential_constraints WHERE constraint_schema=DATABASE() AND constraint_name=?)`, k.name).Scan(&conflict)
		}
		if err != nil {
			return err
		}
		if conflict {
			return fmt.Errorf("目标已有同名索引或约束 %s", k.name)
		}
	}
	return ctx.Err()
}

func restoreTableFailure(tables, completed []DatabaseBackupObject, err error) error {
	done := map[restoreTableKey]bool{}
	for _, o := range completed {
		if o.Kind == "TABLE" {
			done[restoreKeyOf(o)] = true
		}
	}
	var applied, pending []string
	for _, o := range tables {
		k := restoreKeyOf(o)
		if done[k] {
			applied = append(applied, k.String())
		} else {
			pending = append(pending, k.String())
		}
	}
	list := func(names []string) string {
		if len(names) == 0 {
			return "无"
		}
		return strings.Join(names, "、")
	}
	return fmt.Errorf("%w\n已恢复：%s\n待处理（含未确认或部分写入，请先核对）：%s", err, list(applied), list(pending))
}

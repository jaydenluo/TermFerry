package service

import (
	"fmt"
	"regexp"
	"strings"
)

type pgRestoreEntry struct {
	id, kind, constraint string
	key                  restoreTableKey
	deps                 []string
}

var pgRestoreLine = regexp.MustCompile(`^(\d+); \d+ \d+ (SEQUENCE OWNED BY|SEQUENCE SET|TABLE DATA|TABLE ATTACH|FK CONSTRAINT|ROW SECURITY|\S+) (\S+) (\S+)(.*)$`)

// Use archive IDs, never pg_restore's name/pattern filter. Preserve original
// TOC order so that defaults, data, sequence values and constraints are phased.
func (p *databaseRestorePlan) indexPostgresTables() error {
	r := p.selection
	entries := []*pgRestoreEntry{}
	ids := map[string]*pgRestoreEntry{}
	invalid := limitedTableRestore("PostgreSQL 归档目录缺少明确的对象或依赖信息")
	for _, line := range strings.Split(p.toc, "\n") {
		if deps, ok := strings.CutPrefix(line, ";\tdepends on:"); ok {
			if len(entries) == 0 {
				return invalid
			}
			last := entries[len(entries)-1]
			last.deps = append(last.deps, strings.Fields(deps)...)
			continue
		}
		if line == "" || line[0] == ';' {
			continue
		}
		m := pgRestoreLine.FindStringSubmatch(line)
		if m == nil || ids[m[1]] != nil {
			return invalid
		}
		e := &pgRestoreEntry{id: m[1], kind: m[2], key: restoreTableKey{m[3], m[4]}}
		// The plain text TOC does not escape spaces between identifiers.
		switch e.kind {
		case "TABLE", "SEQUENCE", "INDEX", "TABLE DATA":
			if len(strings.Fields(m[5])) != 1 {
				return invalid
			}
		case "FK CONSTRAINT", "CONSTRAINT":
			if len(strings.Fields(m[5])) != 2 {
				return invalid
			}
			e.constraint = strings.Fields(m[5])[0]
		}
		entries = append(entries, e)
		ids[e.id] = e
	}
	use := map[string]bool{}
	owners := map[string]restoreTableKey{}
	found := map[restoreTableKey]bool{}
	for _, e := range entries {
		if e.kind != "TABLE" || !r.selected[e.key] {
			continue
		}
		if found[e.key] {
			return invalid
		}
		for _, d := range e.deps {
			if ids[d] == nil || ids[d].kind != "SCHEMA" {
				return limitedTableRestore(e.key.String() + " 依赖其他类型、扩展或分区")
			}
		}
		found[e.key] = true
		use[e.id] = true
		owners[e.id] = e.key
	}
	if len(found) != len(r.tables) {
		return invalid
	}
	for _, e := range entries {
		if e.kind != "SEQUENCE" || len(e.deps) == 0 {
			continue
		}
		for _, d := range e.deps {
			if owner, ok := owners[d]; ok && ids[d].kind == "TABLE" {
				use[e.id] = true
				owners[e.id] = owner
				p.preview.Objects = append(p.preview.Objects, DatabaseBackupObject{Schema: e.key.schema, Name: e.key.name, Kind: "SEQUENCE"})
				p.preview.Warnings = append(p.preview.Warnings, fmt.Sprintf("%s → %s（自有序列）", owner, e.key))
				break
			}
		}
	}
	data := map[restoreTableKey]bool{}
	for _, e := range entries {
		switch e.kind {
		case "TABLE DATA", "SEQUENCE SET", "SEQUENCE OWNED BY":
			if len(e.deps) != 1 {
				return invalid
			}
			owner, ok := owners[e.deps[0]]
			if !ok {
				continue
			}
			if ids[e.deps[0]].key != e.key {
				return invalid
			}
			use[e.id] = true
			if e.kind == "TABLE DATA" {
				data[owner] = true
			}
		case "INDEX", "CONSTRAINT", "DEFAULT", "FK CONSTRAINT", "TRIGGER", "TABLE ATTACH", "POLICY", "ROW SECURITY", "RULE":
			// A foreign key also depends on the referenced table. Only its
			// declaring table may bring the constraint into this restore.
			if e.kind == "FK CONSTRAINT" && !r.selected[e.key] {
				continue
			}
			var owner, ref bool
			for _, d := range e.deps {
				dep := ids[d]
				if dep == nil {
					return invalid
				}
				if dep.kind == "TABLE" {
					if e.kind == "FK CONSTRAINT" && dep.key != e.key {
						r.parents[e.key] = append(r.parents[e.key], dep.key)
						ref = true
					} else if use[d] {
						owner = true
					}
				}
			}
			if !owner {
				if e.kind == "FK CONSTRAINT" {
					return invalid
				}
				continue
			}
			switch e.kind {
			case "FK CONSTRAINT":
				if !ref {
					// Self-references have a dependency on the table's own
					// key. Scoped dumps may instead omit the referenced object.
					for _, d := range e.deps {
						dep := ids[d]
						if dep.kind == "CONSTRAINT" && dep.key == e.key {
							ref = true
							r.parents[e.key] = append(r.parents[e.key], e.key)
						}
					}
					if !ref {
						return limitedTableRestore(e.key.String() + " 缺少外键引用对象")
					}
				}
			case "DEFAULT", "INDEX", "CONSTRAINT":
				if e.kind == "INDEX" {
					r.conflicts = append(r.conflicts, e.key)
				}
				if e.kind == "CONSTRAINT" {
					r.conflicts = append(r.conflicts, restoreTableKey{e.key.schema, e.constraint})
				}
				for _, d := range e.deps {
					if !use[d] {
						return limitedTableRestore(e.key.String() + " 缺少序列或其他依赖")
					}
				}
			default:
				return limitedTableRestore("所选表包含 " + e.kind)
			}
			use[e.id] = true
		}
	}
	var list strings.Builder
	for _, e := range entries {
		if use[e.id] {
			list.WriteString(e.id + ";\n")
		}
	}
	if !p.preview.Manifest.StructureOnly && len(data) != len(r.tables) {
		return invalid
	}
	p.toc = list.String()
	return nil
}

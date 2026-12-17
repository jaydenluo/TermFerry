package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

func (c *dorisHTTPClient) historyScope(profile string) string {
	data, _ := json.Marshal([]any{dorisServerIdentity(c.target), c.front.String(), profile, c.target.profile.Host, c.target.profile.Port, c.target.profile.Username})
	return dorisDigest(data)
}

func (c *dorisHTTPClient) batchHash(database, table, batch string) string {
	data, _ := json.Marshal([]string{dorisServerIdentity(c.target), c.front.String(), database, table, batch})
	return dorisDigest(data)
}

func (s *Service) ListDorisHistory(ctx context.Context, workspace, profile, database, table, batch string) ([]DorisStreamLoadResult, error) {
	ctx, end, c, err := s.dorisHTTP(ctx, workspace, profile)
	if err != nil {
		return nil, err
	}
	defer end()
	return s.dorisHistory(ctx, c.historyScope(profile), database, table, batch)
}

func (s *Service) dorisHistory(ctx context.Context, scope, database, table, batch string) ([]DorisStreamLoadResult, error) {
	rows, err := s.db.SQL().QueryContext(ctx, "SELECT v FROM settings WHERE k GLOB 'database-doris-batch:*'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DorisStreamLoadResult{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var r DorisStreamLoadResult
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		if r.Scope == scope && (database == "" || r.Database == database) && (table == "" || r.Table == table) && strings.Contains(r.BatchID, batch) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, rows.Err()
}

// Resolve stored labels without opening or re-staging the source.
func (s *Service) CheckDorisHistory(ctx context.Context, workspace, profile, database, table, batch string) (DorisStreamLoadResult, error) {
	ctx, end, c, err := s.dorisHTTP(ctx, workspace, profile)
	if err != nil {
		return DorisStreamLoadResult{}, err
	}
	defer end()
	key := "database-doris-batch:" + c.batchHash(database, table, batch)
	lock := s.dataDir + "\x00" + key
	if _, used := dorisBatches.LoadOrStore(lock, true); used {
		return DorisStreamLoadResult{}, fmt.Errorf("此 Doris 批次正在处理")
	}
	defer dorisBatches.Delete(lock)
	r, rev, err := s.readDorisBatchReceipt(key)
	if err != nil {
		return r, err
	}
	if r.Scope != c.historyScope(profile) || len(r.Shards) == 0 {
		return DorisStreamLoadResult{}, fmt.Errorf("找不到此连接的 Doris 批次")
	}
	for i := range r.Shards {
		p := &r.Shards[i]
		if p.State != "NEW" {
			state, err := c.loadState(ctx, database, p.Label)
			if err != nil {
				return r, err
			}
			if p.State == "VISIBLE" && state != "VISIBLE" {
				return r, fmt.Errorf("原标签 %s 当前为 %s，保留已可见回执", p.Label, state)
			}
			p.State = state
		}
		r.summarize(i)
		r.Disposition = classifyDorisLoadState(p.State)
		if p.State != "VISIBLE" {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if r.State == "NEW" {
		r.Disposition = "not-submitted"
	}
	if r.Shards[len(r.Shards)-1].discrepancy() {
		r.Disposition = "visible-with-row-discrepancy"
	}
	return r, s.saveDorisBatchReceipt(key, r, &rev)
}

// Only a confirmed aborted shard and its unsent tail may get new labels.
func (r *DorisStreamLoadResult) inheritVisible(parent DorisStreamLoadResult) (int, error) {
	if parent.Scope != r.Scope || parent.BatchID != r.RetryOf || parent.RetriedBy != "" || parent.Definition != r.Definition || parent.Database != r.Database || parent.Table != r.Table {
		return 0, fmt.Errorf("原批次、连接、表结构或映射不匹配，或已创建重试批次")
	}
	for i, p := range parent.Shards {
		if i >= len(r.Shards) {
			break
		}
		if p.State == "ABORTED" {
			for _, tail := range parent.Shards[i+1:] {
				if tail.State != "NEW" {
					return 0, fmt.Errorf("后续分片已提交，停止重试")
				}
			}
			copy(r.Shards, parent.Shards[:i])
			return i, nil
		}
		next := r.Shards[i]
		if p.State != "VISIBLE" || p.discrepancy() || p.Digest != next.Digest || p.First != next.First || p.Last != next.Last {
			break
		}
	}
	return 0, fmt.Errorf("仅可重试已中止的分片，且成功分片必须保持不变")
}

// Claim a single successor and persist its intent in the same transaction.
func (s *Service) linkDorisRetry(parentKey, rev, key string, child DorisStreamLoadResult) error {
	var parent DorisStreamLoadResult
	if err := json.Unmarshal([]byte(rev), &parent); err != nil {
		return err
	}
	if parent.RetriedBy != "" {
		return fmt.Errorf("原批次已重试")
	}
	parent.RetriedBy = child.BatchID
	before, err := json.Marshal(parent)
	if err != nil {
		return err
	}
	after, err := json.Marshal(child)
	if err != nil {
		return err
	}
	tx, err := s.db.SQL().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE settings SET v=? WHERE k=? AND v=?", string(before), parentKey, rev)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return fmt.Errorf("原批次已变化，请刷新历史")
	}
	if _, err = tx.Exec("INSERT INTO settings(k,v) VALUES(?,?)", key, string(after)); err != nil {
		return err
	}
	return tx.Commit()
}

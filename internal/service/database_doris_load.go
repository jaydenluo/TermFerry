package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type DorisStreamLoadInput struct {
	RetryOf    string `json:"retryOf,omitempty"`
	scan       func(func(map[string]any) error) error
	transfer   *DorisTransferInput
	mapping    []string
	ddl        string
	Database   string           `json:"database"`
	Table      string           `json:"table"`
	BatchID    string           `json:"batchId"`
	Columns    []string         `json:"columns"`
	Rows       []map[string]any `json:"rows"`
	VerifyOnly bool             `json:"verifyOnly"`
}

type DorisStreamLoadResult struct {
	Scope          string           `json:"scope,omitempty"`
	Database       string           `json:"database,omitempty"`
	Table          string           `json:"table,omitempty"`
	CreatedAt      string           `json:"createdAt,omitempty"`
	RetryOf        string           `json:"retryOf,omitempty"`
	RetriedBy      string           `json:"retriedBy,omitempty"`
	Rejections     []DorisRejection `json:"rejections,omitempty"`
	Shards         []DorisShard     `json:"shards,omitempty"`
	Definition     string           `json:"definition,omitempty"`
	Strategy       string           `json:"strategy,omitempty"`
	Mapping        string           `json:"mapping,omitempty"`
	PreviewToken   string           `json:"previewToken,omitempty"`
	ExpectedDigest string           `json:"expectedDigest,omitempty"`
	ActualDigest   string           `json:"actualDigest,omitempty"`
	BatchID        string           `json:"batchId"`
	Label          string           `json:"label"`
	Digest         string           `json:"digest"`
	TableModel     string           `json:"tableModel"`
	State          string           `json:"state"`
	Status         string           `json:"status"`
	Disposition    string           `json:"disposition"`
	InputRows      int              `json:"inputRows"`
	TotalRows      int64            `json:"totalRows"`
	LoadedRows     int64            `json:"loadedRows"`
	Filtered       int64            `json:"filtered"`
	Unselected     int64            `json:"unselected"`
	Diagnostic     string           `json:"diagnostic"`
	ErrorURL       string           `json:"errorUrl"`
}

type DorisStreamLoadProbe struct {
	SQL     bool   `json:"sql"`
	FE      bool   `json:"fe"`
	BE      bool   `json:"be"`
	FEURL   string `json:"feUrl"`
	BEURL   string `json:"beUrl"`
	Message string `json:"message"`
}

type dorisLoadReply struct {
	Status       string `json:"Status"`
	Message      string `json:"Message"`
	TotalRows    int64  `json:"NumberTotalRows"`
	LoadedRows   int64  `json:"NumberLoadedRows"`
	FilteredRows int64  `json:"NumberFilteredRows"`
	Unselected   int64  `json:"NumberUnselectedRows"`
	ErrorURL     string `json:"ErrorURL"`
}

var (
	dorisBatchID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	dorisLabel   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	dorisBatches sync.Map
)

const dorisMaxBatchBytes = 16 << 20

func (s *Service) dorisHTTP(ctx context.Context, workspaceID, profileID string) (context.Context, func(), *dorisHTTPClient, error) {
	target, err := s.databaseBackupTarget(workspaceID, profileID)
	if err != nil {
		return ctx, nil, nil, err
	}
	if target.profile.Engine != DatabaseDoris {
		return ctx, nil, nil, fmt.Errorf("请选择 Doris 连接")
	}
	// HTTP Basic does not support colons in the account name.
	if strings.Contains(target.profile.Username, ":") {
		return ctx, nil, nil, fmt.Errorf("Doris 导入用户名不能包含冒号")
	}
	client, err := newDorisHTTPClient(target)
	if err != nil {
		return ctx, nil, nil, err
	}
	ctx, cancel := withDatabaseLifetime(ctx, target.lifetime)
	return ctx, cancel, client, nil
}

func (s *Service) GetDorisLoadState(ctx context.Context, workspaceID, profileID, database, label string) (string, error) {
	if !dorisObjectName(database) || !dorisLabel.MatchString(label) {
		return "", fmt.Errorf("Doris 数据库或批次标签无效")
	}
	ctx, cancel, client, err := s.dorisHTTP(ctx, workspaceID, profileID)
	if err != nil {
		return "", err
	}
	defer cancel()
	return client.loadState(ctx, database, label)
}

func (s *Service) ProbeDorisStreamLoad(ctx context.Context, workspaceID, profileID, database, table string) (DorisStreamLoadProbe, error) {
	probe := DorisStreamLoadProbe{}
	if _, err := s.GetDorisTable(ctx, workspaceID, profileID, database, table); err != nil {
		probe.Message = err.Error()
		return probe, nil
	}
	probe.SQL = true
	ctx, cancel, client, err := s.dorisHTTP(ctx, workspaceID, profileID)
	if err != nil {
		probe.Message = err.Error()
		return probe, nil
	}
	defer cancel()
	return client.probe(ctx, database, table)
}

func (client *dorisHTTPClient) probe(ctx context.Context, database, table string) (DorisStreamLoadProbe, error) {
	probe := DorisStreamLoadProbe{SQL: true, FEURL: client.front.String()}
	probeCtx, finish := context.WithTimeout(ctx, 25*time.Second)
	defer finish()
	target := client.endpoint("api", database, table, "_stream_load")
	headers := map[string]string{"Expect": "100-continue"}
	// Stream Load checks valid authorization before redirecting a request. An
	// empty body and no load label keep this probe separate from any batch.
	response, err := client.request(probeCtx, http.MethodPut, target, nil, headers)
	if err != nil {
		probe.Message = fmt.Sprintf("Doris FE HTTP 入口不可达，请检查 FE 地址、端口和 SSH 转发: %v", err)
		return probe, nil
	}
	_ = response.Body.Close()
	probe.FE = true
	to, err := client.redirect(response, target)
	if err != nil {
		probe.Message = err.Error() + "，请检查 FE 授权和 BE 允许列表"
		return probe, nil
	}
	probe.BEURL = to.Scheme + "://" + to.Host
	// HEAD probes the redirect target without sending a load or credentials.
	request, err := http.NewRequestWithContext(probeCtx, http.MethodHead, probe.BEURL, nil)
	if err != nil {
		return probe, err
	}
	backend, err := client.client.Do(request)
	if err != nil {
		probe.Message = fmt.Sprintf("Doris BE 导入节点不可达，请检查 BE 端口和 SSH 网络: %v", err)
		return probe, nil
	}
	_ = backend.Body.Close()
	if backend.StatusCode >= 500 {
		probe.Message = fmt.Sprintf("Doris BE HTTP %d，请检查节点服务和端口", backend.StatusCode)
		return probe, nil
	}
	probe.BE = true
	return probe, nil
}

func encodeDorisRow(table DorisTable, columns []string, row map[string]any, keys map[string]bool, line int) ([]byte, error) {
	if len(row) != len(columns) {
		return nil, fmt.Errorf("Doris 第 %d 行的列数不匹配", line)
	}
	for _, column := range columns {
		if _, found := row[column]; !found {
			return nil, fmt.Errorf("Doris 第 %d 行缺少列 %s", line, column)
		}
	}
	if table.Model == "unique" && keys != nil {
		values := make([]any, 0, len(table.Keys))
		for _, key := range table.Keys {
			value := row[key]
			if value == nil {
				return nil, fmt.Errorf("Doris 第 %d 行的 Unique Key 为 NULL", line)
			}
			// Doris may coerce JSON numbers and strings to the same key.
			text := fmt.Sprint(value)
			for _, column := range table.Columns {
				if column.Name == key {
					if normalized, err := dorisScalar(column, text); err == nil {
						text = normalized
					}
					break
				}
			}
			values = append(values, text)
		}
		key, err := json.Marshal(values)
		if err != nil {
			return nil, err
		}
		if keys[string(key)] {
			return nil, fmt.Errorf("Doris 第 %d 行与同批数据的 Unique Key 重复", line)
		}
		keys[string(key)] = true
	}
	entry, err := json.Marshal(row)
	if err != nil {
		return nil, fmt.Errorf("Doris 第 %d 行无法编码: %w", line, err)
	}
	return entry, nil
}

func dorisDigest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (s *Service) ApplyDorisStreamLoad(ctx context.Context, workspaceID, profileID string, input DorisStreamLoadInput) (DorisStreamLoadResult, error) {
	result := DorisStreamLoadResult{BatchID: input.BatchID, InputRows: len(input.Rows), State: "UNKNOWN"}
	if !dorisBatchID.MatchString(input.BatchID) {
		return result, fmt.Errorf("请为 Doris 导入提供有效的批次 ID")
	}
	meta, err := s.GetDorisTable(ctx, workspaceID, profileID, input.Database, input.Table)
	if err != nil {
		return result, err
	}
	if input.transfer != nil && input.ddl != meta.DDL {
		return result, fmt.Errorf("Doris 表结构已变化，请重新预检")
	}
	snapshot, err := stageDorisRows(ctx, meta, input)
	if err != nil {
		return result, err
	}
	defer snapshot.close()
	ctx, cancel, client, err := s.dorisHTTP(ctx, workspaceID, profileID)
	if err != nil {
		return result, err
	}
	defer cancel()
	if client.target.profile.ReadOnly && !input.VerifyOnly && (input.transfer == nil || snapshot.plan == nil || !input.transfer.PreflightOnly) {
		return result, errDatabaseProfileReadOnly
	}
	identityHash := client.batchHash(input.Database, input.Table, input.BatchID)
	result.Scope, result.Database, result.Table = client.historyScope(profileID), input.Database, input.Table
	result.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	result.Label, result.TableModel = "termferry_"+identityHash[:40], meta.Model
	result.InputRows = snapshot.parts[len(snapshot.parts)-1].Last
	result.Shards = append([]DorisShard(nil), snapshot.parts...)
	result.Digest = snapshot.parts[0].Digest
	if len(result.Shards) > 1 {
		manifest, _ := json.Marshal(snapshot.parts)
		result.Digest = dorisDigest(manifest)
	}
	partitions, err := dorisRestorePartitionSignature(meta)
	if err != nil {
		return result, err
	}
	definition, _ := json.Marshal([]any{meta.DDL, partitions, input.Columns, input.mapping})
	result.Definition = dorisDigest(definition)
	for i := range result.Shards {
		result.Shards[i].Label = result.Label
		if i > 0 {
			result.Shards[i].Label += "_" + strconv.Itoa(i+1)
		}
	}
	key := "database-doris-batch:" + identityHash
	if _, used := dorisBatches.LoadOrStore(s.dataDir+"\x00"+key, true); used {
		return result, fmt.Errorf("此 Doris 批次正在处理")
	}
	defer dorisBatches.Delete(s.dataDir + "\x00" + key)
	previous, revision, err := s.readDorisBatchReceipt(key)
	if err != nil {
		return result, err
	}
	if previous.Scope != "" && previous.Scope != result.Scope {
		return result, fmt.Errorf("批次属于另一连接")
	}
	if previous.CreatedAt != "" {
		result.CreatedAt = previous.CreatedAt
	}
	result.RetryOf, result.RetriedBy = previous.RetryOf, previous.RetriedBy
	result.Diagnostic, result.ErrorURL, result.Rejections = previous.Diagnostic, previous.ErrorURL, previous.Rejections
	if previous.RetriedBy != "" && !input.VerifyOnly {
		return result, fmt.Errorf("原批次已关联重试批次 %s", previous.RetriedBy)
	}
	if previous.Digest != "" && previous.Digest != result.Digest {
		return result, fmt.Errorf("此 Doris 批次 ID 已用于不同数据")
	}
	if previous.Definition != "" && previous.Definition != result.Definition {
		return result, fmt.Errorf("Doris 表结构或映射已变化，已停止续传")
	}
	plan := snapshot.plan
	var target *sql.DB
	if plan != nil {
		var lifetime context.Context
		target, lifetime, _, err = s.DatabaseSession(workspaceID, profileID, input.Database)
		if err != nil {
			return result, err
		}
		if lifetime != client.target.lifetime {
			return result, fmt.Errorf("Doris 连接已变化，请重新预检")
		}
		result.Strategy = plan.strategy + " · " + strings.Join(meta.Keys, ", ") + " · " + meta.Distribution
		result.Mapping = strings.Join(input.mapping, "\n")
		result.ExpectedDigest = previous.ExpectedDigest
	}
	verify := func() (DorisStreamLoadResult, error) {
		if plan != nil {
			if err := plan.verify(ctx, target, &result); err != nil {
				result.Disposition = "visible-unverified"
				result.Diagnostic = "批次已可见，请勿重写。" + err.Error()
			}
		}
		return result, nil
	}
	// Old single-load receipts have no shard list. Their original label and
	// payload digest are unchanged, including after an interrupted submission.
	if previous.Digest != "" {
		if len(previous.Shards) == 0 {
			if len(result.Shards) != 1 || previous.Label != result.Label {
				return result, fmt.Errorf("Doris 旧批次标签不匹配")
			}
			p := &result.Shards[0]
			p.State, p.Status, p.TotalRows, p.LoadedRows, p.Filtered, p.Unselected = previous.State, previous.Status, previous.TotalRows, previous.LoadedRows, previous.Filtered, previous.Unselected
		} else {
			if len(previous.Shards) != len(result.Shards) {
				return result, fmt.Errorf("Doris 分片数量不匹配")
			}
			for i, p := range previous.Shards {
				want := result.Shards[i]
				if (p.Label != want.Label && !(previous.RetryOf != "" && p.State == "VISIBLE")) || p.Digest != want.Digest || p.First != want.First || p.Last != want.Last || p.Bytes != want.Bytes {
					return result, fmt.Errorf("Doris 分片 %d 与回执不匹配", i+1)
				}
				result.Shards[i] = p
			}
		}
	}
	start := 0
	var parentKey, parentRevision string
	if input.RetryOf != "" && revision != "" && input.RetryOf != previous.RetryOf {
		return result, fmt.Errorf("重试需要新批次 ID")
	}
	if input.RetryOf != "" && revision == "" && !input.VerifyOnly {
		if input.RetryOf == input.BatchID {
			return result, fmt.Errorf("重试需要新批次 ID")
		}
		result.RetryOf = input.RetryOf
		parentKey = "database-doris-batch:" + client.batchHash(input.Database, input.Table, result.RetryOf)
		parent, raw, err := s.readDorisBatchReceipt(parentKey)
		if err != nil {
			return result, err
		}
		parentRevision = raw
		start, err = result.inheritVisible(parent)
		if err != nil {
			return result, err
		}
		for i, p := range parent.Shards[:start+1] {
			state, err := client.loadState(ctx, input.Database, p.Label)
			if err != nil {
				return result, err
			}
			if state != p.State {
				return result, fmt.Errorf("原分片 %d 状态已变化，请核对原标签", i+1)
			}
		}
		result.Label = result.Shards[start].Label
	}
	if previous.Digest != "" || input.VerifyOnly {
		for i := range result.Shards {
			p := &result.Shards[i]
			result.Label = p.Label
			if previous.Digest != "" && p.State == "NEW" {
				result.State, result.Status, result.Disposition = "NEW", "", "not-submitted"
				break
			}
			state, lookupErr := client.loadState(ctx, input.Database, p.Label)
			if state == "ABORTED" && p.State == "VISIBLE" {
				return result, fmt.Errorf("Doris 已可见分片状态冲突，停止重放")
			}
			// Never forget a confirmed commit when the FE temporarily loses its history.
			knownVisible := p.State == "VISIBLE"
			p.State = state
			result.summarize(i)
			if knownVisible && state != "VISIBLE" {
				p.State = "VISIBLE"
				result.Disposition = classifyDorisLoadState(state)
				return result, lookupErr
			}
			result.Disposition = classifyDorisLoadState(state)
			if previous.Digest != "" && (previous.Scope == "" || len(previous.Shards) == 0 || previous.Shards[i].State != state) {
				lookupErr = errors.Join(lookupErr, s.saveDorisBatchReceipt(key, result, &revision))
			}
			if lookupErr != nil {
				return result, lookupErr
			}
			if state == "ABORTED" {
				if !input.VerifyOnly && (plan != nil || previous.RetryOf != "") {
					return result, fmt.Errorf("请从导入历史创建关联重试批次")
				}
				break
			}
			if state != "VISIBLE" {
				return result, nil
			}
			if p.discrepancy() {
				result.Disposition = "visible-with-row-discrepancy"
				return result, fmt.Errorf("Doris 已提交分片 %s 行数不一致", p.Label)
			}
			start++
		}
		if start == len(result.Shards) {
			return verify()
		}
		if input.VerifyOnly {
			return result, nil
		}
	}
	if plan != nil {
		probe, err := client.probe(ctx, input.Database, input.Table)
		if err != nil {
			return result, err
		}
		if !probe.SQL || !probe.FE || !probe.BE {
			return result, fmt.Errorf("导入链路预检失败: %s", probe.Message)
		}
		predicted, err := plan.predict(ctx, target, snapshot, start)
		if err != nil {
			return result, err
		}
		if start > 0 && parentKey == "" && predicted != previous.ExpectedDigest {
			return result, fmt.Errorf("Doris 已写入分片或目标数据发生变化，已停止续传")
		}
		result.ExpectedDigest = predicted
		token, _ := json.Marshal([]any{workspaceID, profileID, identityHash, result.RetryOf, input.transfer.Source, input.mapping, result.Definition, result.Digest, result.ExpectedDigest})
		result.PreviewToken = dorisDigest(token)
		if input.transfer.PreviewToken != "" && input.transfer.PreviewToken != result.PreviewToken {
			return result, fmt.Errorf("源数据、映射或目标已变化，请重新预检")
		}
		if input.transfer.PreflightOnly {
			result.State = "READY"
			result.Disposition = ""
			return result, nil
		}
	}
	if parentKey != "" {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := s.linkDorisRetry(parentKey, parentRevision, key, result); err != nil {
			return result, err
		}
		raw, _ := json.Marshal(result)
		revision = string(raw)
	} else if previous.Digest == "" {
		if err := s.saveDorisBatchReceipt(key, result, &revision); err != nil {
			return result, err
		}
	}
	for i := start; i < len(result.Shards); i++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		{
			fresh, err := s.GetDorisTable(ctx, workspaceID, profileID, input.Database, input.Table)
			if err != nil {
				return result, err
			}
			signature, err := dorisRestorePartitionSignature(fresh)
			if err != nil || signature != partitions || fresh.DDL != meta.DDL {
				return result, fmt.Errorf("Doris 表结构或分区已变化，请重新预检")
			}
		}
		payload, err := snapshot.payload(i)
		if err != nil {
			return result, err
		}
		p := &result.Shards[i]
		// Persist intent first. UNKNOWN can never be interpreted as unsent.
		label := p.Label
		*p = snapshot.parts[i]
		p.Label = label
		p.State = "UNKNOWN"
		result.summarize(i)
		result.Rejections = nil
		result.Disposition, result.Diagnostic, result.ErrorURL = "unknown", "", ""
		if err := s.saveDorisBatchReceipt(key, result, &revision); err != nil {
			return result, err
		}
		reply, sendErr := client.streamLoad(ctx, input.Database, input.Table, p.Label, payload)
		if sendErr == nil {
			p.Status, p.TotalRows, p.LoadedRows, p.Filtered, p.Unselected = reply.Status, reply.TotalRows, reply.LoadedRows, reply.FilteredRows, reply.Unselected
			reason, _, _ := strings.Cut(reply.Message, "src line:")
			result.Diagnostic = sanitizeDorisText(reason, client.target.password)
			result.ErrorURL = sanitizeDorisText(reply.ErrorURL, client.target.password)
			if reply.ErrorURL != "" || reply.FilteredRows > 0 || reply.Status == "Fail" {
				result.Rejections = client.rejectDetails(ctx, reply, payload, p.First)
			}
		} else {
			result.Diagnostic = sanitizeDorisText(sendErr.Error(), client.target.password)
		}
		if sendErr == nil && reply.Status == "Success" {
			p.State = "VISIBLE"
		} else if ctx.Err() == nil {
			var lookupErr error
			p.State, lookupErr = client.loadState(ctx, input.Database, p.Label)
			sendErr = errors.Join(sendErr, lookupErr)
		}
		result.summarize(i)
		result.Disposition = classifyDorisLoadState(p.State)
		if p.State == "VISIBLE" {
			result.Disposition = "visible"
			sendErr = nil
		}
		if p.discrepancy() {
			result.Disposition = "visible-with-row-discrepancy"
			sendErr = fmt.Errorf("Doris 可见分片 %s 行数不一致", p.Label)
		}
		if strings.EqualFold(p.Status, "fail") || strings.EqualFold(p.Status, "failed") {
			sendErr = fmt.Errorf("Doris 拒绝导入分片 %s", p.Label)
		}
		if err := errors.Join(sendErr, s.saveDorisBatchReceipt(key, result, &revision)); err != nil || p.State != "VISIBLE" {
			return result, err
		}
	}
	return verify()
}

func (p DorisShard) discrepancy() bool {
	n := int64(p.Last - p.First + 1)
	return p.State == "VISIBLE" && (p.Status == "Success" || strings.EqualFold(p.Status, "Publish Timeout") && p.TotalRows > 0) && (p.Filtered != 0 || p.Unselected != 0 || p.LoadedRows != n || p.TotalRows != n)
}

func (r *DorisStreamLoadResult) summarize(i int) {
	p := r.Shards[i]
	r.Label, r.State, r.Status = p.Label, p.State, p.Status
	r.TotalRows, r.LoadedRows, r.Filtered, r.Unselected = 0, 0, 0, 0
	for _, part := range r.Shards[:i+1] {
		r.TotalRows += part.TotalRows
		r.LoadedRows += part.LoadedRows
		r.Filtered += part.Filtered
		r.Unselected += part.Unselected
	}
}

func dorisServerIdentity(target databaseBackupTarget) string {
	if target.profile.Transport == "direct" {
		return "direct|" + target.profile.Host + "|" + strconv.Itoa(target.profile.Port)
	}
	return target.workspace.serverID + "|" + target.workspace.hostKey
}

func (s *Service) readDorisBatchReceipt(key string) (DorisStreamLoadResult, string, error) {
	var raw string
	var result DorisStreamLoadResult
	err := s.db.SQL().QueryRow("SELECT v FROM settings WHERE k=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, "", nil
	}
	if err != nil {
		return result, "", err
	}
	err = json.Unmarshal([]byte(raw), &result)
	return result, raw, err
}

// Compare the exact prior receipt, including legacy JSON. A second process
// cannot roll a submitted shard back to NEW with a stale snapshot.
func (s *Service) saveDorisBatchReceipt(key string, result DorisStreamLoadResult, revision *string) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var response sql.Result
	if *revision == "" {
		response, err = s.db.SQL().Exec("INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING", key, string(data))
	} else {
		response, err = s.db.SQL().Exec("UPDATE settings SET v=? WHERE k=? AND v=?", string(data), key, *revision)
	}
	if err != nil {
		return err
	}
	n, err := response.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("另一任务已处理此 Doris 批次，请重新获取批次状态")
	}
	*revision = string(data)
	return nil
}

func classifyDorisLoadState(state string) string {
	switch state {
	case "VISIBLE":
		return "already-visible"
	case "PREPARE", "PRECOMMITTED", "COMMITTED":
		return "pending"
	case "ABORTED":
		return "aborted"
	default:
		return "unknown"
	}
}

func sanitizeDorisText(value, password string) string {
	if password != "" {
		value = strings.ReplaceAll(value, password, "[redacted]")
	}
	if len(value) > 4096 {
		value = value[:4096]
	}
	return strings.ToValidUTF8(value, "�")
}

func (client *dorisHTTPClient) streamLoad(ctx context.Context, database, table, label string, payload []byte) (dorisLoadReply, error) {
	target := client.endpoint("api", database, table, "_stream_load")
	headers := map[string]string{
		"Expect": "100-continue", "Content-Type": "application/json", "format": "json", "strip_outer_array": "true",
		"label": label, "strict_mode": "true", "max_filter_ratio": "0", "timeout": "60", "group_commit": "off_mode",
	}
	response, err := client.request(ctx, http.MethodPut, target, payload, headers)
	if err != nil {
		return dorisLoadReply{}, fmt.Errorf("Doris FE HTTP 导入请求失败: %w", err)
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		to, err := client.redirect(response, target)
		_ = response.Body.Close()
		if err != nil {
			return dorisLoadReply{}, err
		}
		response, err = client.request(ctx, http.MethodPut, to, payload, headers)
		if err != nil {
			return dorisLoadReply{}, fmt.Errorf("Doris BE 导入节点请求失败: %w", err)
		}
	}
	var reply dorisLoadReply
	err = decodeDorisHTTP(response, &reply)
	return reply, err
}

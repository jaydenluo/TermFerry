package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type DatabaseViewInput struct {
	ConnectionID string `json:"connectionId"`
	Database     string `json:"database"`
	Schema       string `json:"schema"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
}

type DatabaseView struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	OID        string `json:"oid"`
	Owner      string `json:"owner"`
	Tablespace string `json:"tablespace"`
	Fillfactor string `json:"fillfactor"`
	ACL        string `json:"acl"`
	Comment    string `json:"comment"`
	Security   string `json:"security"`
	Populated  bool   `json:"populated"`
}

type DatabaseViewDetail struct {
	View            *DatabaseView `json:"view,omitempty"`
	Definition      string        `json:"definition"`
	DDL             string        `json:"ddl"`
	Extension       string        `json:"extension"`
	Version         string        `json:"version"`
	Rules           []string      `json:"rules"`
	Concurrent      bool          `json:"concurrent"`
	SecurityBarrier bool          `json:"securityBarrier"`
	CheckOption     string        `json:"checkOption"`
}

type DatabaseViewChange struct {
	Target          DatabaseViewInput `json:"target"`
	Action          string            `json:"action"`
	Definition      string            `json:"definition"`
	Comment         string            `json:"comment"`
	Version         string            `json:"version"`
	Token           string            `json:"token"`
	Fillfactor      string            `json:"fillfactor"`
	CheckOption     string            `json:"checkOption"`
	WithData        bool              `json:"withData"`
	Concurrent      bool              `json:"concurrent"`
	SecurityBarrier bool              `json:"securityBarrier"`
}

type DatabaseViewPlan struct {
	SQL   string `json:"sql"`
	Token string `json:"token"`
}

const (
	ordinaryView     = "VIEW"
	materializedView = "MATERIALIZED VIEW"
)

func validateViewTarget(engine string, input DatabaseViewInput, listing bool) error {
	if engine != DatabasePostgres && !isMySQLDatabase(engine) {
		return errors.New("此连接不支持视图管理")
	}
	if input.Database == "" || (input.Kind != ordinaryView && (input.Kind != materializedView || engine != DatabasePostgres)) {
		return errors.New("请选择目标数据库及视图类型")
	}
	names := []string{input.Schema}
	if !listing {
		names = append(names, input.Name)
	}
	for _, name := range names {
		if name == "" || strings.ContainsRune(name, 0) || !utf8.ValidString(name) ||
			engine == DatabasePostgres && len(name) > 63 || isMySQLDatabase(engine) && utf8.RuneCountInString(name) > 64 {
			return errors.New("视图名称或 Schema 无效")
		}
	}
	return nil
}

func (s *Service) ListDatabaseViews(ctx context.Context, workspaceID string, input DatabaseViewInput) ([]DatabaseView, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) ([]DatabaseView, error) {
		if err := validateViewTarget(engine, input, true); err != nil {
			return nil, err
		}
		if isMySQLDatabase(engine) {
			return listMySQLViews(ctx, tx, engine, input)
		}
		return listPostgresViews(ctx, tx, input)
	})
}

func (s *Service) GetDatabaseView(ctx context.Context, workspaceID string, input DatabaseViewInput) (DatabaseViewDetail, error) {
	return databaseRead(ctx, s, workspaceID, input.ConnectionID, input.Database, databaseReadShared, func(ctx context.Context, tx databaseReader, engine string) (DatabaseViewDetail, error) {
		if err := validateViewTarget(engine, input, false); err != nil {
			return DatabaseViewDetail{}, err
		}
		if isMySQLDatabase(engine) {
			return readMySQLView(ctx, tx, engine, input)
		}
		state, err := readPostgresView(ctx, tx, input)
		return state.detail, err
	})
}

func (s *Service) ChangeDatabaseView(ctx context.Context, workspaceID string, input DatabaseViewChange, apply bool) (plan DatabaseViewPlan, err error) {
	target := input.Target
	db, life, engine, err := s.databaseTargetSession(workspaceID, target.ConnectionID, target.Database, apply)
	if err != nil {
		return plan, err
	}
	if err = validateViewTarget(engine, target, false); err != nil {
		return plan, err
	}
	if len(input.Comment)+len(input.Definition) > databaseMaxSQLBytes || strings.ContainsRune(input.Comment, 0) || strings.ContainsRune(input.Definition, 0) {
		return plan, errors.New("视图定义和注释不能包含空字符或超过 1 MiB")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stop := context.AfterFunc(life, cancel)
	defer stop()
	if life.Err() != nil {
		return plan, context.Canceled
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return plan, err
	}
	defer func() {
		// Materialization can invoke user functions with session-level side effects.
		if apply {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()
	scope := designHash(workspaceID, fmt.Sprintf("%p", db), engine)
	if isMySQLDatabase(engine) {
		return changeMySQLView(ctx, conn, engine, input, apply, scope)
	}
	return changePostgresView(ctx, conn, input, apply, scope)
}

func databaseViewQuery(source, engine, mysqlMode string, backslash bool) (string, error) {
	if err := validateDatabaseReadSQL(source, engine, mysqlMode); err != nil {
		return "", errors.New("视图定义只允许一条 SELECT 或 WITH 查询")
	}
	spans := splitDatabaseSQL(source, engine, mysqlMode, backslash)
	if len(spans) != 1 {
		return "", errors.New("视图定义只允许一条 SELECT 或 WITH 查询")
	}
	span := spans[0]
	end := span.first
	for end < span.end && isDatabaseSQLWordByte(source[end]) {
		end++
	}
	first := source[span.first:end]
	if !strings.EqualFold(first, "select") && !strings.EqualFold(first, "with") {
		return "", errors.New("视图定义只允许一条 SELECT 或 WITH 查询")
	}
	return strings.TrimSpace(source[span.start:span.end]), nil
}

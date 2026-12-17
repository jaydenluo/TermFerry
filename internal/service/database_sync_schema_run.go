package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/go-sql-driver/mysql"
)

func (s *Service) runDatabaseSyncSchema(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord) error {
	if len(record.Job.DDL) == 0 {
		record.Job.Status = "complete"
		return nil
	}
	if record.Job.Engine == DatabasePostgres {
		return s.runPostgresSyncDDL(ctx, source, target, record)
	}
	return s.runMySQLSyncDDL(ctx, source, target, record)
}

func (s *Service) runPostgresSyncDDL(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord) error {
	sourceTx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return pauseDatabaseSyncSchema(&record.Job, err)
	}
	defer sourceTx.Rollback()
	targetTx, err := target.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return pauseDatabaseSyncSchema(&record.Job, err)
	}
	defer targetTx.Rollback()
	for _, tx := range []*sql.Tx{sourceTx, targetTx} {
		if err := databaseSyncSetUTC(ctx, tx, record.Job.Engine); err != nil {
			return pauseDatabaseSyncSchema(&record.Job, err)
		}
	}
	if _, err := targetTx.ExecContext(ctx, "LOCK TABLE "+databaseSyncQualified(record.Job.Engine, record.Job.Target)+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		return pauseDatabaseSyncSchema(&record.Job, err)
	}
	state, err := databaseSyncSchemaState(ctx, sourceTx, targetTx, record)
	if err != nil {
		return setDatabaseSchemaError(&record.Job, err)
	}
	applied := 0
	for _, name := range record.SchemaColumns {
		if state[name] {
			applied++
		}
	}
	if applied == len(record.SchemaColumns) && databaseDDLUnconfirmed(record.Job.Batches[0].Status) {
		setDatabaseDDLStatuses(&record.Job, "verified")
		record.Job.Status = "complete"
		return nil
	}
	if applied != 0 {
		return setDatabaseSchemaError(&record.Job, errDatabaseSyncConflict)
	}
	for i, statement := range record.Job.DDL {
		if _, err := targetTx.ExecContext(ctx, statement); err != nil {
			if ctx.Err() != nil {
				return pauseDatabaseSyncSchema(&record.Job, ctx.Err())
			}
			setDatabaseSpecialSyncStatus(&record.Job, &record.Job.Batches[i], "failed", err)
			return nil
		}
	}
	state, err = databaseSyncSchemaState(ctx, sourceTx, targetTx, record)
	if err != nil || len(state) != len(record.SchemaColumns) {
		return setDatabaseSchemaError(&record.Job, errors.Join(errDatabaseSyncConflict, err))
	}
	setDatabaseDDLStatuses(&record.Job, "applying")
	if err := s.saveDatabaseSync(*record); err != nil {
		return err
	}
	if err := targetTx.Commit(); err != nil {
		setDatabaseDDLStatuses(&record.Job, "unknown")
		return pauseDatabaseSyncSchema(&record.Job, fmt.Errorf("DDL 提交状态未知: %w", err))
	}
	setDatabaseDDLStatuses(&record.Job, "committed")
	record.Job.Status = "complete"
	return nil
}

func (s *Service) runMySQLSyncDDL(ctx context.Context, source, target *sql.DB, record *databaseSyncRecord) error {
	sourceTx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return pauseDatabaseSyncSchema(&record.Job, err)
	}
	defer sourceTx.Rollback()
	readState := func() (map[string]bool, error) {
		targetTx, err := target.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer targetTx.Rollback()
		return databaseSyncSchemaState(ctx, sourceTx, targetTx, record)
	}
	for i, statement := range record.Job.DDL {
		state, err := readState()
		if err != nil {
			return setDatabaseSchemaError(&record.Job, err)
		}
		batch := &record.Job.Batches[i]
		column := record.SchemaColumns[i]
		if !databaseSyncSchemaMatchesJournal(record, state, i) {
			return setDatabaseSchemaError(&record.Job, errDatabaseSyncConflict)
		}
		if state[column] && databaseDDLUnconfirmed(batch.Status) {
			setDatabaseSpecialSyncStatus(&record.Job, batch, "verified", nil)
		} else if !state[column] {
			setDatabaseSpecialSyncStatus(&record.Job, batch, "applying", nil)
			record.Job.Status = "running"
			if err := s.saveDatabaseSync(*record); err != nil {
				return err
			}
			_, applyErr := target.ExecContext(ctx, statement)
			verified, verifyErr := readState()
			switch {
			case verifyErr == nil && verified[column] && databaseSyncSchemaMatchesJournal(record, verified, i):
				status := "committed"
				if applyErr != nil {
					status = "verified"
				}
				setDatabaseSpecialSyncStatus(&record.Job, batch, status, nil)
			case verifyErr != nil:
				setDatabaseSpecialSyncStatus(&record.Job, batch, "unknown", errors.Join(applyErr, verifyErr))
				return nil
			default:
				var databaseErr *mysql.MySQLError
				if errors.As(applyErr, &databaseErr) {
					setDatabaseSpecialSyncStatus(&record.Job, batch, "failed", applyErr)
				} else {
					setDatabaseSpecialSyncStatus(&record.Job, batch, "unknown", errors.Join(applyErr, errDatabaseSyncConflict))
				}
				return nil
			}
		}
		if err := s.saveDatabaseSync(*record); err != nil {
			return err
		}
	}
	record.Job.Status = "complete"
	return nil
}

func databaseSyncSchemaMatchesJournal(record *databaseSyncRecord, state map[string]bool, current int) bool {
	for i, batch := range record.Job.Batches {
		exists := state[record.SchemaColumns[i]]
		switch {
		case batch.Status == "committed" || batch.Status == "verified":
			if !exists {
				return false
			}
		case i == current && databaseDDLUnconfirmed(batch.Status):
		case exists:
			return false
		}
	}
	return true
}

func databaseDDLUnconfirmed(status string) bool {
	return status == "applying" || status == "unknown"
}

func setDatabaseDDLStatuses(job *DatabaseSyncJob, status string) {
	for i := range job.Batches {
		job.Batches[i].Status = status
		job.Batches[i].Error = ""
	}
}

func setDatabaseSchemaError(job *DatabaseSyncJob, err error) error {
	if errors.Is(err, errDatabaseSyncConflict) {
		job.Status = "conflict"
		job.Error = err.Error()
		return nil
	}
	return pauseDatabaseSyncSchema(job, err)
}

func pauseDatabaseSyncSchema(job *DatabaseSyncJob, err error) error {
	job.Status = "paused"
	job.Error = err.Error()
	return nil
}

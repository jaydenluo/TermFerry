package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// TeamStore is the service operator's database. It has no access to a desktop database.
type TeamStore struct{ db *sql.DB }

const teamSchema = `
CREATE TABLE team_owner (id TEXT PRIMARY KEY);
CREATE TABLE team_projects (
    id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, separation INTEGER NOT NULL DEFAULT 0, policy_version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE team_members (
    project TEXT NOT NULL REFERENCES team_projects(id), id TEXT NOT NULL, name TEXT NOT NULL,
    permissions INTEGER NOT NULL, version INTEGER NOT NULL, PRIMARY KEY (project, id)
);
CREATE INDEX team_members_actor ON team_members(id);
CREATE TABLE team_knowledge (
    project TEXT NOT NULL REFERENCES team_projects(id), id TEXT NOT NULL, revision INTEGER NOT NULL,
    title TEXT NOT NULL, summary TEXT NOT NULL, active INTEGER NOT NULL, PRIMARY KEY (project, id)
);
CREATE TABLE team_proposals (
    id TEXT PRIMARY KEY, project TEXT NOT NULL REFERENCES team_projects(id), target TEXT NOT NULL, revision INTEGER NOT NULL,
    title TEXT NOT NULL, summary TEXT NOT NULL, requester TEXT NOT NULL, requester_version INTEGER NOT NULL,
    approver TEXT NOT NULL DEFAULT '', approver_version INTEGER NOT NULL DEFAULT 0, policy_version INTEGER NOT NULL,
    expires INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'pending'
);
CREATE INDEX team_proposals_project ON team_proposals(project, status, expires, target);
CREATE TABLE team_requests (actor TEXT NOT NULL, nonce TEXT NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY(actor, nonce));
CREATE INDEX team_requests_expiry ON team_requests(expires);
CREATE TABLE team_audit (
    id INTEGER PRIMARY KEY, project TEXT NOT NULL REFERENCES team_projects(id), actor TEXT NOT NULL, action TEXT NOT NULL,
    target TEXT NOT NULL, proposal TEXT NOT NULL, revision INTEGER NOT NULL, result TEXT NOT NULL, time INTEGER NOT NULL
);
CREATE INDEX team_audit_project_actor ON team_audit(project, actor, id);
CREATE INDEX team_audit_project_time ON team_audit(project, id);
`

func InitTeamStore(path, owner string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	db, err := openTeamDB(path)
	if err == nil {
		defer db.Close()
		tx, beginErr := db.Begin()
		err = beginErr
		if err == nil {
			defer tx.Rollback()
			if _, err = tx.Exec(teamSchema); err == nil {
				_, err = tx.Exec(`INSERT INTO team_owner(id) VALUES (?)`, owner)
			}
			if err == nil {
				err = tx.Commit()
			}
		}
	}
	if err != nil {
		// The exclusive create above guarantees that this is our new file.
		if db != nil {
			_ = db.Close()
		}
		_ = os.Remove(path)
	}
	return err
}

func openTeamDB(path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	absolute = filepath.ToSlash(absolute)
	if !strings.HasPrefix(absolute, "/") {
		absolute = "/" + absolute
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=rw&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func OpenTeamStore(path string) (*TeamStore, error) {
	db, err := openTeamDB(path)
	if err != nil {
		return nil, err
	}
	var owners int
	err = db.QueryRow(`SELECT COUNT(*) FROM team_owner`).Scan(&owners)
	if err != nil || owners != 1 {
		_ = db.Close()
		return nil, errors.New("invalid team database; initialize it with --team-init")
	}
	return &TeamStore{db: db}, nil
}

func (s *TeamStore) Close() error { return s.db.Close() }

func (s *TeamStore) Begin(ctx context.Context) (*sql.Tx, error) { return s.db.BeginTx(ctx, nil) }

package team

import (
	"database/sql"

	"github.com/google/uuid"
)

func (op *operation) projects() ([]Project, error) {
	rows, err := op.tx.Query(`
SELECT p.id, p.name, p.separation, p.policy_version, CASE WHEN ? THEN ? ELSE m.permissions END
FROM team_projects p LEFT JOIN team_members m ON m.project = p.id AND m.id = ?
WHERE ? OR m.permissions > 0 ORDER BY p.name`, op.owner, AllPermissions, op.actor, op.owner)
	return collect(rows, err, func(rows *sql.Rows, p *Project) error {
		return rows.Scan(&p.ID, &p.Name, &p.Separation, &p.Version, &p.Permissions)
	})
}

func (op *operation) createProject() (Response, error) {
	name := op.request.Name
	if !op.owner {
		return Response{}, forbidden
	}
	if !validText(name, 240, false) {
		return Response{}, invalid
	}
	id := uuid.NewString()
	result, err := op.tx.Exec(`INSERT INTO team_projects(id, name) VALUES (?, ?) ON CONFLICT(name) DO NOTHING`, id, name)
	if err != nil {
		return Response{}, err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		if err != nil {
			return Response{}, err
		}
		return Response{}, conflict
	}
	op.project.ID = id
	return Response{ID: id}, op.audit("create-project", "", "", 1, "ok")
}

func (op *operation) membership(actor string) (Member, error) {
	var owner bool
	if err := op.tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_owner WHERE id = ?)`, actor).Scan(&owner); err != nil {
		return Member{}, err
	}
	if owner {
		return Member{ID: actor, Permissions: AllPermissions, Version: 1}, nil
	}
	m := Member{ID: actor}
	err := op.tx.QueryRow(`SELECT name, permissions, version FROM team_members WHERE project = ? AND id = ?`, op.project.ID, actor).
		Scan(&m.Name, &m.Permissions, &m.Version)
	if err == sql.ErrNoRows {
		err = nil
	}
	return m, err
}

func (op *operation) members() ([]Member, error) {
	rows, err := op.tx.Query(`SELECT id, name, permissions, version FROM team_members WHERE project = ? ORDER BY name, id`, op.project.ID)
	return collect(rows, err, func(rows *sql.Rows, member *Member) error {
		return rows.Scan(&member.ID, &member.Name, &member.Permissions, &member.Version)
	})
}

func (op *operation) setMember() error {
	m := op.request.Member
	if !ValidIdentity(m.ID) || m.ID == op.actor || !validText(m.Name, 120, false) || m.Permissions < 0 || m.Permissions&^AllPermissions != 0 {
		return invalid
	}
	previous, err := op.membership(m.ID)
	if err != nil {
		return err
	}
	if m.Version != previous.Version {
		return conflict
	}
	if previous.Version > 0 && previous.Permissions == m.Permissions && previous.Name == m.Name {
		return nil
	}
	version := previous.Version + 1
	if previous.Version > 0 && previous.Permissions == m.Permissions {
		version = previous.Version
	}
	_, err = op.tx.Exec(`INSERT INTO team_members(project, id, name, permissions, version) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(project, id) DO UPDATE SET name=excluded.name, permissions=excluded.permissions, version=excluded.version`,
		op.project.ID, m.ID, m.Name, m.Permissions, version)
	if err != nil || version == previous.Version {
		return err
	}
	_, err = op.tx.Exec(`UPDATE team_proposals SET status='withdrawn', title='', summary=''
WHERE project=? AND (requester=? OR approver=?) AND status IN ('pending', 'approved')`, op.project.ID, m.ID, m.ID)
	return err
}

func (op *operation) setPolicy() error {
	if op.request.Revision != op.project.Version {
		return conflict
	}
	if op.request.Separation == op.project.Separation {
		return nil
	}
	if _, err := op.tx.Exec(`UPDATE team_projects SET separation=?, policy_version=policy_version+1 WHERE id=?`, op.request.Separation, op.project.ID); err != nil {
		return err
	}
	_, err := op.tx.Exec(`UPDATE team_proposals SET status='withdrawn', title='', summary='' WHERE project=? AND status IN ('pending', 'approved')`, op.project.ID)
	return err
}

func (op *operation) audit(action, target, proposal string, revision int64, result string) error {
	if !validUUID(target) && !ValidIdentity(target) {
		target = ""
	}
	if !validUUID(proposal) {
		proposal = ""
	}
	_, err := op.tx.Exec(`INSERT INTO team_audit(project, actor, action, target, proposal, revision, result, time) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		op.project.ID, op.actor, action, target, proposal, revision, result, op.now)
	return err
}

func (op *operation) auditEvents() ([]AuditEvent, error) {
	in := op.request
	if (in.Actor != "" && !ValidIdentity(in.Actor)) || in.Before < 0 {
		return nil, invalid
	}
	rows, err := op.tx.Query(`SELECT id, actor, action, target, proposal, revision, result, time FROM team_audit
WHERE project=? AND (?='' OR actor=?) AND (?=0 OR id<?) ORDER BY id DESC LIMIT 100`, op.project.ID, in.Actor, in.Actor, in.Before, in.Before)
	return collect(rows, err, func(rows *sql.Rows, a *AuditEvent) error {
		return rows.Scan(&a.ID, &a.Actor, &a.Action, &a.Target, &a.Proposal, &a.Revision, &a.Result, &a.Time)
	})
}

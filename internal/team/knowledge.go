package team

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

const approvalLifetime = 15 * time.Minute

func (op *operation) knowledge(content bool) ([]Knowledge, error) {
	rows, err := op.tx.Query(`SELECT id, revision, CASE WHEN ? THEN title ELSE '' END, CASE WHEN ? THEN summary ELSE '' END, NOT active
FROM team_knowledge WHERE project=? ORDER BY active DESC, 3, id`, content, content, op.project.ID)
	return collect(rows, err, func(rows *sql.Rows, k *Knowledge) error {
		return rows.Scan(&k.ID, &k.Revision, &k.Title, &k.Summary, &k.Stopped)
	})
}

func (op *operation) writeKnowledge() (Response, error) {
	in := op.request
	if !validUUID(in.Target) || in.Revision < 0 {
		return Response{}, invalid
	}
	revision, active, err := op.knowledgeVersion(in.Target)
	if err != nil {
		return Response{}, err
	}
	if revision != in.Revision {
		return Response{}, conflict
	}
	switch in.Action {
	case "stop":
		if !active {
			return Response{}, conflict
		}
		if _, err := op.tx.Exec(`UPDATE team_knowledge SET active=0, revision=revision+1, title='', summary='' WHERE project=? AND id=?`, op.project.ID, in.Target); err != nil {
			return Response{}, err
		}
		return Response{}, op.invalidateTarget(in.Target, "")
	case "execute":
		return Response{}, op.execute()
	}
	title, summary := op.clean(in.Title), op.clean(in.Summary)
	if !validText(title, 240, false) || !validText(summary, 4096, true) {
		return Response{}, invalid
	}
	if !op.project.Separation {
		return Response{}, op.publish(in.Target, revision, title, summary)
	}
	if err := op.clearExpired(); err != nil {
		return Response{}, err
	}
	id := uuid.NewString()
	_, err = op.tx.Exec(`INSERT INTO team_proposals(id, project, target, revision, title, summary, requester, requester_version, policy_version, expires)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, op.project.ID, in.Target, revision, title, summary,
		op.actor, op.member.Version, op.project.Version, op.now+int64(approvalLifetime/time.Second))
	return Response{ID: id}, err
}

func (op *operation) knowledgeVersion(target string) (revision int64, active bool, err error) {
	err = op.tx.QueryRow(`SELECT revision, active FROM team_knowledge WHERE project = ? AND id = ?`, op.project.ID, target).Scan(&revision, &active)
	if err == sql.ErrNoRows {
		err = nil
	}
	return
}

func (op *operation) publish(target string, revision int64, title, summary string) error {
	_, err := op.tx.Exec(`INSERT INTO team_knowledge(project, id, revision, title, summary, active) VALUES (?, ?, ?, ?, ?, 1)
ON CONFLICT(project,id) DO UPDATE SET revision=excluded.revision, title=excluded.title, summary=excluded.summary, active=1`,
		op.project.ID, target, revision+1, title, summary)
	return err
}

func (op *operation) invalidateTarget(target string, except string) error {
	_, err := op.tx.Exec(`UPDATE team_proposals SET status='withdrawn', title='', summary='' WHERE project=? AND target=? AND id<>? AND status IN ('pending', 'approved')`, op.project.ID, target, except)
	return err
}

const proposalColumns = `id, target, revision, title, summary, requester, approver, status, expires, requester_version, approver_version, policy_version`

func scanProposal(row interface{ Scan(...any) error }, p *Proposal) error {
	return row.Scan(&p.ID, &p.Target, &p.Revision, &p.Title, &p.Summary, &p.Requester, &p.Approver, &p.Status,
		&p.Expires, &p.requesterVersion, &p.approverVersion, &p.policyVersion)
}

func (op *operation) clearExpired() error {
	_, err := op.tx.Exec(`UPDATE team_proposals SET status='expired', title='', summary='' WHERE project=? AND status IN ('pending', 'approved') AND expires<=?`, op.project.ID, op.now)
	return err
}

func (op *operation) proposals() ([]Proposal, error) {
	if err := op.clearExpired(); err != nil {
		return nil, err
	}
	rows, err := op.tx.Query(`SELECT `+proposalColumns+` FROM team_proposals
WHERE project=? AND status IN ('pending', 'approved') AND (? OR requester=?) ORDER BY expires, id`, op.project.ID, op.member.Permissions&Approve != 0, op.actor)
	return collect(rows, err, func(rows *sql.Rows, p *Proposal) error { return scanProposal(rows, p) })
}

func (op *operation) boundProposal() (Proposal, error) {
	in := op.request
	var p Proposal
	if !validUUID(in.Proposal) || !validUUID(in.Target) || in.Revision < 0 {
		return p, invalid
	}
	row := op.tx.QueryRow(`SELECT `+proposalColumns+` FROM team_proposals WHERE project=? AND id=?`, op.project.ID, in.Proposal)
	if err := scanProposal(row, &p); err != nil {
		if err == sql.ErrNoRows {
			err = invalidApproval
		}
		return p, err
	}
	if !op.project.Separation || p.policyVersion != op.project.Version || op.now >= p.Expires || p.Target != in.Target || p.Revision != in.Revision {
		return p, invalidApproval
	}
	requester, err := op.membership(p.Requester)
	if err != nil {
		return p, err
	}
	if requester.Version != p.requesterVersion || requester.Permissions&Operate == 0 {
		return p, invalidApproval
	}
	return p, nil
}

func (op *operation) decide() error {
	p, err := op.boundProposal()
	if err != nil {
		return err
	}
	if p.Status != "pending" {
		return invalidApproval
	}
	if p.Requester == op.actor {
		return denied("self_approval")
	}
	revision, _, err := op.knowledgeVersion(p.Target)
	if err != nil {
		return err
	}
	if revision != p.Revision {
		return conflict
	}
	if op.request.Action == "reject" {
		_, err = op.tx.Exec(`UPDATE team_proposals SET status='rejected', title='', summary='', approver=?, approver_version=? WHERE id=?`, op.actor, op.member.Version, p.ID)
		return err
	}
	_, err = op.tx.Exec(`UPDATE team_proposals SET status='approved', approver=?, approver_version=? WHERE id=?`, op.actor, op.member.Version, p.ID)
	return err
}

func (op *operation) execute() error {
	p, err := op.boundProposal()
	if err != nil {
		return err
	}
	if p.Status != "approved" || p.Requester != op.actor || p.Approver == p.Requester {
		return invalidApproval
	}
	approver, err := op.membership(p.Approver)
	if err != nil {
		return err
	}
	if approver.Version != p.approverVersion || approver.Permissions&Approve == 0 {
		return invalidApproval
	}
	if err := op.publish(p.Target, p.Revision, p.Title, p.Summary); err != nil {
		return err
	}
	if _, err := op.tx.Exec(`UPDATE team_proposals SET status='applied', title='', summary='' WHERE id=?`, p.ID); err != nil {
		return err
	}
	return op.invalidateTarget(p.Target, p.ID)
}

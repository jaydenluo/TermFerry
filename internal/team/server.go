package team

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"termferry/internal/store"
)

type Server struct {
	store *store.TeamStore
	clean func(string) string
	now   func() time.Time
}

func NewServer(db *store.TeamStore, clean func(string) string) *Server {
	return &Server{store: db, clean: clean, now: time.Now}
}

type denied string

func (d denied) Error() string { return string(d) }

const (
	invalid         denied = "invalid"
	forbidden       denied = "forbidden"
	conflict        denied = "conflict"
	invalidApproval denied = "invalid_approval"
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != apiPath || r.Method != http.MethodPost || r.TLS == nil || r.URL.RawQuery != "" {
		writeFailure(w, http.StatusNotFound, "invalid")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		writeFailure(w, http.StatusBadRequest, "invalid")
		return
	}
	actor, nonce, expires, ok := verify(r, body, s.now())
	if !ok {
		writeFailure(w, http.StatusUnauthorized, "identity")
		return
	}
	var input Request
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		writeFailure(w, http.StatusBadRequest, "invalid")
		return
	}
	tx, err := s.store.Begin(r.Context())
	if err != nil {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	defer tx.Rollback()
	// Recheck freshness after waiting for the write transaction.
	now := s.now().Unix()
	if now > expires {
		writeFailure(w, http.StatusUnauthorized, "identity")
		return
	}
	var owner, known bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_owner WHERE id = ?), EXISTS(SELECT 1 FROM team_members WHERE id = ?)`, actor, actor).Scan(&owner, &known)
	if err != nil {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	if !owner && !known {
		writeFailure(w, http.StatusForbidden, "forbidden")
		return
	}
	if _, err := tx.Exec(`DELETE FROM team_requests WHERE expires < ?`, now); err != nil {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	insert, err := tx.Exec(`INSERT INTO team_requests(actor, nonce, expires) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, actor, nonce, expires)
	if err != nil {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	if count, err := insert.RowsAffected(); err != nil || count != 1 {
		writeFailure(w, http.StatusUnauthorized, "identity")
		return
	}
	op := operation{tx: tx, now: now, actor: actor, owner: owner, clean: s.clean, request: input}
	out, err := op.run()
	var rejection denied
	if err != nil && !errors.As(err, &rejection) {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	if err := tx.Commit(); err != nil {
		writeFailure(w, http.StatusInternalServerError, "internal")
		return
	}
	if rejection != "" {
		status := http.StatusConflict
		switch rejection {
		case invalid:
			status = http.StatusBadRequest
		case forbidden, "self_approval":
			status = http.StatusForbidden
		}
		writeFailure(w, status, string(rejection))
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func verify(r *http.Request, body []byte, now time.Time) (string, string, int64, bool) {
	actor, issued, nonce := r.Header.Get("X-Team-Identity"), r.Header.Get("X-Team-Issued"), r.Header.Get("X-Team-Nonce")
	key, ok := publicKey(actor)
	timestamp, timeErr := strconv.ParseInt(issued, 10, 64)
	signature, sigErr := base64.RawURLEncoding.Strict().DecodeString(r.Header.Get("X-Team-Signature"))
	seconds := int64(proofWindow / time.Second)
	if !ok || timeErr != nil || sigErr != nil || len(nonce) != 26 ||
		strings.ContainsFunc(nonce, func(c rune) bool { return !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') }) ||
		timestamp < now.Unix()-seconds || timestamp > now.Unix()+seconds || !ed25519.Verify(key, proof(r.Host, issued, nonce, body), signature) {
		return "", "", 0, false
	}
	return actor, nonce, timestamp + seconds, true
}

func writeFailure(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Response{Code: code})
}

type operation struct {
	tx      *sql.Tx
	now     int64
	actor   string
	owner   bool
	clean   func(string) string
	request Request
	project Project
	member  Member
}

func (op *operation) run() (Response, error) {
	in := op.request
	switch in.Action {
	case "projects":
		projects, err := op.projects()
		return Response{ID: op.actor, Owner: op.owner, Projects: projects}, err
	case "create-project":
		return op.createProject()
	}
	if !validUUID(in.Project) {
		return Response{}, invalid
	}
	err := op.tx.QueryRow(`SELECT id, name, separation, policy_version FROM team_projects WHERE id = ?`, in.Project).
		Scan(&op.project.ID, &op.project.Name, &op.project.Separation, &op.project.Version)
	if err == sql.ErrNoRows {
		return Response{}, forbidden
	}
	if err != nil {
		return Response{}, err
	}
	op.member, err = op.membership(op.actor)
	if err != nil {
		return Response{}, err
	}
	// Don't allow outsiders to add entries to a project's audit. Known revoked
	// members remain attributable and still can't see the project.
	if op.member.Version == 0 {
		return Response{}, forbidden
	}
	out, err := op.projectAction()
	var rejection denied
	if err != nil && !errors.As(err, &rejection) {
		return Response{}, err
	}
	if audited(in.Action) {
		result := "ok"
		if rejection != "" {
			result = string(rejection)
		}
		target := in.Target
		if in.Action == "set-member" {
			target = in.Member.ID
		}
		proposal := in.Proposal
		if in.Action == "publish" {
			proposal = out.ID
		}
		if err := op.audit(in.Action, target, proposal, in.Revision, result); err != nil {
			return Response{}, err
		}
	}
	return out, err
}

func (op *operation) projectAction() (Response, error) {
	in, permissions := op.request, op.member.Permissions
	switch in.Action {
	case "knowledge":
		if permissions&View != 0 {
			items, err := op.knowledge(true)
			return Response{Knowledge: items}, err
		}
	case "knowledge-versions":
		if permissions&Operate != 0 {
			items, err := op.knowledge(false)
			return Response{Knowledge: items}, err
		}
	case "members":
		if op.owner {
			items, err := op.members()
			return Response{Members: items}, err
		}
	case "set-member":
		if op.owner {
			return Response{}, op.setMember()
		}
	case "set-policy":
		if op.owner {
			return Response{}, op.setPolicy()
		}
	case "audit":
		if permissions&Audit != 0 {
			items, err := op.auditEvents()
			return Response{Audit: items}, err
		}
	case "publish", "stop", "execute":
		if permissions&Operate != 0 {
			return op.writeKnowledge()
		}
	case "proposals":
		if permissions&(Operate|Approve) != 0 {
			items, err := op.proposals()
			return Response{Proposals: items}, err
		}
	case "approve", "reject":
		if permissions&Approve != 0 {
			return Response{}, op.decide()
		}
	default:
		return Response{}, invalid
	}
	return Response{}, forbidden
}

func audited(action string) bool {
	switch action {
	case "knowledge", "knowledge-versions", "publish", "stop", "set-member", "set-policy", "approve", "reject", "execute":
		return true
	}
	return false
}

func validUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed != uuid.Nil && parsed.String() == value
}

func validText(value string, limit int, multiline bool) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= limit && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) })
}

func collect[T any](rows *sql.Rows, err error, scan func(*sql.Rows, *T) error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		var item T
		if err := scan(rows, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

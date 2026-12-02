package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// GenesisHash is the "previous hash" of the first audit event and the parent
// id of the first changeset.
const GenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

// AuditEvent is one entry of the append-only, hash-chained audit trail.
type AuditEvent struct {
	Seq      int64           `json:"seq"`
	At       string          `json:"at"`
	Username string          `json:"username"`
	Action   string          `json:"action"`
	Target   string          `json:"target"`
	Detail   json.RawMessage `json:"detail"`
	PrevHash string          `json:"prev_hash"`
	Hash     string          `json:"hash"`
}

// auditHashInput is exactly what an audit event's hash covers.
type auditHashInput struct {
	Version  int             `json:"v"`
	Seq      int64           `json:"seq"`
	At       string          `json:"at"`
	Username string          `json:"username"`
	Action   string          `json:"action"`
	Target   string          `json:"target"`
	Detail   json.RawMessage `json:"detail"`
	PrevHash string          `json:"prev_hash"`
}

func appendAudit(t querier, u *User, action, target string, detail any) error {
	prev := GenesisHash
	var seq int64
	err := t.QueryRow("SELECT seq, hash FROM audit ORDER BY seq DESC LIMIT 1").Scan(&seq, &prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	seq++
	d := json.RawMessage(core.Canonical(detail))
	ev := auditHashInput{Version: 1, Seq: seq, At: core.Now(), Username: u.Username, Action: action, Target: target, Detail: d, PrevHash: prev}
	_, err = t.Exec(`INSERT INTO audit(seq, at, user_id, username, action, target, detail, prev_hash, hash) VALUES (?,?,?,?,?,?,?,?,?)`,
		ev.Seq, ev.At, u.ID, ev.Username, ev.Action, ev.Target, string(d), ev.PrevHash, core.HashObject(ev))
	return err
}

// AuditQuery filters the audit trail.
type AuditQuery struct {
	Target   string // prefix match on target (a path, rN, review id ...)
	User     string
	Before   int64
	Limit    int
	PathOnly bool // only path-targeted actions (what non-administrators may see)
}

func (s *Store) Audit(q AuditQuery) ([]AuditEvent, error) {
	where := []string{"1=1"}
	var args []any
	if q.Target != "" {
		frag, a := underPrefix("target", strings.Trim(q.Target, "/"))
		where = append(where, frag)
		args = append(args, a...)
	}
	if q.User != "" {
		where = append(where, "username = ?")
		args = append(args, q.User)
	}
	if q.Before > 0 {
		where = append(where, "seq < ?")
		args = append(args, q.Before)
	}
	if q.PathOnly {
		var marks []string
		for a := range pathActions {
			marks = append(marks, "?")
			args = append(args, a)
		}
		where = append(where, "action IN ("+strings.Join(marks, ",")+")")
	}
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	args = append(args, q.Limit)
	rows, err := s.db.Query("SELECT seq, at, username, action, target, detail, prev_hash, hash FROM audit WHERE "+
		strings.Join(where, " AND ")+" ORDER BY seq DESC LIMIT ?", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEvent
	for rows.Next() {
		var e AuditEvent
		var d string
		if err := rows.Scan(&e.Seq, &e.At, &e.Username, &e.Action, &e.Target, &d, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		e.Detail = json.RawMessage(d)
		out = append(out, e)
	}
	return out, rows.Err()
}

// pathActions are audit actions whose target is a repository path. Only these
// are shown to non-administrators, and only for paths they can access; events
// about revisions, users, tokens, sign-ins and area membership are for
// administrators.
var pathActions = map[string]bool{
	"lock.acquire": true, "lock.release": true, "lock.break": true,
	"program.links": true, "program.invalidated": true,
	"review.open": true, "review.approve": true, "review.changes_requested": true, "review.withdraw": true,
	"signature": true, "output.record": true,
}

// VisibleAudit filters events for the viewer behind a.
func VisibleAudit(a *Access, evs []AuditEvent) []AuditEvent {
	if a.IsAdmin() {
		return evs
	}
	out := []AuditEvent{}
	for _, e := range evs {
		if pathActions[e.Action] && a.Can(e.Target) && detailVisible(a, e.Detail) {
			out = append(out, e)
		}
	}
	return out
}

var revSuffix = regexp.MustCompile(`@r\d+$`)

// detailVisible reports whether an event's detail (QC links, dependencies,
// reasons, programs, comments) avoids every area the viewer cannot access: a
// structured path must be accessible, and no text may mention a restricted
// area path at all, whatever spaces or punctuation surround it.
func detailVisible(a *Access, detail json.RawMessage) bool {
	var v any
	if json.Unmarshal(detail, &v) != nil {
		return false
	}
	ok := true
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			if a.MentionsRestricted(t) {
				ok = false
			}
			if p := revSuffix.ReplaceAllString(strings.Trim(t, "/ "), ""); strings.Contains(p, "/") && !a.Can(p) {
				ok = false
			}
		case []any:
			for _, y := range t {
				walk(y)
			}
		case map[string]any:
			for _, y := range t {
				walk(y)
			}
		}
	}
	walk(v)
	return ok
}

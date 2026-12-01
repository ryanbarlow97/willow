package store

import (
	"database/sql"

	"github.com/ryanbarlow97/willow/core"
)

// Sessions are a user's unexpired tokens: Grove browser sessions and the API
// tokens wlw gets with an SSH key. Tokens are stored only as hashes, so a
// session is named by an identifier derived from its hash: it is stable,
// reveals nothing that signs in, and needs no column of its own.

// Session is one of a user's tokens as the sessions page lists it.
type Session struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	CreatedAt      string `json:"created_at"`
	ExpiresAt      string `json:"expires_at"`
	KeyID          int64  `json:"key_id,omitempty"` // the SSH key that signed in (wlw); 0 for a browser
	KeyTitle       string `json:"key_title,omitempty"`
	KeyFingerprint string `json:"key_fingerprint,omitempty"`
	Current        bool   `json:"current"` // the session asking
}

// sessionID names the token with this hash without revealing the hash.
func sessionID(tokenHash string) string {
	return core.HashBytes([]byte("willow-session:" + tokenHash))[:20]
}

// sessions returns u's unexpired tokens, newest first, with their hashes.
func sessions(q querier, u *User) ([]Session, []string, error) {
	rows, err := q.Query(`SELECT t.token_hash, t.label, t.created_at, t.expires_at, t.key_id,
		COALESCE(k.title, ''), COALESCE(k.fingerprint, '')
		FROM tokens t LEFT JOIN ssh_keys k ON k.id = t.key_id AND t.key_id != 0
		WHERE t.user_id = ? AND t.expires_at > ? ORDER BY t.created_at DESC, t.rowid DESC`, u.ID, core.Now())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Session
	var hashes []string
	for rows.Next() {
		var x Session
		var h string
		if err := rows.Scan(&h, &x.Label, &x.CreatedAt, &x.ExpiresAt, &x.KeyID, &x.KeyTitle, &x.KeyFingerprint); err != nil {
			return nil, nil, err
		}
		x.ID = sessionID(h)
		out = append(out, x)
		hashes = append(hashes, h)
	}
	return out, hashes, rows.Err()
}

// Sessions lists u's unexpired sessions and API tokens, newest first.
// current is the token of the session asking, which is marked.
func (s *Store) Sessions(u *User, current string) ([]Session, error) {
	out, hashes, err := sessions(s.db, u)
	cur := core.HashBytes([]byte(current))
	for i := range out {
		out[i].Current = current != "" && hashes[i] == cur
	}
	return out, err
}

func sessionDetail(x Session) map[string]any {
	d := map[string]any{"session": x.ID, "label": x.Label}
	if x.KeyFingerprint != "" {
		d["fingerprint"] = x.KeyFingerprint
	}
	return d
}

// RevokeSession signs out one of u's sessions (or API tokens) by its ID.
func (s *Store) RevokeSession(u *User, id string) (*Session, error) {
	var gone *Session
	err := s.tx(func(t *sql.Tx) error {
		all, hashes, err := sessions(t, u)
		if err != nil {
			return err
		}
		for i, x := range all {
			if x.ID != id {
				continue
			}
			if _, err := t.Exec("DELETE FROM tokens WHERE token_hash = ? AND user_id = ?", hashes[i], u.ID); err != nil {
				return err
			}
			gone = &all[i]
			return appendAudit(t, u, "token.revoke", u.Username, sessionDetail(x))
		}
		return core.NotFound("that session has already ended")
	})
	return gone, err
}

// RevokeOtherSessions signs out every one of u's sessions and API tokens
// except keep, the token of the session asking, and returns how many ended.
func (s *Store) RevokeOtherSessions(u *User, keep string) (int, error) {
	n := 0
	err := s.tx(func(t *sql.Tx) error {
		all, hashes, err := sessions(t, u)
		if err != nil {
			return err
		}
		k := core.HashBytes([]byte(keep))
		var ids []string
		for i, x := range all {
			if hashes[i] == k {
				continue
			}
			if _, err := t.Exec("DELETE FROM tokens WHERE token_hash = ?", hashes[i]); err != nil {
				return err
			}
			ids = append(ids, x.ID)
		}
		n = len(ids)
		if n == 0 {
			return nil
		}
		return appendAudit(t, u, "token.revoke_others", u.Username, map[string]any{"sessions": ids})
	})
	return n, err
}

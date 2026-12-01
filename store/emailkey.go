package store

import (
	"database/sql"
	"fmt"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Email addresses are unique and match ignoring case, in any script: each
// user's address is stored as written and also as a key (users.email_key),
// and sign-in, uniqueness, email changes and the unknown-name throttle all
// compare keys. SQLite's NOCASE, used before, folds ASCII letters only, so
// ÉLODIE@exemple.fr and élodie@exemple.fr were two addresses.

// idnaProfile maps a domain as a lookup would (UTS #46, non-transitional, so
// ß stays ß), but accepts names that are not strict host names, such as
// ones with underscores. It is fixed here rather than idna.Lookup, whose
// options may change between releases.
var idnaProfile = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false))

// emailKey is the form two spellings of an address share when they are the
// same address: the local part Unicode case-folded (full folding, so
// STRASSE and straße match) and NFC-normalised, and the domain as its
// lower-case ASCII (A-label) form, so bücher.de and xn--bcher-kva.de match.
// A domain IDNA rejects is case-folded like the local part.
func emailKey(email string) string {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return foldKey(email)
	}
	local, domain := email[:at], email[at+1:]
	d, err := idnaProfile.ToASCII(domain)
	if err != nil {
		d = foldKey(domain)
	}
	return foldKey(local) + "@" + d
}

// foldKey is Unicode canonical caseless matching (NFD, full case fold),
// normalised to NFC for storage.
func foldKey(s string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(s)))
}

// reconcileEmailKeys makes users.email_key match each address before the
// unique index on it is created. It adds the column to a repository from
// before it, fills it in, and recomputes it whenever it no longer matches
// (a newer Unicode or IDNA table can change a key). Where two accounts'
// addresses now have the same key, the oldest account keeps its address
// and the others lose theirs (and sign in by user name), with an audit
// event each; nothing is merged. It returns one line per address dropped,
// for the caller to report.
func reconcileEmailKeys(db *sql.DB, program string) ([]string, error) {
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('users', 'audit')").Scan(&n); err != nil || n < 2 {
		return nil, err // a new repository: the schema creates the column
	}
	t, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer t.Rollback()
	if err := t.QueryRow("SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = 'email_key'").Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		if _, err := t.Exec("ALTER TABLE users ADD COLUMN email_key TEXT NOT NULL DEFAULT ''"); err != nil {
			return nil, fmt.Errorf("upgrade users table: %w", err)
		}
	}
	// The ASCII-only index is replaced by users_email_key (in the schema).
	if _, err := t.Exec("DROP INDEX IF EXISTS users_email"); err != nil {
		return nil, err
	}
	type row struct {
		id               int64
		name, email, key string
	}
	rows, err := t.Query("SELECT id, username, email, email_key FROM users ORDER BY id")
	if err != nil {
		return nil, err
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.email, &r.key); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	owner := map[string]row{}
	var dups, stale []row
	for _, r := range all {
		want := ""
		if r.email != "" {
			want = emailKey(r.email)
			if _, taken := owner[want]; taken {
				r.key = want
				dups = append(dups, r)
				continue
			}
			owner[want] = r
		}
		if r.key != want {
			r.key = want
			stale = append(stale, r)
		}
	}
	var report []string
	for _, d := range dups {
		o := owner[d.key]
		if _, err := t.Exec("UPDATE users SET email = '', email_key = '' WHERE id = ?", d.id); err != nil {
			return nil, err
		}
		if err := appendAudit(t, System, "user.email", d.name, map[string]any{"from": d.email, "to": "",
			"reason": "another account already has this address; email addresses are unique ignoring case"}); err != nil {
			return nil, err
		}
		report = append(report, fmt.Sprintf("%s's email address %s is the same address as %s's (%s), so %s no longer has one; set a new one with '%s user set-email'",
			d.name, d.email, o.name, o.email, d.name, program))
	}
	// Clear the stale keys first, so a key moving between rows never
	// collides with one not yet updated.
	for _, r := range stale {
		if _, err := t.Exec("UPDATE users SET email_key = '' WHERE id = ?", r.id); err != nil {
			return nil, err
		}
	}
	for _, r := range stale {
		if _, err := t.Exec("UPDATE users SET email_key = ? WHERE id = ?", r.key, r.id); err != nil {
			return nil, err
		}
	}
	// Commit even when no key changed: the column and index changes above
	// must stick.
	if err := t.Commit(); err != nil {
		return nil, err
	}
	return report, nil
}

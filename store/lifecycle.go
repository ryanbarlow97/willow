package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// Program lifecycle states.
const (
	StateDevelopment = "development"
	StateInQC        = "in_qc"
	StateValidated   = "validated"
	StateRetired     = "retired"
)

// Review states.
const (
	ReviewOpen             = "open"
	ReviewApproved         = "approved"
	ReviewChangesRequested = "changes_requested"
	ReviewSuperseded       = "superseded"
	ReviewWithdrawn        = "withdrawn"
)

// Signature meanings (Part 11 §11.50(a)(3)).
const (
	MeaningAuthor   = "Author: program is ready for QC"
	MeaningApproved = "QC reviewer: program validated"
)

// Program is the QC lifecycle record of a controlled program.
type Program struct {
	Path         string   `json:"path"`
	Role         string   `json:"role"` // production, or qc for a linked double-programming QC program
	State        string   `json:"state"`
	StateRev     int64    `json:"state_rev"`
	ValidatedRev int64    `json:"validated_rev"`
	QCPath       string   `json:"qc_path"`
	Deps         []string `json:"deps"`
	UpdatedAt    string   `json:"updated_at"`
}

// Pin identifies exact file content: a path at the revision that last changed
// it, with its content hash.
type Pin struct {
	Path string `json:"path"`
	Rev  int64  `json:"rev"`
	Blob string `json:"blob"`
}

// ReviewScope is everything a QC approval covers. Its hash is what signatures
// bind to, so an approval can never be silently reattached to different code.
type ReviewScope struct {
	Version  int   `json:"v"`
	Program  Pin   `json:"program"`
	QC       *Pin  `json:"qc,omitempty"`
	Deps     []Pin `json:"deps"`
	SinceRev int64 `json:"since_rev"` // last validated revision (0 = full validation)
}

func (sc ReviewScope) hash() string { return core.HashObject(sc) }

// QCOf returns the path of the program that path is the QC program of, or
// "" if it is not one.
func (s *Store) QCOf(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var of string
	err := s.db.QueryRow("SELECT path FROM programs WHERE qc_path = ?", path).Scan(&of)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return of, err
}

func getProgram(q querier, path string) (*Program, error) {
	var p Program
	err := q.QueryRow("SELECT path, role, state, state_rev, validated_rev, qc_path, updated_at FROM programs WHERE path = ?", path).
		Scan(&p.Path, &p.Role, &p.State, &p.StateRev, &p.ValidatedRev, &p.QCPath, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NotFound("%s is not a controlled program", path)
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query("SELECT dep_path FROM program_deps WHERE path = ? ORDER BY dep_path", path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p.Deps = []string{}
	for rows.Next() {
		var d string
		rows.Scan(&d)
		p.Deps = append(p.Deps, d)
	}
	return &p, rows.Err()
}

// Program returns a program's lifecycle record.
func (s *Store) Program(path string) (*Program, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	return getProgram(s.db, p)
}

// invalidate drops a program back to development if it is in QC or validated,
// superseding any open review. It reports whether anything changed.
func invalidate(t querier, u *User, path string, rev int64, reason string) (bool, error) {
	return invalidateStates(t, u, path, rev, reason, StateInQC, StateValidated)
}

func invalidateStates(t querier, u *User, path string, rev int64, reason string, states ...string) (bool, error) {
	var state string
	if err := t.QueryRow("SELECT state FROM programs WHERE path = ?", path).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	hit := false
	for _, st := range states {
		hit = hit || st == state
	}
	if !hit {
		return false, nil
	}
	if _, err := t.Exec("UPDATE programs SET state = ?, state_rev = ?, updated_at = ? WHERE path = ?",
		StateDevelopment, rev, core.Now(), path); err != nil {
		return false, err
	}
	if _, err := t.Exec("UPDATE reviews SET state = ?, closed_at = ? WHERE path = ? AND state = ?",
		ReviewSuperseded, core.Now(), path, ReviewOpen); err != nil {
		return false, err
	}
	return true, appendAudit(t, u, "program.invalidated", path, map[string]any{"previous_state": state, "reason": reason, "rev": rev})
}

// lifecycleOnCommit applies the rule that validation is tied to exact content:
// a change to a program or any declared dependency returns it to development.
// A change to a linked QC program only revokes a completed validation: while
// the program is in QC, the QC programmer iterating on the QC program is the
// normal double-programming workflow, and the QC version is pinned at approval.
func lifecycleOnCommit(t querier, u *User, cs *Changeset) ([]string, error) {
	var invalidated []string
	mark := func(path string, ok bool, err error) error {
		if ok {
			invalidated = append(invalidated, path)
		}
		return err
	}
	for _, fc := range cs.Changes {
		if core.IsProgram(fc.Path) {
			if fc.Action == "D" {
				ok, err := invalidate(t, u, fc.Path, cs.Rev, fmt.Sprintf("program deleted in r%d", cs.Rev))
				if err := mark(fc.Path, ok, err); err != nil {
					return nil, err
				}
				if _, err := t.Exec("UPDATE programs SET state = ?, state_rev = ?, updated_at = ? WHERE path = ?",
					StateRetired, cs.Rev, core.Now(), fc.Path); err != nil {
					return nil, err
				}
			} else {
				if _, err := t.Exec(`INSERT INTO programs(path, state, state_rev, updated_at) VALUES (?,?,?,?)
					ON CONFLICT(path) DO UPDATE SET state = CASE WHEN state = 'retired' THEN 'development' ELSE state END, updated_at = excluded.updated_at`,
					fc.Path, StateDevelopment, cs.Rev, core.Now()); err != nil {
					return nil, err
				}
				if fc.Action == "A" {
					// A program added or renamed onto a path where another
					// was once validated starts afresh: that program's
					// baseline would hide this one's authors from the
					// independence check, and its QC link and dependencies
					// are not this one's. As unlinking does, its QC program
					// becomes an ordinary program again.
					if _, err := t.Exec(`UPDATE programs SET role = 'production' WHERE path = (SELECT qc_path FROM programs WHERE path = ?)`, fc.Path); err != nil {
						return nil, err
					}
					if _, err := t.Exec("UPDATE programs SET validated_rev = 0, qc_path = '', state_rev = ? WHERE path = ?", cs.Rev, fc.Path); err != nil {
						return nil, err
					}
					if _, err := t.Exec("DELETE FROM program_deps WHERE path = ?", fc.Path); err != nil {
						return nil, err
					}
				}
				ok, err := invalidate(t, u, fc.Path, cs.Rev, fmt.Sprintf("program changed in r%d", cs.Rev))
				if err := mark(fc.Path, ok, err); err != nil {
					return nil, err
				}
			}
		}
		rows, err := t.Query(`SELECT path, 'QC program' FROM programs WHERE qc_path = ?
			UNION SELECT path, 'dependency' FROM program_deps WHERE dep_path = ?`, fc.Path, fc.Path)
		if err != nil {
			return nil, err
		}
		type dep struct{ path, role string }
		var dependents []dep
		for rows.Next() {
			var d dep
			rows.Scan(&d.path, &d.role)
			dependents = append(dependents, d)
		}
		rows.Close()
		for _, d := range dependents {
			states := []string{StateInQC, StateValidated}
			if d.role == "QC program" {
				states = []string{StateValidated}
			}
			ok, err := invalidateStates(t, u, d.path, cs.Rev, fmt.Sprintf("%s %s changed in r%d", d.role, fc.Path, cs.Rev), states...)
			if err := mark(d.path, ok, err); err != nil {
				return nil, err
			}
		}
	}
	return invalidated, nil
}

func requireFileAtHead(t querier, path string) (*Entry, error) {
	h, _, err := head(t)
	if err != nil {
		return nil, err
	}
	e, err := fileAt(t, path, h)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, core.NotFound("%s does not exist", path)
	}
	return e, nil
}

// SetProgramLinks sets a program's linked QC program (double programming) and
// its declared dependencies (shared macros, format catalogues, %include files).
// Changing either alters what validation covers, so it invalidates the program.
func (s *Store) SetProgramLinks(u *User, path string, qcPath *string, deps []string) (*Program, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	err = s.tx(func(t *sql.Tx) error {
		if err := requireLevel(t, u, LevelContribute, p); err != nil {
			return err
		}
		prog, err := getProgram(t, p)
		if err != nil {
			return err
		}
		if prog.Role == "qc" {
			return core.BadRequest("%s is a QC program; set links on the production program", p)
		}
		h, _, _ := head(t)
		detail := map[string]any{}
		changed := false
		if qcPath != nil {
			qc := ""
			if *qcPath != "" {
				if qc, err = core.MustFilePath(*qcPath); err != nil {
					return err
				}
				if qc == p {
					return core.BadRequest("a program cannot be its own QC program")
				}
				if qc == prog.QCPath {
					goto deps // the same link: nothing to check or write
				}
				// Linking makes it a QC program: a change to it, where it is.
				if err := requireLevel(t, u, LevelContribute, qc); err != nil {
					return err
				}
				if _, err := requireFileAtHead(t, qc); err != nil {
					return err
				}
				qp, err := getProgram(t, qc)
				if err != nil {
					return core.BadRequest("%s is not a program file", qc)
				}
				if qp.QCPath != "" {
					return core.BadRequest("%s is a production program with its own QC program", qc)
				}
				if qp.Role != "qc" && (qp.State == StateInQC || qp.State == StateValidated) {
					return core.StateError("%s is itself %s as a production program; it cannot become a QC program", qc, stateWord(qp.State))
				}
				var other string
				if t.QueryRow("SELECT path FROM programs WHERE qc_path = ? AND path != ?", qc, p).Scan(&other) == nil {
					if acc, err := loadAccess(t, u); err != nil {
						return err
					} else if !acc.Can(other) {
						other = "another program"
					}
					return core.BadRequest("%s is already the QC program of %s", qc, other)
				}
				if _, err := t.Exec("UPDATE programs SET role = 'qc', updated_at = ? WHERE path = ?", core.Now(), qc); err != nil {
					return err
				}
			}
			if qc == prog.QCPath {
				goto deps
			}
			changed = true
			if prog.QCPath != "" && prog.QCPath != qc {
				// Unlinking changes the QC program as linking did. Its path
				// is not named to someone who cannot see it.
				acc, err := loadAccess(t, u)
				if err != nil {
					return err
				}
				if !acc.Can(prog.QCPath) {
					return core.Forbidden("the QC program of %s is in an area you have no access to; someone who works there can unlink it", p)
				}
				if err := acc.RequireLevel(LevelContribute, prog.QCPath); err != nil {
					return err
				}
				if _, err := t.Exec("UPDATE programs SET role = 'production', updated_at = ? WHERE path = ?", core.Now(), prog.QCPath); err != nil {
					return err
				}
			}
			if _, err := t.Exec("UPDATE programs SET qc_path = ?, updated_at = ? WHERE path = ?", qc, core.Now(), p); err != nil {
				return err
			}
			detail["qc_path"] = qc
		}
	deps:
		if deps != nil {
			want := map[string]bool{}
			for _, d := range deps {
				dp, err := core.MustFilePath(d)
				if err != nil {
					return err
				}
				// Also when nothing changes: saying so would tell
				// someone who cannot see dp that it is a dependency.
				if err := requireLevel(t, u, LevelRead, dp); err != nil {
					return err
				}
				if dp != p {
					want[dp] = true
				}
			}
			same := len(want) == len(prog.Deps)
			for _, d := range prog.Deps {
				same = same && want[d]
			}
			if same {
				deps = nil
			}
		}
		if deps != nil {
			changed = true
			if _, err := t.Exec("DELETE FROM program_deps WHERE path = ?", p); err != nil {
				return err
			}
			var norm []string
			for _, d := range deps {
				dp, err := core.MustFilePath(d)
				if err != nil {
					return err
				}
				if dp == p {
					continue
				}
				if _, err := requireFileAtHead(t, dp); err != nil {
					return err
				}
				if _, err := t.Exec("INSERT OR IGNORE INTO program_deps(path, dep_path) VALUES (?,?)", p, dp); err != nil {
					return err
				}
				norm = append(norm, dp)
			}
			detail["deps"] = norm
		}
		if !changed {
			return nil // nothing to change: no audit entry, no invalidation
		}
		if err := appendAudit(t, u, "program.links", p, detail); err != nil {
			return err
		}
		if prog.State == StateInQC || prog.State == StateValidated {
			_, err := invalidate(t, u, p, h, "QC program or dependencies changed")
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Program(p)
}

func stateWord(st string) string {
	if st == StateInQC {
		return "in QC"
	}
	return st
}

// authorsOf returns the usernames who committed changes to path in (from,
// to], including changes made under the paths it was renamed from: whoever
// wrote a program is its author wherever it has been moved since.
func authorsOf(q querier, path string, from, to int64) (map[string]bool, error) {
	own, err := history(q, path, to)
	if err != nil {
		return nil, err
	}
	chain, err := blameChain(q, path, to, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, v := range append(own, chain...) {
		if v.Rev > from {
			out[v.Author] = true
		}
	}
	return out, nil
}

// currentScope pins the program and its dependencies at head. withQC also pins
// the linked QC program (done at approval, when the QC work is complete).
func currentScope(t querier, prog *Program, withQC bool) (*ReviewScope, error) {
	e, err := requireFileAtHead(t, prog.Path)
	if err != nil {
		return nil, err
	}
	sc := &ReviewScope{Version: 1, Program: Pin{e.Path, e.Rev, e.Blob}, Deps: []Pin{}, SinceRev: prog.ValidatedRev}
	if withQC && prog.QCPath != "" {
		q, err := requireFileAtHead(t, prog.QCPath)
		if err != nil {
			return nil, fmt.Errorf("linked QC program: %w", err)
		}
		sc.QC = &Pin{q.Path, q.Rev, q.Blob}
	}
	for _, d := range prog.Deps {
		de, err := requireFileAtHead(t, d)
		if err != nil {
			return nil, fmt.Errorf("dependency: %w", err)
		}
		sc.Deps = append(sc.Deps, Pin{de.Path, de.Rev, de.Blob})
	}
	sort.Slice(sc.Deps, func(i, j int) bool { return sc.Deps[i].Path < sc.Deps[j].Path })
	return sc, nil
}

// priorPins returns, for each file pinned by the most recent approved review
// of path before review id beforeID, the revision it was approved at. Files
// not in that scope are new to the review and are considered from revision 0.
// A program never validated (sinceRev 0) has no such review of its own: one
// found at its path approved a program since deleted there, whose pins are
// no baseline for this one.
func priorPins(q querier, path string, beforeID, sinceRev int64) map[string]int64 {
	prev := map[string]int64{}
	if sinceRev == 0 {
		return prev
	}
	var scope string
	if q.QueryRow(`SELECT scope FROM reviews WHERE path = ? AND state = ? AND id < ? ORDER BY id DESC LIMIT 1`,
		path, ReviewApproved, beforeID).Scan(&scope) == nil {
		var ps ReviewScope
		if json.Unmarshal([]byte(scope), &ps) == nil {
			prev[ps.Program.Path] = ps.Program.Rev
			if ps.QC != nil {
				prev[ps.QC.Path] = ps.QC.Rev
			}
			for _, d := range ps.Deps {
				prev[d.Path] = d.Rev
			}
		}
	}
	return prev
}

// scopeAuthors returns who authored the production changes under review: the
// program since its last validation, and each dependency since the revision
// the previous approval pinned (or its whole history if newly declared).
func scopeAuthors(q querier, sc *ReviewScope, prev map[string]int64) (map[string]bool, error) {
	authors, err := authorsOf(q, sc.Program.Path, sc.SinceRev, sc.Program.Rev)
	if err != nil {
		return nil, err
	}
	for _, d := range sc.Deps {
		a, err := authorsOf(q, d.Path, prev[d.Path], d.Rev)
		if err != nil {
			return nil, err
		}
		for k := range a {
			authors[k] = true
		}
	}
	if len(authors) == 0 {
		// Revalidation after a change that touched no production code (a QC
		// program edit or a link change): independence is checked against
		// the program's whole authorship.
		return authorsOf(q, sc.Program.Path, 0, sc.Program.Rev)
	}
	return authors, nil
}

// checkIndependence enforces independent QC: the reviewer is not the
// requester and authored none of the production changes under review, and
// (for double programming) nobody who authored those changes has written any
// of the QC program.
func checkIndependence(q querier, sc *ReviewScope, prodAuthors map[string]bool, reviewer, requester string) error {
	if reviewer == requester {
		return core.Forbidden("the requester cannot QC their own request")
	}
	if prodAuthors[reviewer] {
		return core.Forbidden("%s authored changes under review and cannot be the independent QC reviewer", reviewer)
	}
	if sc.QC != nil {
		qcAuthors, err := authorsOf(q, sc.QC.Path, 0, sc.QC.Rev)
		if err != nil {
			return err
		}
		var overlap []string
		for a := range qcAuthors {
			if prodAuthors[a] {
				overlap = append(overlap, a)
			}
		}
		if len(overlap) > 0 {
			sort.Strings(overlap)
			return core.Forbidden("QC program %s was written by %s, who also authored the production changes; double programming must be independent",
				sc.QC.Path, strings.Join(overlap, ", "))
		}
	}
	return nil
}

func sign(t querier, u *User, meaning string, reviewID int64, sc *ReviewScope, comment string) error {
	return signAt(t, u, meaning, reviewID, sc, comment, core.Now())
}

// signAt signs at a given server time, so one decision's records (state,
// conclusion, signature) carry the same timestamp.
func signAt(t querier, u *User, meaning string, reviewID int64, sc *ReviewScope, comment, at string) error {
	scopeHash := sc.hash()
	h := core.HashObject(signatureHashInput{1, u.Username, u.FullName, meaning, reviewID, scopeHash, comment, at})
	if _, err := t.Exec(`INSERT INTO signatures(user_id, signer, signer_name, meaning, path, rev, blob, review_id, scope, scope_hash, comment, signed_at, hash)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`, u.ID, u.Username, u.FullName, meaning, sc.Program.Path, sc.Program.Rev, sc.Program.Blob,
		reviewID, string(core.Canonical(sc)), scopeHash, comment, at, h); err != nil {
		return err
	}
	return appendAudit(t, u, "signature", sc.Program.Path, map[string]any{
		"meaning": meaning, "review": reviewID, "scope_hash": scopeHash, "signature": h, "signer_name": u.FullName,
	})
}

type signatureHashInput struct {
	Version    int    `json:"v"`
	Signer     string `json:"signer"`
	SignerName string `json:"signer_name"`
	Meaning    string `json:"meaning"`
	ReviewID   int64  `json:"review_id"`
	ScopeHash  string `json:"scope_hash"`
	Comment    string `json:"comment"`
	SignedAt   string `json:"signed_at"`
}

// RequestQC opens a QC review for a program and records the author's signature.
// Signing carries the re-entered user name and password (see reauthenticate).
type SigningCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// RequestQC opens a QC review and records the author's signature. If
// expectedBlob is set, the program at head must be exactly that content (the
// version the author is looking at).
func (s *Store) RequestQC(u *User, path, reviewer string, cred SigningCredentials, title, expectedBlob string) (*Review, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	if err := s.reauthenticate(u, cred.Username, cred.Password); err != nil {
		return nil, err
	}
	rv, err := s.UserByName(reviewer)
	if err != nil {
		return nil, core.BadRequest("reviewer %q does not exist", reviewer)
	}
	if !rv.Active || !rv.CanWrite() {
		return nil, core.BadRequest("%s cannot perform QC (inactive or read-only)", reviewer)
	}
	if rv.ID == u.ID {
		return nil, core.Forbidden("you cannot QC your own request")
	}
	var id int64
	err = s.tx(func(t *sql.Tx) error {
		if err := requireLevel(t, u, LevelContribute, p); err != nil {
			return err
		}
		rvAccess, err := loadAccess(t, rv)
		if err != nil {
			return err
		}
		prog, err := getProgram(t, p)
		if err != nil {
			return err
		}
		if prog.Role == "qc" {
			return core.StateError("%s is a QC program; request QC of its production program", p)
		}
		switch prog.State {
		case StateInQC:
			return core.StateError("%s is already in QC", p)
		case StateValidated:
			return core.StateError("%s is already validated at r%d", p, prog.ValidatedRev)
		case StateRetired:
			return core.StateError("%s has been deleted", p)
		}
		sc, err := currentScope(t, prog, false)
		if err != nil {
			return err
		}
		if expectedBlob != "" && expectedBlob != sc.Program.Blob {
			return core.OutOfDate("%s has changed since you viewed it; review the latest version before requesting QC", p)
		}
		scopePaths := []string{sc.Program.Path, prog.QCPath}
		for _, d := range sc.Deps {
			scopePaths = append(scopePaths, d.Path)
		}
		if !rvAccess.CanAll(scopePaths...) {
			return core.Forbidden("%s does not have access to every file in this review", rv.Username)
		}
		if !rvAccess.CanContribute(p) {
			return core.Forbidden("%s is not a contributor of %s, so cannot perform its QC", rv.Username, p)
		}
		authors, err := scopeAuthors(t, sc, priorPins(t, p, 1<<62, sc.SinceRev))
		if err != nil {
			return err
		}
		// The author declaration can be signed by anyone who wrote the
		// changes under review or any version of the program itself.
		progAuthors, err := authorsOf(t, p, 0, sc.Program.Rev)
		if err != nil {
			return err
		}
		if !authors[u.Username] && !progAuthors[u.Username] {
			return core.Forbidden("only an author of this program or of the changes under review can sign that it is ready for QC")
		}
		// The requester signs for the program and its dependencies, so must be
		// able to see them; the QC program is deliberately excluded, because in
		// double programming its author's work is kept from the production
		// programmer, and its version is pinned by the reviewer at approval.
		signed := []string{sc.Program.Path}
		for _, d := range sc.Deps {
			signed = append(signed, d.Path)
		}
		if ua, err := loadAccess(t, u); err != nil || !ua.CanAll(signed...) {
			return core.Forbidden("you do not have access to every file you would be signing for")
		}
		if err := checkIndependence(t, sc, authors, rv.Username, u.Username); err != nil {
			return err
		}
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("QC %s at r%d", p, sc.Program.Rev)
		}
		scopeJSON := core.Canonical(sc)
		res, err := t.Exec(`INSERT INTO reviews(path, rev, blob, since_rev, scope, scope_hash, title, requester_id, reviewer_id, state, created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, p, sc.Program.Rev, sc.Program.Blob, sc.SinceRev, string(scopeJSON), sc.hash(),
			title, u.ID, rv.ID, ReviewOpen, core.Now())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		if _, err := t.Exec("UPDATE programs SET state = ?, state_rev = ?, updated_at = ? WHERE path = ?",
			StateInQC, sc.Program.Rev, core.Now(), p); err != nil {
			return err
		}
		if err := appendAudit(t, u, "review.open", p, map[string]any{"review": id, "reviewer": rv.Username, "scope_hash": sc.hash()}); err != nil {
			return err
		}
		return sign(t, u, MeaningAuthor, id, sc, "")
	})
	if err != nil {
		return nil, err
	}
	return s.Review(id)
}

func loadOpenReview(t querier, id int64) (*Review, *ReviewScope, error) {
	r, err := scanReview(t.QueryRow(reviewSelect+" WHERE r.id = ?", id))
	if err != nil {
		return nil, nil, err
	}
	var sc ReviewScope
	if err := json.Unmarshal([]byte(r.scopeJSON), &sc); err != nil {
		return nil, nil, err
	}
	if r.State != ReviewOpen {
		return nil, nil, core.StateError("review #%d is %s", id, r.State)
	}
	return r, &sc, nil
}

// ApproveQC records the reviewer's signature and marks the program validated.
// It re-checks, inside the signing transaction, that every pinned file in the
// review scope is still exactly what the reviewer saw.
//
// expectedScopeHash is the hash of the approval scope the reviewer was shown
// (see ApprovalScope); if anything changed since, the signature is refused.
func (s *Store) ApproveQC(u *User, id int64, cred SigningCredentials, comment, expectedScopeHash string) (*Review, error) {
	if !core.IsHash(expectedScopeHash) {
		return nil, core.BadRequest("the approval must state the scope it signs (expected_scope_hash)")
	}
	if err := s.reauthenticate(u, cred.Username, cred.Password); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		r, sc, err := loadOpenReview(t, id)
		if err != nil {
			return err
		}
		if r.Reviewer != u.Username {
			return core.Forbidden("only the assigned reviewer (%s) can approve review #%d", r.Reviewer, id)
		}
		prog, err := getProgram(t, r.Path)
		if err != nil {
			return err
		}
		if prog.Role != "production" {
			return core.StateError("%s is now a QC program; this review can no longer be approved", r.Path)
		}
		now, err := currentScope(t, prog, false)
		if err != nil {
			return err
		}
		now.SinceRev = sc.SinceRev
		if now.hash() != sc.hash() {
			return core.StateError("the code under review has changed since review #%d was opened; it must be re-requested", id)
		}
		// Pin the QC program as it stands now, when the QC work is complete.
		final, err := currentScope(t, prog, true)
		if err != nil {
			return err
		}
		final.SinceRev = sc.SinceRev
		if final.hash() != expectedScopeHash {
			return core.StateError("the QC program or another file in scope changed after you opened review #%d; reload it and check again before signing", id)
		}
		// The reviewer signs for every file in scope, so must still be able
		// to access all of them at the moment of signing.
		ua, err := loadAccess(t, u)
		if err != nil {
			return err
		}
		if !ua.CanAll(ReviewPaths(&Review{Path: r.Path, Scope: *final})...) {
			return core.Forbidden("you do not have access to every file in this review")
		}
		if err := ua.RequireLevel(LevelContribute, r.Path); err != nil {
			return err
		}
		authors, err := scopeAuthors(t, final, priorPins(t, r.Path, id, final.SinceRev))
		if err != nil {
			return err
		}
		if err := checkIndependence(t, final, authors, u.Username, r.Requester); err != nil {
			return err
		}
		sc = final
		at := core.Now() // one time for the decision, its conclusion and its signature
		if _, err := t.Exec("UPDATE reviews SET state = ?, closed_at = ?, scope = ?, scope_hash = ? WHERE id = ?",
			ReviewApproved, at, string(core.Canonical(sc)), sc.hash(), id); err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE programs SET state = ?, state_rev = ?, validated_rev = ?, updated_at = ? WHERE path = ?",
			StateValidated, sc.Program.Rev, sc.Program.Rev, at, r.Path); err != nil {
			return err
		}
		// "comment" is 0 when nothing was said: verify then knows that this
		// approval accounts for no comment.
		detail := map[string]any{"review": id, "rev": sc.Program.Rev, "comment": 0}
		if strings.TrimSpace(comment) != "" {
			cid, err := insertCommentAt(t, u, id, 0, comment, at)
			if err != nil {
				return err
			}
			detail["comment"], detail["sha256"] = cid, core.HashBytes([]byte(comment))
		}
		if err := appendAudit(t, u, "review.approve", r.Path, detail); err != nil {
			return err
		}
		return signAt(t, u, MeaningApproved, id, sc, comment, at)
	})
	if err != nil {
		return nil, err
	}
	return s.Review(id)
}

// ApprovalScope returns what approving an open review would sign right now:
// the pinned program and dependencies plus the QC program at head. Clients
// show it to the reviewer and send its hash back with the approval.
func (s *Store) ApprovalScope(id int64) (*ReviewScope, string, error) {
	r, err := s.Review(id)
	if err != nil {
		return nil, "", err
	}
	if r.State != ReviewOpen {
		return &r.Scope, r.ScopeHash, nil
	}
	prog, err := getProgram(s.db, r.Path)
	if err != nil {
		return nil, "", err
	}
	sc, err := currentScope(s.db, prog, true)
	if err != nil {
		return nil, "", err
	}
	sc.SinceRev = r.Scope.SinceRev
	return sc, sc.hash(), nil
}

// EligibleReviewers lists the users who could review a QC request for path
// made by u now: active users other than u who are contributors of the
// program, can access every file in scope and authored none of the
// production changes under review.
func (s *Store) EligibleReviewers(u *User, path string) ([]User, error) {
	prog, err := getProgram(s.db, path)
	if err != nil {
		return nil, err
	}
	sc, err := currentScope(s.db, prog, false)
	if err != nil {
		return nil, err
	}
	authors, err := scopeAuthors(s.db, sc, priorPins(s.db, path, 1<<62, sc.SinceRev))
	if err != nil {
		return nil, err
	}
	paths := []string{sc.Program.Path, prog.QCPath}
	for _, d := range sc.Deps {
		paths = append(paths, d.Path)
	}
	users, err := s.Users()
	if err != nil {
		return nil, err
	}
	var out []User
	for _, c := range users {
		c := c
		if !c.Active || !c.CanWrite() || c.Username == u.Username || authors[c.Username] {
			continue
		}
		if ca, err := s.Access(&c); err == nil && ca.CanAll(paths...) && ca.CanContribute(path) {
			out = append(out, c)
		}
	}
	return out, nil
}

// ReviewVisiblePaths lists the files a user must be able to access to see a
// review: the program and its dependencies. The QC program is not among them:
// in double programming the production programmer may be kept from it, yet
// must still see, discuss and withdraw their own request. Users who cannot
// access the QC program see the review with it redacted (RedactReview), and
// review diffs are filtered per file.
func ReviewVisiblePaths(r *Review) []string {
	ps := []string{r.Path, r.Scope.Program.Path}
	for _, d := range r.Scope.Deps {
		ps = append(ps, d.Path)
	}
	return ps
}

// RedactReview hides a pinned QC program the viewer cannot access.
func RedactReview(a *Access, r *Review) {
	if r.Scope.QC != nil && !a.Can(r.Scope.QC.Path) {
		r.Scope.QC = nil
		r.QCRestricted = true
	}
	// Discussion and signature conclusions are free text and can name the
	// restricted file; the stored records are untouched, only this view.
	const masked = "This text mentions a file in an area you do not have access to."
	for i := range r.Comments {
		if a.MentionsRestricted(r.Comments[i].Body) {
			r.Comments[i].Body = masked
		}
	}
	for i := range r.Signatures {
		if a.MentionsRestricted(r.Signatures[i].Comment) {
			r.Signatures[i].Comment = masked
		}
	}
}

// RejectQC returns a program to development with the reviewer's findings.
func (s *Store) RejectQC(u *User, id int64, findings string) (*Review, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	if strings.TrimSpace(findings) == "" {
		return nil, core.BadRequest("findings are required when requesting changes")
	}
	err := s.tx(func(t *sql.Tx) error {
		r, _, err := loadOpenReview(t, id)
		if err != nil {
			return err
		}
		if r.Reviewer != u.Username {
			return core.Forbidden("only the assigned reviewer (%s) can request changes", r.Reviewer)
		}
		if err := requireLevel(t, u, LevelContribute, r.Path); err != nil {
			return err
		}
		now := core.Now()
		if _, err := t.Exec("UPDATE reviews SET state = ?, closed_at = ? WHERE id = ?", ReviewChangesRequested, now, id); err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE programs SET state = ?, updated_at = ? WHERE path = ?", StateDevelopment, now, r.Path); err != nil {
			return err
		}
		cid, err := insertCommentAt(t, u, id, 0, findings, now)
		if err != nil {
			return err
		}
		return appendAudit(t, u, "review.changes_requested", r.Path,
			map[string]any{"review": id, "findings": findings, "comment": cid, "sha256": core.HashBytes([]byte(findings))})
	})
	if err != nil {
		return nil, err
	}
	return s.Review(id)
}

// WithdrawQC lets the requester (or an admin of the project) cancel an open
// review.
func (s *Store) WithdrawQC(u *User, id int64) (*Review, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	err := s.tx(func(t *sql.Tx) error {
		r, _, err := loadOpenReview(t, id)
		if err != nil {
			return err
		}
		acc, err := loadAccess(t, u)
		if err != nil {
			return err
		}
		if acc.user.readOnly() {
			return core.Forbidden("%s has read-only access", u.Username)
		}
		if r.Requester != u.Username && !acc.CanManage(r.Path) {
			return core.Forbidden("only the requester can withdraw review #%d", id)
		}
		if _, err := t.Exec("UPDATE reviews SET state = ?, closed_at = ? WHERE id = ?", ReviewWithdrawn, core.Now(), id); err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE programs SET state = ?, updated_at = ? WHERE path = ?", StateDevelopment, core.Now(), r.Path); err != nil {
			return err
		}
		return appendAudit(t, u, "review.withdraw", r.Path, map[string]any{"review": id})
	})
	if err != nil {
		return nil, err
	}
	return s.Review(id)
}

func insertCommentAt(t querier, u *User, reviewID int64, line int, body, at string) (int64, error) {
	res, err := t.Exec("INSERT INTO review_comments(review_id, user_id, line, body, created_at) VALUES (?,?,?,?,?)",
		reviewID, u.ID, line, body, at)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Comment adds a discussion comment to a review (optionally on a line of the
// program under review).
func (s *Store) Comment(u *User, reviewID int64, line int, body string) error {
	if err := requireWriter(u); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return core.BadRequest("comment is empty")
	}
	return s.tx(func(t *sql.Tx) error {
		r, err := scanReview(t.QueryRow(reviewSelect+" WHERE r.id = ?", reviewID))
		if err != nil {
			return err
		}
		if err := requireLevel(t, u, LevelContribute, r.Path); err != nil {
			return err
		}
		id, err := insertCommentAt(t, u, reviewID, line, body, core.Now())
		if err != nil {
			return err
		}
		// The hash of what was said goes into the audit chain, so that
		// verify notices a comment edited or removed afterwards.
		return appendAudit(t, u, "review.comment", fmt.Sprintf("review/%d", reviewID),
			map[string]any{"line": line, "comment": id, "sha256": core.HashBytes([]byte(body))})
	})
}

// ---------------------------------------------------------------- queries

type ReviewComment struct {
	ID        int64  `json:"id"`
	Author    string `json:"author"`
	Line      int    `json:"line"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

type Signature struct {
	Signer     string `json:"signer"`
	SignerName string `json:"signer_name"`
	Meaning    string `json:"meaning"`
	Path       string `json:"path"`
	Rev        int64  `json:"rev"`
	ReviewID   int64  `json:"review_id"`
	ScopeHash  string `json:"scope_hash"`
	Comment    string `json:"comment"`
	SignedAt   string `json:"signed_at"`
	Hash       string `json:"hash"`
}

type Review struct {
	ID         int64           `json:"id"`
	Path       string          `json:"path"`
	Rev        int64           `json:"rev"`
	SinceRev   int64           `json:"since_rev"`
	Scope      ReviewScope     `json:"scope"`
	ScopeHash  string          `json:"scope_hash"`
	Title      string          `json:"title"`
	Requester  string          `json:"requester"`
	Reviewer   string          `json:"reviewer"`
	State      string          `json:"state"`
	CreatedAt  string          `json:"created_at"`
	ClosedAt   string          `json:"closed_at,omitempty"`
	Comments   []ReviewComment `json:"comments,omitempty"`
	Signatures []Signature     `json:"signatures,omitempty"`
	// QCRestricted is set when the pinned QC program was redacted for the
	// viewer (see RedactReview).
	QCRestricted bool `json:"qc_restricted,omitempty"`
	scopeJSON    string
}

const reviewSelect = `SELECT r.id, r.path, r.rev, r.since_rev, r.scope, r.scope_hash, r.title, q.username, v.username, r.state, r.created_at, r.closed_at
	FROM reviews r JOIN users q ON q.id = r.requester_id JOIN users v ON v.id = r.reviewer_id`

func scanReview(row interface{ Scan(...any) error }) (*Review, error) {
	var r Review
	err := row.Scan(&r.ID, &r.Path, &r.Rev, &r.SinceRev, &r.scopeJSON, &r.ScopeHash, &r.Title, &r.Requester, &r.Reviewer, &r.State, &r.CreatedAt, &r.ClosedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NotFound("review not found")
	}
	if err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(r.scopeJSON), &r.Scope)
	return &r, nil
}

// Review returns a review with its comments and signatures.
func (s *Store) Review(id int64) (*Review, error) {
	r, err := scanReview(s.db.QueryRow(reviewSelect+" WHERE r.id = ?", id))
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT c.id, u.username, c.line, c.body, c.created_at FROM review_comments c
		JOIN users u ON u.id = c.user_id WHERE c.review_id = ? ORDER BY c.id`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c ReviewComment
		rows.Scan(&c.ID, &c.Author, &c.Line, &c.Body, &c.CreatedAt)
		r.Comments = append(r.Comments, c)
	}
	rows.Close()
	r.Signatures, err = s.Signatures("", id)
	return r, err
}

// ReviewFilter selects reviews.
type ReviewFilter struct {
	Prefix    string
	State     string
	Reviewer  string
	Requester string
	Before    int64 // only reviews with a lower id (paging)
	Limit     int
}

func (s *Store) Reviews(f ReviewFilter) ([]Review, error) {
	p, err := core.NormPath(f.Prefix)
	if err != nil {
		return nil, err
	}
	frag, args := underPrefix("r.path", p)
	q := reviewSelect + " WHERE " + frag
	if f.State != "" {
		q += " AND r.state = ?"
		args = append(args, f.State)
	}
	if f.Reviewer != "" {
		q += " AND v.username = ?"
		args = append(args, f.Reviewer)
	}
	if f.Requester != "" {
		q += " AND q.username = ?"
		args = append(args, f.Requester)
	}
	if f.Before > 0 {
		q += " AND r.id < ?"
		args = append(args, f.Before)
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	q += " ORDER BY r.id DESC LIMIT ?"
	args = append(args, f.Limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Review
	for rows.Next() {
		r, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// VisibleReviews pages through reviews until it has n that a may see, each
// redacted for a, and reports whether there are more. Visibility is applied
// before the limit, so hidden reviews never use up a page.
func (s *Store) VisibleReviews(a *Access, f ReviewFilter, n int) ([]Review, bool, error) {
	out := []Review{}
	f.Limit = 500
	for {
		raw, err := s.Reviews(f)
		if err != nil {
			return nil, false, err
		}
		for i := range raw {
			if !a.CanAll(ReviewVisiblePaths(&raw[i])...) {
				continue
			}
			if len(out) == n {
				return out, true, nil
			}
			RedactReview(a, &raw[i])
			out = append(out, raw[i])
		}
		if len(raw) < f.Limit {
			return out, false, nil
		}
		f.Before = raw[len(raw)-1].ID
	}
}

// Signatures lists signatures for a path or a review.
func (s *Store) Signatures(path string, reviewID int64) ([]Signature, error) {
	q := "SELECT signer, signer_name, meaning, path, rev, review_id, scope_hash, comment, signed_at, hash FROM signatures WHERE "
	var arg any
	if reviewID > 0 {
		q += "review_id = ?"
		arg = reviewID
	} else {
		q += "path = ?"
		arg = path
	}
	rows, err := s.db.Query(q+" ORDER BY id", arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signature
	for rows.Next() {
		var g Signature
		rows.Scan(&g.Signer, &g.SignerName, &g.Meaning, &g.Path, &g.Rev, &g.ReviewID, &g.ScopeHash, &g.Comment, &g.SignedAt, &g.Hash)
		out = append(out, g)
	}
	return out, rows.Err()
}

// TrackerRow is one line of the QC tracker: everything a lead programmer wants
// to know about a program at a glance.
type TrackerRow struct {
	Program
	HeadRev      int64  `json:"head_rev"`
	LastAuthor   string `json:"last_author"`
	LockOwner    string `json:"lock_owner"`
	OpenReview   int64  `json:"open_review"`
	Reviewer     string `json:"reviewer"`
	LastReviewer string `json:"last_reviewer"`
	// ChangedAt is when the program's file last changed.
	ChangedAt string `json:"changed_at"`
	// LastReview is the state of the program's latest review that was not
	// superseded, so a tracker can tell "changes requested" from a program
	// that has simply not been sent for QC yet.
	LastReview string `json:"last_review"`
	// LastReviewBy is the reviewer of that review.
	LastReviewBy string `json:"last_review_by"`
	// ValidatedAt is when the latest approval was signed.
	ValidatedAt string `json:"validated_at"`
}

// Tracker lists every live program under prefix with its QC status.
func (s *Store) Tracker(prefix string) ([]TrackerRow, error) {
	p, err := core.NormPath(prefix)
	if err != nil {
		return nil, err
	}
	frag, args := underPrefix("p.path", p)
	// A program's reviews are those since its file was last added: the
	// reviews of a program deleted from its path are not its own.
	const own = ` AND r.rev >= COALESCE((SELECT MAX(f.rev) FROM file_changes f WHERE f.path = p.path AND f.action = 'A'), 0)`
	rows, err := s.db.Query(`SELECT p.path, p.role, p.state, p.state_rev, p.validated_rev, p.qc_path, p.updated_at,
		COALESCE((SELECT MAX(f.rev) FROM file_changes f WHERE f.path = p.path), 0),
		COALESCE((SELECT c.author FROM file_changes f JOIN changesets c ON c.rev = f.rev WHERE f.path = p.path ORDER BY f.rev DESC LIMIT 1), ''),
		COALESCE((SELECT u.username FROM locks l JOIN users u ON u.id = l.user_id WHERE l.path = p.path), ''),
		COALESCE((SELECT r.id FROM reviews r WHERE r.path = p.path AND r.state = 'open'), 0),
		COALESCE((SELECT u.username FROM reviews r JOIN users u ON u.id = r.reviewer_id WHERE r.path = p.path AND r.state = 'open'), ''),
		COALESCE((SELECT u.username FROM reviews r JOIN users u ON u.id = r.reviewer_id WHERE r.path = p.path AND r.state = 'approved'`+own+` ORDER BY r.id DESC LIMIT 1), ''),
		COALESCE((SELECT c.created_at FROM file_changes f JOIN changesets c ON c.rev = f.rev WHERE f.path = p.path ORDER BY f.rev DESC LIMIT 1), ''),
		COALESCE((SELECT r.state FROM reviews r WHERE r.path = p.path AND r.state != 'superseded'`+own+` ORDER BY r.id DESC LIMIT 1), ''),
		COALESCE((SELECT u.username FROM reviews r JOIN users u ON u.id = r.reviewer_id WHERE r.path = p.path AND r.state != 'superseded'`+own+` ORDER BY r.id DESC LIMIT 1), ''),
		COALESCE((SELECT r.closed_at FROM reviews r WHERE r.path = p.path AND r.state = 'approved'`+own+` ORDER BY r.id DESC LIMIT 1), '')
		FROM programs p WHERE p.state != 'retired' AND p.role = 'production' AND `+frag+` ORDER BY p.path`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrackerRow
	for rows.Next() {
		var r TrackerRow
		if err := rows.Scan(&r.Path, &r.Role, &r.State, &r.StateRev, &r.ValidatedRev, &r.QCPath, &r.UpdatedAt,
			&r.HeadRev, &r.LastAuthor, &r.LockOwner, &r.OpenReview, &r.Reviewer, &r.LastReviewer,
			&r.ChangedAt, &r.LastReview, &r.LastReviewBy, &r.ValidatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		prog, err := getProgram(s.db, out[i].Path)
		if err == nil {
			out[i].Deps = prog.Deps
		}
	}
	return out, nil
}

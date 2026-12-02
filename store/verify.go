package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// Anchor is a checkpoint of both hash chains. Recording anchors outside the
// Willow server (a ticket, a validation record, WORM storage) lets `willow
// verify` detect a wholesale rollback to an older but self-consistent database.
type Anchor struct {
	Rev         int64  `json:"rev"`
	ChangesetID string `json:"changeset_id"`
	AuditSeq    int64  `json:"audit_seq"`
	AuditHash   string `json:"audit_hash"`
}

type VerifyReport struct {
	Changesets int      `json:"changesets"`
	Blobs      int      `json:"blobs"`
	Audit      int      `json:"audit_events"`
	Signatures int      `json:"signatures"`
	Reviews    int      `json:"reviews"`
	Outputs    int      `json:"outputs"`
	Head       Anchor   `json:"head"`
	Problems   []string `json:"problems"`
	// Extension is what the repository's extension checked (Extension.Verify).
	Extension []Counted `json:"extension,omitempty"`
	// NotChecked says what was not checked, for a repository opened with
	// OpenToVerify that another server runs: what that server keeps in it.
	NotChecked string `json:"not_checked,omitempty"`
}

// Counted is how many of something a verification checked.
type Counted struct {
	What string `json:"what"` // in the plural: "two-factor secrets"
	N    int    `json:"n"`
}

func (r *VerifyReport) fail(f string, a ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(f, a...))
}

// Problem reports something an extension's Verify found wrong.
func (r *VerifyReport) Problem(format string, a ...any) { r.fail(format, a...) }

// Count reports how many of something an extension's Verify checked.
func (r *VerifyReport) Count(what string, n int) {
	r.Extension = append(r.Extension, Counted{what, n})
}

// Verify re-checks every integrity property Willow relies on, reading one
// consistent snapshot (work goes on while it runs, and is not in it):
//   - the changeset chain and every referenced blob;
//   - the audit chain;
//   - every signature: its hash, its scope hash, that its path/rev/blob
//     columns are the signed program pin, that it is recorded in the audit
//     chain (and vice versa), and that an approval was signed by the
//     review's assigned reviewer;
//   - every review's scope hash, and that approved reviews carry a matching
//     approval signature;
//   - every revision's changeset id, every review's program, requester,
//     reviewer and state, every user's site role and active flag, and every
//     comment (those made before comments were hashed only by their
//     number), against what the audit chain recorded of them;
//   - that every validated program's current scope (program, QC program,
//     dependencies) is exactly what its latest approval signed;
//   - every output record against the digest in the audit chain, and every
//     output log blob;
//   - what the repository's extension checks of its own tables
//     (Extension.Verify).
//
// If anchors are given, both chains must still contain them.
func (s *Store) Verify(anchors []Anchor) (*VerifyReport, error) {
	r := &VerifyReport{Problems: []string{}}
	err := s.snapshot(func(t *sql.Tx) error { return s.verify(t, anchors, r) })
	return r, err
}

func (s *Store) verify(t *sql.Tx, anchors []Anchor, r *VerifyReport) error {
	// What is verified is the repository this store may use, and all of it;
	// or, of one opened only to verify, all that is Willow's.
	if !s.readOnly {
		if err := s.admit(t); err != nil {
			return err
		}
	} else if o, err := s.runBy(t); err != nil {
		return err
	} else if o != nil && o.name != "" {
		r.NotChecked = fmt.Sprintf("what %s keeps in this repository ('%s verify' checks it)", o.name, o.name)
	} else if o != nil {
		r.NotChecked = fmt.Sprintf("what the server that runs this repository keeps in it (table %s): that server's own verify checks it", o.table)
	}
	blobOK := map[string]bool{}
	checkBlob := func(h, where string) {
		if h == "" {
			return
		}
		if ok, seen := blobOK[h]; seen {
			if !ok {
				r.fail("%s: object %s is missing or corrupt", where, h)
			}
			return
		}
		err := s.Blobs.Verify(h)
		blobOK[h] = err == nil
		if err != nil {
			r.fail("%s: %v", where, err)
		}
	}

	// ---- changeset chain
	rows, err := t.Query("SELECT " + changesetCols + " FROM changesets ORDER BY rev")
	if err != nil {
		return err
	}
	var css []Changeset
	for rows.Next() {
		c, err := scanChangeset(rows)
		if err != nil {
			rows.Close()
			return err
		}
		css = append(css, *c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	prev := GenesisHash
	for i := range css {
		c := &css[i]
		if c.Rev != int64(i+1) {
			r.fail("revision numbering gap at r%d", c.Rev)
		}
		if c.ParentID != prev {
			r.fail("r%d parent %s does not match r%d id %s", c.Rev, c.ParentID, c.Rev-1, prev)
		}
		if c.Changes, err = changes(t, c.Rev); err != nil {
			return err
		}
		if c.Version == 1 {
			for _, f := range c.Changes {
				if f.Exec || f.From != "" || f.FromRev != 0 {
					r.fail("r%d is a version 1 changeset, which cannot record an executable flag or a rename, but %s has one", c.Rev, f.Path)
				}
			}
		}
		if got := changesetID(c); got != c.ID {
			r.fail("r%d content does not match its id (stored %s, computed %s)", c.Rev, c.ID, got)
		}
		for _, f := range c.Changes {
			checkBlob(f.Blob, fmt.Sprintf("r%d %s", c.Rev, f.Path))
		}
		prev = c.ID
		r.Head.Rev, r.Head.ChangesetID = c.Rev, c.ID
	}
	r.Changesets = len(css)

	// ---- audit chain; collect what it records of signatures, outputs,
	// users, reviews and comments, to hold the tables against below
	auditSigs := map[string]bool{}
	auditOutputs := map[string]bool{}
	type auditUser struct {
		role   string
		active bool
	}
	auditUsers := map[string]*auditUser{}
	type auditReview struct{ path, requester, reviewer, scopeHash, state string }
	auditReviews := map[int64]*auditReview{}
	type auditComment struct {
		review int64
		author string
		line   int
		hash   string
	}
	auditComments := map[int64]auditComment{}
	// Comments made before the trail recorded which comment an event was
	// about. Each review holds one for every such discussion comment and
	// request for changes, and one for such an approval if its signature
	// says that something was said.
	type unnamed struct{ owed, found int }
	unnamedComments := map[int64]*unnamed{}
	var unnamedApprovals []int64
	unnamedOf := func(review int64) *unnamed {
		if unnamedComments[review] == nil {
			unnamedComments[review] = &unnamed{}
		}
		return unnamedComments[review]
	}
	auditCommits := map[int64]string{} // revision -> changeset id
	arows, err := t.Query("SELECT seq, at, username, action, target, detail, prev_hash, hash FROM audit ORDER BY seq")
	if err != nil {
		return err
	}
	prev = GenesisHash
	var n int64
	for arows.Next() {
		e := auditHashInput{Version: 1}
		var d, h string
		if err := arows.Scan(&e.Seq, &e.At, &e.Username, &e.Action, &e.Target, &d, &e.PrevHash, &h); err != nil {
			arows.Close()
			return err
		}
		e.Detail = json.RawMessage(d)
		n++
		if e.Seq != n {
			r.fail("audit sequence gap at %d", e.Seq)
		}
		if e.PrevHash != prev {
			r.fail("audit event %d does not chain to the previous event", e.Seq)
		}
		if core.HashObject(e) != h {
			r.fail("audit event %d content does not match its hash", e.Seq)
		}
		prev = h
		r.Head.AuditSeq, r.Head.AuditHash = e.Seq, h
		var det struct {
			Signature string `json:"signature"`
			Digest    string `json:"digest"`
			Role      string `json:"role"`
			Active    bool   `json:"active"`
			Review    int64  `json:"review"`
			Reviewer  string `json:"reviewer"`
			Comment   *int64 `json:"comment"`
			Line      int    `json:"line"`
			ScopeHash string `json:"scope_hash"`
			SHA256    string `json:"sha256"`
			ID        string `json:"id"`
		}
		json.Unmarshal(e.Detail, &det)
		switch e.Action {
		case "signature":
			auditSigs[det.Signature] = true
		case "output.record":
			auditOutputs[det.Digest] = true
		case "user.create":
			auditUsers[e.Target] = &auditUser{role: det.Role, active: true}
		case "user.role":
			if u := auditUsers[e.Target]; u != nil {
				u.role = det.Role
			}
		case "user.active":
			if u := auditUsers[e.Target]; u != nil {
				u.active = det.Active
			}
		case "review.open":
			auditReviews[det.Review] = &auditReview{path: e.Target, requester: e.Username, reviewer: det.Reviewer, scopeHash: det.ScopeHash, state: ReviewOpen}
		case "commit":
			var rev int64
			if _, err := fmt.Sscanf(e.Target, "r%d", &rev); err == nil {
				auditCommits[rev] = det.ID
			}
		case "review.approve", "review.changes_requested", "review.withdraw":
			if x := auditReviews[det.Review]; x != nil {
				x.state = map[string]string{"review.approve": ReviewApproved,
					"review.changes_requested": ReviewChangesRequested, "review.withdraw": ReviewWithdrawn}[e.Action]
			}
			// The conclusion is kept as a comment.
			switch {
			case det.Comment == nil && e.Action == "review.approve":
				unnamedApprovals = append(unnamedApprovals, det.Review)
			case det.Comment == nil && e.Action == "review.changes_requested":
				unnamedOf(det.Review).owed++
			case det.Comment != nil && *det.Comment != 0:
				auditComments[*det.Comment] = auditComment{review: det.Review, author: e.Username, hash: det.SHA256}
			}
		case "program.invalidated":
			// as invalidateStates does: the program's open review is superseded
			for _, x := range auditReviews {
				if x.path == e.Target && x.state == ReviewOpen {
					x.state = ReviewSuperseded
				}
			}
		case "review.comment":
			var review int64
			if _, err := fmt.Sscanf(e.Target, "review/%d", &review); err != nil {
				break
			}
			if det.Comment == nil {
				unnamedOf(review).owed++
			} else {
				auditComments[*det.Comment] = auditComment{review: review, author: e.Username, line: det.Line, hash: det.SHA256}
			}
		}
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return err
	}
	r.Audit = int(n)

	// ---- reviews (all of them)
	type reviewRow struct {
		id                 int64
		path, state, scope string
		scopeHash          string
		requester          string
		reviewer           string
		rev                int64
		blob               string
	}
	reviews := map[int64]reviewRow{}
	rrows, err := t.Query(`SELECT r.id, r.path, r.state, r.scope, r.scope_hash, COALESCE(q.username, ''), COALESCE(u.username, ''), r.rev, r.blob
		FROM reviews r LEFT JOIN users u ON u.id = r.reviewer_id LEFT JOIN users q ON q.id = r.requester_id`)
	if err != nil {
		return err
	}
	for rrows.Next() {
		var x reviewRow
		if err := rrows.Scan(&x.id, &x.path, &x.state, &x.scope, &x.scopeHash, &x.requester, &x.reviewer, &x.rev, &x.blob); err != nil {
			rrows.Close()
			return err
		}
		reviews[x.id] = x
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return err
	}
	r.Reviews = len(reviews)
	for _, x := range reviews {
		if core.HashBytes([]byte(x.scope)) != x.scopeHash {
			r.fail("review #%d scope does not match its hash", x.id)
		}
		var sc ReviewScope
		if json.Unmarshal([]byte(x.scope), &sc) != nil || sc.Program.Path != x.path || sc.Program.Rev != x.rev || sc.Program.Blob != x.blob {
			r.fail("review #%d program, revision or content differs from its scope", x.id)
		}
	}

	// ---- revisions, reviews, their comments and the users, against the
	// audit chain: a row changed, added or removed directly in the database
	// differs from what the chain recorded of it. The changeset chain alone
	// cannot show that its newest revisions were cut off.
	for i := range css {
		switch id, ok := auditCommits[css[i].Rev]; {
		case !ok:
			r.fail("r%d is not recorded in the audit trail", css[i].Rev)
		case id != css[i].ID:
			r.fail("r%d is changeset %s, but the audit trail recorded %s", css[i].Rev, css[i].ID, id)
		}
		delete(auditCommits, css[i].Rev)
	}
	for _, rev := range sortedKeys(auditCommits) {
		r.fail("audit trail records r%d, which is missing from the changeset chain (cut off?)", rev)
	}
	for _, id := range sortedKeys(auditReviews) {
		a := auditReviews[id]
		switch x, ok := reviews[id]; {
		case !ok:
			r.fail("audit trail records review #%d of %s, which is missing from the review table (excised?)", id, a.path)
		case x.path != a.path || x.requester != a.requester || x.reviewer != a.reviewer:
			r.fail("review #%d is of %s, requested by %s of %s, but the audit trail recorded it as of %s, requested by %s of %s",
				id, x.path, x.requester, x.reviewer, a.path, a.requester, a.reviewer)
		case x.state != ReviewApproved && x.scopeHash != a.scopeHash:
			// Approval replaces the scope with what was signed, which the
			// signature holds; until then it is what the request recorded.
			r.fail("review #%d does not have the scope the audit trail recorded when it was requested", id)
		case x.state != a.state:
			r.fail("review #%d is %s, but the audit trail last recorded it as %s", id, x.state, a.state)
		}
	}
	for _, id := range sortedKeys(reviews) {
		if auditReviews[id] == nil {
			r.fail("review #%d is not recorded in the audit trail", id)
		}
	}
	for _, review := range unnamedApprovals {
		// The signature, whose hash is checked below, holds what was said.
		var said string
		err := t.QueryRow("SELECT comment FROM signatures WHERE review_id = ? AND meaning = ?", review, MeaningApproved).Scan(&said)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if strings.TrimSpace(said) != "" {
			unnamedOf(review).owed++
		}
	}
	crows, err := t.Query("SELECT c.id, c.review_id, COALESCE(u.username, ''), c.line, c.body FROM review_comments c LEFT JOIN users u ON u.id = c.user_id ORDER BY c.id")
	if err != nil {
		return err
	}
	for crows.Next() {
		var id, review int64
		var line int
		var author, body string
		if err := crows.Scan(&id, &review, &author, &line, &body); err != nil {
			crows.Close()
			return err
		}
		if a, ok := auditComments[id]; ok {
			if a != (auditComment{review, author, line, core.HashBytes([]byte(body))}) {
				r.fail("comment %d on review #%d is not the comment the audit trail recorded", id, review)
			}
			delete(auditComments, id)
		} else if u := unnamedOf(review); u.found == u.owed {
			r.fail("comment %d on review #%d is not recorded in the audit trail", id, review)
		} else if u.found++; author == "" {
			r.fail("comment %d on review #%d was made by a user who is not in the user table", id, review)
		}
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return err
	}
	for _, id := range sortedKeys(auditComments) {
		r.fail("audit trail records comment %d on review #%d, which is missing from the comment table (excised?)", id, auditComments[id].review)
	}
	for _, id := range sortedKeys(unnamedComments) {
		if u := unnamedComments[id]; u.found < u.owed {
			r.fail("audit trail records %d comments on review #%d from before it named them, and the comment table holds %d (excised?)", u.owed, id, u.found)
		}
	}
	urows, err := t.Query("SELECT username, role, active FROM users")
	if err != nil {
		return err
	}
	for urows.Next() {
		var name, role string
		var active bool
		if err := urows.Scan(&name, &role, &active); err != nil {
			urows.Close()
			return err
		}
		switch a := auditUsers[name]; {
		case a == nil:
			r.fail("user %s is not recorded in the audit trail", name)
		case a.role != role:
			r.fail("user %s has the role %s, but the audit trail last recorded %s", name, role, a.role)
		case a.active != active:
			r.fail("user %s is active=%v, but the audit trail last recorded active=%v", name, active, a.active)
		}
		delete(auditUsers, name)
	}
	urows.Close()
	if err := urows.Err(); err != nil {
		return err
	}
	for _, name := range sortedKeys(auditUsers) {
		r.fail("audit trail records user %s, who is missing from the user table", name)
	}

	// ---- signatures
	type sigRow struct {
		id                int64
		in                signatureHashInput
		scope, path, blob string
		rev               int64
		hash              string
	}
	approvals := map[int64]sigRow{} // review id -> approval signature
	srows, err := t.Query("SELECT id, signer, signer_name, meaning, review_id, scope, scope_hash, comment, signed_at, hash, path, rev, blob FROM signatures ORDER BY id")
	if err != nil {
		return err
	}
	var sigs []sigRow
	for srows.Next() {
		var g sigRow
		g.in.Version = 1
		if err := srows.Scan(&g.id, &g.in.Signer, &g.in.SignerName, &g.in.Meaning, &g.in.ReviewID, &g.scope, &g.in.ScopeHash,
			&g.in.Comment, &g.in.SignedAt, &g.hash, &g.path, &g.rev, &g.blob); err != nil {
			srows.Close()
			return err
		}
		sigs = append(sigs, g)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return err
	}
	for _, g := range sigs {
		r.Signatures++
		if core.HashObject(g.in) != g.hash {
			r.fail("signature %d content does not match its hash", g.id)
		}
		if core.HashBytes([]byte(g.scope)) != g.in.ScopeHash {
			r.fail("signature %d scope does not match its scope hash", g.id)
		}
		var sc ReviewScope
		if json.Unmarshal([]byte(g.scope), &sc) != nil || sc.Program.Path != g.path || sc.Program.Rev != g.rev || sc.Program.Blob != g.blob {
			r.fail("signature %d path, revision or content differs from the scope it signed", g.id)
		}
		if !auditSigs[g.hash] {
			r.fail("signature %d is not recorded in the audit trail", g.id)
		}
		delete(auditSigs, g.hash)
		if g.in.Meaning == MeaningApproved {
			rv, ok := reviews[g.in.ReviewID]
			switch {
			case !ok:
				r.fail("approval signature %d refers to review #%d, which does not exist", g.id, g.in.ReviewID)
			case rv.reviewer != g.in.Signer:
				r.fail("approval signature %d was made by %s, not review #%d's reviewer %s", g.id, g.in.Signer, rv.id, rv.reviewer)
			case rv.path != g.path:
				r.fail("approval signature %d is for %s, not review #%d's program %s", g.id, g.path, rv.id, rv.path)
			default:
				approvals[g.in.ReviewID] = g
			}
		}
	}
	for h := range auditSigs {
		r.fail("audit trail records signature %s, which is missing from the signature table (excised?)", h)
	}
	for _, x := range reviews {
		if x.state == ReviewApproved {
			if g, ok := approvals[x.id]; !ok || g.in.ScopeHash != x.scopeHash {
				r.fail("review #%d is approved without a matching approval signature", x.id)
			}
		}
	}

	// ---- validated programs: current scope must be exactly the signed one
	prow, err := t.Query(`SELECT path, validated_rev FROM programs WHERE state = 'validated'`)
	if err != nil {
		return err
	}
	type pv struct {
		path string
		rev  int64
	}
	var validated []pv
	for prow.Next() {
		var x pv
		prow.Scan(&x.path, &x.rev)
		validated = append(validated, x)
	}
	prow.Close()
	if err := prow.Err(); err != nil {
		return err
	}
	for _, x := range validated {
		var latest int64
		for id, rv := range reviews {
			if rv.path == x.path && rv.state == ReviewApproved && id > latest {
				latest = id
			}
		}
		g, ok := approvals[latest]
		if latest == 0 || !ok {
			r.fail("%s is marked validated without an approval signature", x.path)
			continue
		}
		var signed ReviewScope
		json.Unmarshal([]byte(g.scope), &signed)
		prog, err := getProgram(t, x.path)
		if err != nil {
			return err
		}
		cur, err := currentScope(t, prog, true)
		if err != nil {
			r.fail("%s is marked validated but its scope cannot be resolved: %v", x.path, err)
			continue
		}
		cur.SinceRev = signed.SinceRev
		if cur.hash() != g.in.ScopeHash || signed.Program.Rev != x.rev {
			r.fail("%s is marked validated, but its program, QC program or dependencies are not what review #%d signed", x.path, latest)
		}
	}

	// ---- outputs
	orows, err := t.Query(outputSelect + " ORDER BY o.id")
	if err != nil {
		return err
	}
	var outs []Output
	for orows.Next() {
		o, err := scanOutput(orows)
		if err != nil {
			orows.Close()
			return err
		}
		outs = append(outs, *o)
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return err
	}
	for i := range outs {
		o := &outs[i]
		r.Outputs++
		d := outputDigest(o)
		if !auditOutputs[d] {
			r.fail("output record %d (%s) does not match the audit trail", o.ID, o.Path)
		}
		delete(auditOutputs, d)
		checkBlob(o.LogBlob, fmt.Sprintf("output %d log", o.ID))
	}
	for d := range auditOutputs {
		r.fail("audit trail records output %s, which is missing or altered in the output table", d)
	}
	r.Blobs = len(blobOK)

	// ---- what the extension keeps, in the same snapshot
	if s.ext != nil && s.ext.Verify != nil {
		if err := s.ext.Verify(t, r); err != nil {
			return err
		}
	}

	// ---- anchors
	for _, a := range anchors {
		var id, h string
		if a.Rev > 0 && (t.QueryRow("SELECT id FROM changesets WHERE rev = ?", a.Rev).Scan(&id) != nil || id != a.ChangesetID) {
			r.fail("anchor r%d %s is not in the changeset chain (rollback or rewrite?)", a.Rev, a.ChangesetID)
		}
		if a.AuditSeq > 0 && (t.QueryRow("SELECT hash FROM audit WHERE seq = ?", a.AuditSeq).Scan(&h) != nil || h != a.AuditHash) {
			r.fail("anchor audit #%d %s is not in the audit chain (rollback or rewrite?)", a.AuditSeq, a.AuditHash)
		}
	}
	return nil
}

// sortedKeys returns a map's keys in order, so that problems are reported in
// the same order every time.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

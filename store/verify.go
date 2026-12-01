package store

import (
	"database/sql"
	"encoding/json"
	"fmt"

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
	TwoFactor  int      `json:"two_factor_secrets"`
	Head       Anchor   `json:"head"`
	Problems   []string `json:"problems"`
}

func (r *VerifyReport) fail(f string, a ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(f, a...))
}

// Verify re-checks every integrity property Willow relies on, reading one
// consistent snapshot (writers wait while it runs):
//   - the changeset chain and every referenced blob;
//   - the audit chain;
//   - every signature: its hash, its scope hash, that its path/rev/blob
//     columns are the signed program pin, that it is recorded in the audit
//     chain (and vice versa), and that an approval was signed by the
//     review's assigned reviewer;
//   - every review's scope hash, and that approved reviews carry a matching
//     approval signature;
//   - that every validated program's current scope (program, QC program,
//     dependencies) is exactly what its latest approval signed;
//   - every output record against the digest in the audit chain, and every
//     output log blob;
//   - that every two-factor secret is encrypted and opens with the secret key.
//
// If anchors are given, both chains must still contain them.
func (s *Store) Verify(anchors []Anchor) (*VerifyReport, error) {
	r := &VerifyReport{Problems: []string{}}
	err := s.tx(func(t *sql.Tx) error { return s.verify(t, anchors, r) })
	return r, err
}

func (s *Store) verify(t *sql.Tx, anchors []Anchor, r *VerifyReport) error {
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

	// ---- audit chain; collect signature and output digests it records
	auditSigs := map[string]bool{}
	auditOutputs := map[string]bool{}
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
		}
		json.Unmarshal(e.Detail, &det)
		switch e.Action {
		case "signature":
			auditSigs[det.Signature] = true
		case "output.record":
			auditOutputs[det.Digest] = true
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
		reviewer           string
		rev                int64
		blob               string
	}
	reviews := map[int64]reviewRow{}
	rrows, err := t.Query(`SELECT r.id, r.path, r.state, r.scope, r.scope_hash, u.username, r.rev, r.blob FROM reviews r JOIN users u ON u.id = r.reviewer_id`)
	if err != nil {
		return err
	}
	for rrows.Next() {
		var x reviewRow
		if err := rrows.Scan(&x.id, &x.path, &x.state, &x.scope, &x.scopeHash, &x.reviewer, &x.rev, &x.blob); err != nil {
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

	// ---- two-factor secrets: each must open with the secret key, for its own user
	frows, err := t.Query("SELECT f.user_id, COALESCE(u.username, ''), f.secret FROM two_factor f LEFT JOIN users u ON u.id = f.user_id ORDER BY f.user_id")
	if err != nil {
		return err
	}
	for frows.Next() {
		var id int64
		var name, sealed string
		if err := frows.Scan(&id, &name, &sealed); err != nil {
			frows.Close()
			return err
		}
		r.TwoFactor++
		if _, err := s.openSecret(id, sealed); err != nil {
			r.fail("%s: %v", name, err)
		}
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return err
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

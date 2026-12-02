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

// Output status values. A status describes the code side of provenance only:
// raw data delivered from outside Willow (EDC extracts, external SDTM) is
// tracked by hash, so a changed input file is only detected when it is itself
// a recorded output (for example ADSL feeding ADAE).
const (
	OutputValidated   = "validated"   // produced by exactly the validated program and dependencies
	OutputUnvalidated = "unvalidated" // code is current but not (yet) validated
	OutputStale       = "stale"       // program, a dependency or an upstream output changed since the run
)

// OutputInput is one input of a run, identified by content hash, with an
// optional external location reference (dataset library path, data cut id).
type OutputInput struct {
	Name     string `json:"name"`
	Hash     string `json:"hash"`
	Location string `json:"location,omitempty"`
}

// RecordOutputRequest describes one run that produced one output. The client
// must only send pins for files that are byte-identical to committed content.
type RecordOutputRequest struct {
	Path        string            `json:"path"`
	Hash        string            `json:"hash"`
	Program     Pin               `json:"program"`
	Deps        []Pin             `json:"deps"`
	LogBlob     string            `json:"log_blob,omitempty"`
	Inputs      []OutputInput     `json:"inputs"`
	Environment map[string]string `json:"environment"`
}

type Output struct {
	ID           int64             `json:"id"`
	Path         string            `json:"path"`
	Hash         string            `json:"hash"`
	Program      Pin               `json:"program"`
	Deps         []Pin             `json:"deps"`
	LogBlob      string            `json:"log_blob,omitempty"`
	Inputs       []OutputInput     `json:"inputs"`
	Environment  map[string]string `json:"environment"`
	RunBy        string            `json:"run_by"`
	RecordedAt   string            `json:"recorded_at"`
	Status       string            `json:"status"`
	StatusReason string            `json:"status_reason,omitempty"`
	// ReasonPaths are the files StatusReason names; callers hide the reason
	// from users who cannot access all of them.
	ReasonPaths []string `json:"-"`
}

// RedactReason replaces a status reason that names files the viewer cannot
// access.
func (o *Output) RedactReason(a *Access) {
	if !a.CanAll(o.ReasonPaths...) {
		o.StatusReason = "a file you do not have access to has changed"
	}
}

// verifyPin checks that a pin names committed content and normalises its rev
// to the revision that last changed the file.
func verifyPin(q querier, pin *Pin) error {
	p, err := core.MustFilePath(pin.Path)
	if err != nil {
		return err
	}
	pin.Path = p
	e, err := fileAt(q, p, pin.Rev)
	if err != nil {
		return err
	}
	if e == nil || e.Blob != pin.Blob {
		return core.BadRequest("%s at r%d does not match the content that was run; commit it first", p, pin.Rev)
	}
	pin.Rev = e.Rev
	return nil
}

// RecordOutput stores the provenance of one output.
func (s *Store) RecordOutput(u *User, req RecordOutputRequest) (*Output, error) {
	if err := requireWriter(u); err != nil {
		return nil, err
	}
	p, err := core.MustFilePath(req.Path)
	if err != nil {
		return nil, err
	}
	if !core.IsHash(req.Hash) {
		return nil, core.BadRequest("output hash must be a sha256 hex digest")
	}
	for _, in := range req.Inputs {
		if !core.IsHash(in.Hash) || strings.TrimSpace(in.Name) == "" {
			return nil, core.BadRequest("each input needs a name and a sha256 hash")
		}
	}
	if req.LogBlob != "" && (!s.Blobs.Has(req.LogBlob) || !s.canAttach(s.db, u, req.LogBlob)) {
		return nil, core.BadRequest("log has not been uploaded")
	}
	var id int64
	err = s.tx(func(t *sql.Tx) error {
		// Recording an output changes the project the output is in (the
		// program and dependencies it names need only be readable).
		if err := requireLevel(t, u, LevelContribute, p); err != nil {
			return err
		}
		acc, err := loadAccess(t, u)
		if err != nil {
			return err
		}
		// Named as they are stored, so that no other spelling of a path
		// passes for a different one.
		pins := []*Pin{&req.Program}
		for i := range req.Deps {
			pins = append(pins, &req.Deps[i])
		}
		for _, pin := range pins {
			if pin.Path, err = core.MustFilePath(pin.Path); err != nil {
				return err
			}
			if err := acc.RequireLevel(LevelRead, pin.Path); err != nil {
				return err
			}
		}
		if err := verifyPin(t, &req.Program); err != nil {
			return err
		}
		declared := map[string]bool{}
		if prog, err := getProgram(t, req.Program.Path); err == nil {
			for _, d := range prog.Deps {
				declared[d] = true
			}
		}
		for i := range req.Deps {
			if err := verifyPin(t, &req.Deps[i]); err != nil {
				return err
			}
			delete(declared, req.Deps[i].Path)
		}
		if len(declared) > 0 {
			// A dependency the caller cannot see is not named to them.
			missing, hidden := []string{}, 0
			for d := range declared {
				if acc.Can(d) {
					missing = append(missing, d)
				} else {
					hidden++
				}
			}
			sort.Strings(missing)
			if hidden > 0 {
				missing = append(missing, fmt.Sprintf("%d in an area you have no access to", hidden))
			}
			return core.BadRequest("run is missing declared dependencies: %s", strings.Join(missing, ", "))
		}
		sort.Slice(req.Deps, func(i, j int) bool { return req.Deps[i].Path < req.Deps[j].Path })
		if req.Deps == nil {
			req.Deps = []Pin{}
		}
		if req.Inputs == nil {
			req.Inputs = []OutputInput{}
		}
		if req.Environment == nil {
			req.Environment = map[string]string{}
		}
		at := core.Now()
		res, err := t.Exec(`INSERT INTO outputs(path, hash, program_path, program_rev, program_blob, deps, log_blob, inputs, environment, user_id, recorded_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, p, req.Hash, req.Program.Path, req.Program.Rev, req.Program.Blob,
			string(core.Canonical(req.Deps)), req.LogBlob, string(core.Canonical(req.Inputs)), string(core.Canonical(req.Environment)), u.ID, at)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		digest := outputDigest(&Output{ID: id, Path: p, Hash: req.Hash, Program: req.Program, Deps: req.Deps, LogBlob: req.LogBlob,
			Inputs: req.Inputs, Environment: req.Environment, RunBy: u.Username, RecordedAt: at})
		return appendAudit(t, u, "output.record", p, map[string]any{
			"id": id, "hash": req.Hash, "program": fmt.Sprintf("%s@r%d", req.Program.Path, req.Program.Rev), "digest": digest,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.Output(id)
}

// outputHashInput is everything an output record asserts. Its digest is
// written into the audit chain so the record cannot change unnoticed.
type outputHashInput struct {
	Version     int               `json:"v"`
	ID          int64             `json:"id"`
	Path        string            `json:"path"`
	Hash        string            `json:"hash"`
	Program     Pin               `json:"program"`
	Deps        []Pin             `json:"deps"`
	LogBlob     string            `json:"log_blob"`
	Inputs      []OutputInput     `json:"inputs"`
	Environment map[string]string `json:"environment"`
	RunBy       string            `json:"run_by"`
	RecordedAt  string            `json:"recorded_at"`
}

func outputDigest(o *Output) string {
	deps, inputs, env := o.Deps, o.Inputs, o.Environment
	if deps == nil {
		deps = []Pin{}
	}
	if inputs == nil {
		inputs = []OutputInput{}
	}
	if env == nil {
		env = map[string]string{}
	}
	return core.HashObject(outputHashInput{1, o.ID, o.Path, o.Hash, o.Program, deps, o.LogBlob, inputs, env, o.RunBy, o.RecordedAt})
}

const outputSelect = `SELECT o.id, o.path, o.hash, o.program_path, o.program_rev, o.program_blob, o.deps, o.log_blob, o.inputs, o.environment, u.username, o.recorded_at
	FROM outputs o JOIN users u ON u.id = o.user_id`

func scanOutput(row interface{ Scan(...any) error }) (*Output, error) {
	var o Output
	var deps, inputs, env string
	err := row.Scan(&o.ID, &o.Path, &o.Hash, &o.Program.Path, &o.Program.Rev, &o.Program.Blob, &deps, &o.LogBlob, &inputs, &env, &o.RunBy, &o.RecordedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NotFound("output not found")
	}
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		raw string
		v   any
	}{{deps, &o.Deps}, {inputs, &o.Inputs}, {env, &o.Environment}} {
		if err := json.Unmarshal([]byte(f.raw), f.v); err != nil {
			return nil, fmt.Errorf("output %d has a damaged record: %w", o.ID, err)
		}
	}
	return &o, nil
}

func (s *Store) Output(id int64) (*Output, error) {
	o, err := scanOutput(s.db.QueryRow(outputSelect+" WHERE o.id = ?", id))
	if err != nil {
		return nil, err
	}
	s.statusOf(o, map[int64]*Output{}, 0)
	return o, nil
}

// OutputBefore returns the newest output recorded before output id whose
// content has this hash, or nil if there is none: the run that made a file
// which a later run read.
func (s *Store) OutputBefore(hash string, id int64) (*Output, error) {
	var prev int64
	err := s.db.QueryRow("SELECT id FROM outputs WHERE hash = ? AND id < ? ORDER BY id DESC LIMIT 1", hash, id).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.Output(prev)
}

// Outputs returns the latest record for every output path under prefix.
func (s *Store) Outputs(prefix string) ([]Output, error) {
	p, err := core.NormPath(prefix)
	if err != nil {
		return nil, err
	}
	frag, args := underPrefix("path", p)
	return s.queryOutputs(outputSelect+" WHERE o.id IN (SELECT MAX(id) FROM outputs WHERE "+frag+" GROUP BY path) ORDER BY o.path", args...)
}

// OutputHistory returns every recorded run of one output path, newest first.
func (s *Store) OutputHistory(path string) ([]Output, error) {
	p, err := core.MustFilePath(path)
	if err != nil {
		return nil, err
	}
	return s.queryOutputs(outputSelect+" WHERE o.path = ? ORDER BY o.id DESC", p)
}

// OutputsOfProgram returns the latest outputs produced by a program.
func (s *Store) OutputsOfProgram(path string) ([]Output, error) {
	return s.queryOutputs(outputSelect+" WHERE o.id IN (SELECT MAX(id) FROM outputs WHERE program_path = ? GROUP BY path) ORDER BY o.path", path)
}

func (s *Store) queryOutputs(q string, args ...any) ([]Output, error) {
	out, err := queryOutputsRaw(s.db, q, args...)
	if err != nil {
		return nil, err
	}
	memo := map[int64]*Output{}
	for i := range out {
		s.statusOf(&out[i], memo, 0)
	}
	return out, nil
}

// queryOutputsRaw reads output records without deriving their status.
func queryOutputsRaw(db querier, q string, args ...any) ([]Output, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var out []Output
	for rows.Next() {
		o, err := scanOutput(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, *o)
	}
	rows.Close()
	return out, rows.Err()
}

// maxLineageDepth bounds how far upstream status is followed (SDTM to ADaM to
// TLF chains are a handful of levels deep). Beyond it the output is reported
// unvalidated rather than silently trusted.
const maxLineageDepth = 16

// statusOf derives an output's status from current repository state. memo
// holds outputs whose status is already known (or being computed).
func (s *Store) statusOf(o *Output, memo map[int64]*Output, depth int) {
	set := func(st, why string, paths ...string) {
		o.Status, o.StatusReason, o.ReasonPaths = st, why, paths
	}
	memo[o.ID] = o
	if depth > maxLineageDepth {
		set(OutputUnvalidated, "the chain of inputs behind this output is too long to check")
		return
	}
	h, _ := s.Head()
	cur, _ := fileAt(s.db, o.Program.Path, h)
	if cur == nil {
		set(OutputStale, "program has been deleted")
		return
	}
	if cur.Blob != o.Program.Blob {
		set(OutputStale, fmt.Sprintf("program changed in r%d", cur.Rev), o.Program.Path)
		return
	}
	for _, d := range o.Deps {
		cd, _ := fileAt(s.db, d.Path, h)
		if cd == nil || cd.Blob != d.Blob {
			set(OutputStale, fmt.Sprintf("%s, which the program depends on, changed", d.Path), d.Path)
			return
		}
	}
	prog, _ := getProgram(s.db, o.Program.Path)
	if prog != nil {
		for _, d := range prog.Deps {
			found := false
			for _, od := range o.Deps {
				found = found || od.Path == d
			}
			if !found {
				set(OutputStale, fmt.Sprintf("program now depends on %s, which this run did not record", d), d)
				return
			}
		}
	}
	// Upstream lineage: an input that is itself a recorded output must still
	// be the latest version of that output, and must not itself be stale.
	upstreamUnvalidated := ""
	for _, in := range o.Inputs {
		up, err := scanOutput(s.db.QueryRow(outputSelect+" WHERE o.hash = ? AND o.id < ? ORDER BY o.id DESC LIMIT 1", in.Hash, o.ID))
		if err != nil {
			var we *core.Error
			if errors.As(err, &we) && we.Code == "not_found" {
				continue // not a recorded output: external data
			}
			set(OutputUnvalidated, "the record of an input to this output is damaged; an administrator should run "+s.program+" verify")
			return
		}
		var latest string
		s.db.QueryRow("SELECT hash FROM outputs WHERE path = ? ORDER BY id DESC LIMIT 1", up.Path).Scan(&latest)
		if latest != up.Hash {
			set(OutputStale, fmt.Sprintf("input %s was made again after this run", up.Path), up.Path)
			return
		}
		if known, ok := memo[up.ID]; ok {
			up = known
		} else {
			s.statusOf(up, memo, depth+1)
		}
		{
			switch up.Status {
			case OutputStale:
				set(OutputStale, fmt.Sprintf("input %s is out of date (%s)", up.Path, up.StatusReason), append([]string{up.Path}, up.ReasonPaths...)...)
				return
			case OutputUnvalidated, "":
				// "" means a cycle still being computed: do not trust it.
				upstreamUnvalidated = up.Path
			}
		}
	}
	if prog == nil || prog.State != StateValidated || prog.ValidatedRev != o.Program.Rev {
		set(OutputUnvalidated, "the program is not validated at the revision that made this output")
		return
	}
	if upstreamUnvalidated != "" {
		set(OutputUnvalidated, fmt.Sprintf("input %s is not validated", upstreamUnvalidated), upstreamUnvalidated)
		return
	}
	// A run that used files the program does not declare was not produced
	// by exactly the validated scope.
	declared := map[string]bool{}
	for _, d := range prog.Deps {
		declared[d] = true
	}
	for _, d := range o.Deps {
		if !declared[d.Path] {
			set(OutputUnvalidated, fmt.Sprintf("the run used %s, but the validated program does not list it as a file it depends on", d.Path), d.Path)
			return
		}
	}
	set(OutputValidated, "")
}

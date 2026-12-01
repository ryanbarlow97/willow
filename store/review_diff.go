package store

// ReviewDiff returns the delta a QC reviewer must look at: the program from
// its last validated revision, and the QC program and every dependency from
// the revisions pinned by the previous approved review (or in full, if this is
// the first validation).
func (s *Store) ReviewDiff(id int64) ([]FileDiff, error) {
	return s.ReviewDiffFor(id, nil)
}

// ReviewDiffFor is ReviewDiff for an explicit approval scope, so a signing
// page can show exactly the files its signature form will bind to.
func (s *Store) ReviewDiffFor(id int64, approval *ReviewScope) ([]FileDiff, error) {
	r, err := s.Review(id)
	if err != nil {
		return nil, err
	}
	if approval != nil && r.State == ReviewOpen {
		r.Scope.QC = approval.QC
	}
	prev := priorPins(s.db, r.Path, id, r.Scope.SinceRev)
	pins := []Pin{r.Scope.Program}
	from := []int64{r.Scope.SinceRev}
	qc := r.Scope.QC
	if qc == nil && r.State == ReviewOpen {
		// the QC program is pinned at approval; until then show it at head
		if prog, err := getProgram(s.db, r.Path); err == nil && prog.QCPath != "" {
			if e, err := requireFileAtHead(s.db, prog.QCPath); err == nil {
				qc = &Pin{e.Path, e.Rev, e.Blob}
			}
		}
	}
	if qc != nil {
		pins = append(pins, *qc)
		from = append(from, prev[qc.Path])
	}
	for _, d := range r.Scope.Deps {
		pins = append(pins, d)
		from = append(from, prev[d.Path])
	}
	var out []FileDiff
	for i, p := range pins {
		if from[i] == p.Rev {
			continue // unchanged since the last approval
		}
		fd, err := s.DiffRevs(p.Path, from[i], p.Rev)
		if err != nil {
			return nil, err
		}
		out = append(out, *fd)
	}
	return out, nil
}

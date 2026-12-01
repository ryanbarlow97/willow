// Package diff implements a Myers line diff, unified diff rendering and the
// line attribution step used to derive blame.
package diff

import (
	"bytes"
	"fmt"
	"strings"
)

type OpKind int

const (
	Equal OpKind = iota
	Delete
	Insert
)

// Op is a run of lines: Equal and Delete runs index into a, Insert runs index into b.
type Op struct {
	Kind         OpKind
	AStart, AEnd int
	BStart, BEnd int
}

// SplitLines splits text into lines on "\n" only. Line terminators other than
// the final newline are kept: a "\r" stays part of its line, so converting a
// file between LF and CRLF shows up as a change, exactly as it changes the
// file's hash. A missing final newline is reported by Notes, not hidden.
func SplitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// Notes describes byte-level differences that line diffs do not show well:
// line ending conversions and adding or removing the final newline.
func Notes(a, b []byte) []string {
	var notes []string
	if len(a) == 0 || len(b) == 0 || bytes.Equal(a, b) {
		return nil
	}
	endings := func(x []byte) string {
		crlf := bytes.Count(x, []byte("\r\n"))
		lf := bytes.Count(x, []byte("\n")) - crlf
		switch {
		case crlf > 0 && lf > 0:
			return "mixed"
		case crlf > 0:
			return "CRLF"
		}
		return "LF"
	}
	if ea, eb := endings(a), endings(b); ea != eb {
		switch eb {
		case "mixed":
			notes = append(notes, "Windows (CRLF) and Unix (LF) line endings are now mixed in this file")
		case "CRLF":
			notes = append(notes, "line endings changed from "+ea+" to CRLF (Windows)")
		default:
			notes = append(notes, "line endings changed from "+ea+" to LF (Unix)")
		}
	}
	switch ea, eb := bytes.HasSuffix(a, []byte("\n")), bytes.HasSuffix(b, []byte("\n")); {
	case ea && !eb:
		notes = append(notes, "newline at end of file removed")
	case !ea && eb:
		notes = append(notes, "newline added at end of file")
	}
	return notes
}

// Display strips a trailing carriage return for rendering a line.
func Display(line string) string { return strings.TrimSuffix(line, "\r") }

// IsBinary uses the same heuristic as git: a NUL byte in the first 8 KiB.
func IsBinary(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	return bytes.IndexByte(b, 0) >= 0
}

// Lines computes the edit script turning a into b (Myers' O(ND) algorithm with
// common prefix and suffix trimming).
func Lines(a, b []string) []Op {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	var ops []Op
	if pre > 0 {
		ops = append(ops, Op{Equal, 0, pre, 0, pre})
	}
	ops = append(ops, myers(a[pre:len(a)-suf], b[pre:len(b)-suf], pre, pre)...)
	if suf > 0 {
		ops = append(ops, Op{Equal, len(a) - suf, len(a), len(b) - suf, len(b)})
	}
	return merge(ops)
}

// MaxEditDistance caps diff work. Beyond it the change is reported as a full
// replacement, which is still a correct (if coarse) diff, never "no change".
// Memory use is O(MaxEditDistance^2) words at worst (about 32 MB).
const MaxEditDistance = 2000

func myers(a, b []string, aoff, boff int) []Op {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	replace := []Op{{Delete, aoff, aoff + n, boff, boff}, {Insert, aoff + n, aoff + n, boff, boff + m}}
	if n == 0 {
		return replace[1:]
	}
	if m == 0 {
		return replace[:1]
	}
	max := n + m
	off := max + 1
	v := make([]int, 2*max+3)
	var trace [][]int // trace[d] holds v[k] for k in [-d-1, d+1] before round d
	for d := 0; d <= max; d++ {
		if d > MaxEditDistance {
			return replace
		}
		snap := make([]int, 2*d+3)
		copy(snap, v[off-d-1:off+d+2])
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[off+k] = x
			if x >= n && y >= m {
				return backtrack(trace, a, b, aoff, boff)
			}
		}
	}
	return replace
}

func backtrack(trace [][]int, a, b []string, aoff, boff int) []Op {
	x, y := len(a), len(b)
	var rev []Op
	for d := len(trace) - 1; d >= 0; d-- {
		get := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		var pk int
		if k == -d || (k != d && get(k-1) < get(k+1)) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := get(pk)
		py := px - pk
		for x > px && y > py {
			rev = append(rev, Op{Equal, aoff + x - 1, aoff + x, boff + y - 1, boff + y})
			x--
			y--
		}
		if d > 0 {
			if x == px {
				rev = append(rev, Op{Insert, aoff + x, aoff + x, boff + y - 1, boff + y})
			} else {
				rev = append(rev, Op{Delete, aoff + x - 1, aoff + x, boff + y, boff + y})
			}
		}
		x, y = px, py
	}
	ops := make([]Op, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		ops = append(ops, rev[i])
	}
	return ops
}

// merge coalesces adjacent ops of the same kind.
func merge(ops []Op) []Op {
	var out []Op
	for _, op := range ops {
		if op.AStart == op.AEnd && op.BStart == op.BEnd {
			continue
		}
		if l := len(out); l > 0 && out[l-1].Kind == op.Kind && out[l-1].AEnd == op.AStart && out[l-1].BEnd == op.BStart {
			out[l-1].AEnd, out[l-1].BEnd = op.AEnd, op.BEnd
			continue
		}
		out = append(out, op)
	}
	return out
}

// Line is one rendered line of a diff hunk.
type Line struct {
	Kind OpKind `json:"kind"` // 0 context, 1 removed, 2 added
	Old  int    `json:"old,omitempty"`
	New  int    `json:"new,omitempty"`
	Text string `json:"text"`
}

// Hunk is a group of changes with surrounding context.
type Hunk struct {
	OldStart, OldLines, NewStart, NewLines int
	Lines                                  []Line
	started                                bool
}

// Header renders the unified diff hunk header. As in GNU diff, a side with
// zero lines names the line before the change.
func (h Hunk) Header() string {
	os, ns := h.OldStart, h.NewStart
	if h.OldLines == 0 {
		os--
	}
	if h.NewLines == 0 {
		ns--
	}
	return fmt.Sprintf("@@ -%d,%d +%d,%d @@", os, h.OldLines, ns, h.NewLines)
}

// Hunks groups an edit script into hunks with ctx lines of context.
func Hunks(a, b []string, ctx int) []Hunk {
	ops := Lines(a, b)
	var hunks []Hunk
	var cur *Hunk
	flush := func() {
		if cur != nil {
			hunks = append(hunks, *cur)
			cur = nil
		}
	}
	for i, op := range ops {
		if op.Kind == Equal {
			n := op.AEnd - op.AStart
			if cur != nil {
				// trailing context for the open hunk
				take := n
				if i < len(ops)-1 && n > 2*ctx {
					take = ctx
				} else if i == len(ops)-1 && n > ctx {
					take = ctx
				}
				for j := 0; j < take; j++ {
					cur.add(Line{Equal, op.AStart + j + 1, op.BStart + j + 1, Display(a[op.AStart+j])})
				}
				if take < n {
					flush()
				}
			}
			continue
		}
		if cur == nil {
			cur = &Hunk{}
			// leading context from the previous equal run
			start := 0
			if i > 0 && ops[i-1].Kind == Equal {
				p := ops[i-1]
				start = p.AEnd - ctx
				if start < p.AStart {
					start = p.AStart
				}
				for j := start; j < p.AEnd; j++ {
					cur.add(Line{Equal, j + 1, p.BStart + (j - p.AStart) + 1, Display(a[j])})
				}
			}
			if len(cur.Lines) == 0 {
				cur.OldStart, cur.NewStart = op.AStart+1, op.BStart+1
				cur.started = true
			}
		}
		if op.Kind == Delete {
			for j := op.AStart; j < op.AEnd; j++ {
				cur.add(Line{Delete, j + 1, 0, Display(a[j])})
			}
		} else {
			for j := op.BStart; j < op.BEnd; j++ {
				cur.add(Line{Insert, 0, j + 1, Display(b[j])})
			}
		}
	}
	flush()
	return hunks
}

func (h *Hunk) add(l Line) {
	if !h.started {
		// first line is context, which carries both positions
		h.OldStart, h.NewStart, h.started = l.Old, l.New, true
	}
	switch l.Kind {
	case Equal:
		h.OldLines++
		h.NewLines++
	case Delete:
		h.OldLines++
	case Insert:
		h.NewLines++
	}
	h.Lines = append(h.Lines, l)
}

// Unified renders a classic unified diff between two texts, with any Notes
// as "# " lines after the header. Identical inputs produce "".
func Unified(oldName, newName string, oldText, newText []byte) string {
	if bytes.Equal(oldText, newText) {
		return ""
	}
	if IsBinary(oldText) || IsBinary(newText) {
		return fmt.Sprintf("Binary files %s and %s differ\n", oldName, newName)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", oldName, newName)
	for _, n := range Notes(oldText, newText) {
		sb.WriteString("# " + n + "\n")
	}
	for _, h := range Hunks(SplitLines(string(oldText)), SplitLines(string(newText)), 3) {
		sb.WriteString(h.Header() + "\n")
		for _, l := range h.Lines {
			switch l.Kind {
			case Equal:
				sb.WriteString(" ")
			case Delete:
				sb.WriteString("-")
			case Insert:
				sb.WriteString("+")
			}
			sb.WriteString(l.Text + "\n")
		}
	}
	return sb.String()
}

// Attribute carries per-line attribution from an old version to a new one:
// lines unchanged by the edit keep their old tag, inserted lines get newTag.
// This is the recursive step that blame is derived from.
func Attribute[T any](oldLines []string, oldTags []T, newLines []string, newTag T) []T {
	out := make([]T, len(newLines))
	for _, op := range Lines(oldLines, newLines) {
		switch op.Kind {
		case Equal:
			for j := 0; j < op.BEnd-op.BStart; j++ {
				out[op.BStart+j] = oldTags[op.AStart+j]
			}
		case Insert:
			for j := op.BStart; j < op.BEnd; j++ {
				out[j] = newTag
			}
		}
	}
	return out
}

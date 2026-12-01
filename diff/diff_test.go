package diff

import (
	"math/rand"
	"strings"
	"testing"
)

func apply(a, b []string, ops []Op) []string {
	var out []string
	for _, op := range ops {
		switch op.Kind {
		case Equal:
			out = append(out, a[op.AStart:op.AEnd]...)
		case Insert:
			out = append(out, b[op.BStart:op.BEnd]...)
		}
	}
	return out
}

func TestLinesRoundTripRandom(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	alpha := []string{"a", "b", "c", "d"}
	gen := func() []string {
		n := r.Intn(12)
		s := make([]string, n)
		for i := range s {
			s[i] = alpha[r.Intn(len(alpha))]
		}
		return s
	}
	for i := 0; i < 2000; i++ {
		a, b := gen(), gen()
		got := apply(a, b, Lines(a, b))
		if strings.Join(got, ",") != strings.Join(b, ",") {
			t.Fatalf("a=%v b=%v got=%v", a, b, got)
		}
	}
}

func TestUnified(t *testing.T) {
	old := "data adsl;\n  set dm;\nrun;\n"
	new := "data adsl;\n  set dm;\n  if armcd ne 'SCRNFAIL';\nrun;\n"
	u := Unified("a", "b", []byte(old), []byte(new))
	want := "--- a\n+++ b\n@@ -1,3 +1,4 @@\n data adsl;\n   set dm;\n+  if armcd ne 'SCRNFAIL';\n run;\n"
	if u != want {
		t.Fatalf("got:\n%s\nwant:\n%s", u, want)
	}
}

func TestAttribute(t *testing.T) {
	old := []string{"x", "y", "z"}
	tags := []int{1, 1, 2}
	got := Attribute(old, tags, []string{"x", "new", "z"}, 3)
	if got[0] != 1 || got[1] != 3 || got[2] != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestLineEndingAndEOFChangesAreVisible(t *testing.T) {
	lf := []byte("a\nb\n")
	crlf := []byte("a\r\nb\r\n")
	u := Unified("x", "y", lf, crlf)
	if !strings.Contains(u, "LF to CRLF") || !strings.Contains(u, "-a\n-b\n+a\n+b\n") {
		t.Fatalf("CRLF conversion not shown:\n%s", u)
	}
	u = Unified("x", "y", []byte("a\nb\n"), []byte("a\nb"))
	if !strings.Contains(u, "newline at end of file removed") {
		t.Fatalf("EOF change not shown:\n%s", u)
	}
	if Unified("x", "y", []byte("\x00bin"), []byte("\x00bin")) != "" {
		t.Fatal("identical binary reported as different")
	}
}

func TestLargeRewriteIsCappedNotEmpty(t *testing.T) {
	var a, b []string
	for i := 0; i < 5000; i++ {
		a = append(a, "old"+string(rune('a'+i%26))+strings.Repeat("x", i%7))
		b = append(b, "new"+string(rune('a'+i%26))+strings.Repeat("y", i%5))
	}
	ops := Lines(a, b)
	if got := apply(a, b, ops); strings.Join(got, ",") != strings.Join(b, ",") {
		t.Fatal("capped diff does not reproduce b")
	}
}

func TestHunkHeaderPureInsert(t *testing.T) {
	u := Unified("a", "b", []byte("1\n2\n3\n4\n5\n6\n7\n8\n"), []byte("1\n2\n3\n4\nNEW\n5\n6\n7\n8\n"))
	if !strings.Contains(u, "@@ -2,6 +2,7 @@") {
		t.Fatalf("bad header:\n%s", u)
	}
}

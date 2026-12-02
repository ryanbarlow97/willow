package core

import (
	"strings"
	"testing"
)

func TestAttributes(t *testing.T) {
	if _, err := ParseAttributes([]byte("*.sas\n")); err == nil {
		t.Error("a pattern without attributes was accepted")
	}
	if _, err := ParseAttributes([]byte("*.sas eol=native\n")); err == nil {
		t.Error("an unknown attribute was accepted")
	}
	a, err := ParseAttributes([]byte("# policy\n* text=auto\n*.sas eol=lf\n*.bat eol=crlf\nCSR/*.R text\n*.xpt binary\n"))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]struct {
		text int
		eol  string
	}{
		"S/a.sas":   {TextAuto, "lf"},
		"S/A.SAS":   {TextAuto, "lf"}, // letter case is ignored, as in .willowignore
		"S/run.bat": {TextAuto, "crlf"},
		"CSR/t.R":   {TextOn, ""},
		"S/d.xpt":   {TextOff, ""},
		"S/x.txt":   {TextAuto, ""},
	} {
		if text, eol := a.Lookup(p); text != want.text || eol != want.eol {
			t.Errorf("%s: got %d %q, want %d %q", p, text, eol, want.text, want.eol)
		}
	}
	if text, eol := (*Attributes)(nil).Lookup("x"); text != TextUnset || eol != "" {
		t.Error("no policy is not unset")
	}

	crlf, lf := []byte("a\r\nb\r\n"), []byte("a\nb\n")
	if got := a.ToRepo("S/a.sas", crlf); string(got) != string(lf) {
		t.Errorf("ToRepo %q", got)
	}
	if got := a.ToRepo("S/d.xpt", crlf); string(got) != string(crlf) {
		t.Errorf("binary converted: %q", got)
	}
	if got := a.ToRepo("S/x.txt", []byte("\x00\r\n")); string(got) != "\x00\r\n" {
		t.Errorf("text=auto converted binary content: %q", got)
	}
	if got := (*Attributes)(nil).ToRepo("S/a.sas", crlf); string(got) != string(crlf) {
		t.Errorf("no policy converted: %q", got)
	}
	for _, c := range []struct {
		path, goos, in, want string
	}{
		{"S/run.bat", "linux", "a\nb\n", "a\r\nb\r\n"},
		{"S/a.sas", "windows", "a\nb\n", "a\nb\n"},     // eol=lf everywhere
		{"S/x.txt", "windows", "a\nb\n", "a\r\nb\r\n"}, // native
		{"S/x.txt", "linux", "a\nb\n", "a\nb\n"},
		{"S/run.bat", "linux", "a\r\nb\n", "a\r\nb\n"}, // stored with a CRLF before the policy: as it is
		{"S/d.xpt", "windows", "a\nb\n", "a\nb\n"},
	} {
		if got := a.ToWork(c.path, []byte(c.in), c.goos); string(got) != c.want {
			t.Errorf("ToWork(%s, %s) = %q, want %q", c.path, c.goos, got, c.want)
		}
	}
	if err := a.CheckStored("S/a.sas", crlf); err == nil {
		t.Error("CRLF text accepted for storage")
	}
	if err := a.CheckStored("S/d.xpt", crlf); err != nil {
		t.Error(err)
	}
}

// TestAutoTextLooksAtTheWholeFile: under text=auto, content is converted only
// if all of it is text, as git decides it. A file that is binary only after
// its first 8,000 bytes must keep its CRLF pairs.
func TestAutoTextLooksAtTheWholeFile(t *testing.T) {
	a, err := ParseAttributes([]byte("* text=auto\n"))
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("%PDF text line\r\n", 600) // 9,600 bytes
	for name, data := range map[string]string{
		"a NUL after the first 8,000 bytes": head + "\x00stream\r\n",
		"a carriage return on its own":      "one\rtwo\r\nthree\r\n",
		"mostly control characters":         "\x01\x02\x03\x04 a\r\n",
	} {
		if got := a.ToRepo("S/report.pdf", []byte(data)); string(got) != data {
			t.Errorf("%s: converted as text", name)
		}
		if err := a.CheckStored("S/report.pdf", []byte(data)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string][2]string{
		"long text":                 {head, strings.ReplaceAll(head, "\r\n", "\n")},
		"tabs and a form feed":      {"a\tb\f\r\n", "a\tb\f\n"},
		"Latin-1 and UTF-8 letters": {"caf\xe9 caf\xc3\xa9\r\n", "caf\xe9 caf\xc3\xa9\n"},
		"a DOS end-of-file mark":    {"x\r\n\x1a", "x\n\x1a"},
	} {
		if got := a.ToRepo("S/prog.sas", []byte(c[0])); string(got) != c[1] {
			t.Errorf("%s: ToRepo = %q, want %q", name, got, c[1])
		}
	}
}

func TestFoldPath(t *testing.T) {
	if FoldPath("S/É.sas") != FoldPath("s/é.SAS") {
		t.Error("case and normalisation forms do not fold together")
	}
	if FoldPath("ÄRZTE.sas") != FoldPath("ärzte.sas") {
		t.Error("non-ASCII letter case does not fold")
	}
	if !IsNFC("résumé") || IsNFC("résumé") {
		t.Error("IsNFC")
	}
}

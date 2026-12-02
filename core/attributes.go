package core

import (
	"bytes"
	"path"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// MatchPattern reports whether a repository or workspace path matches one
// .willowignore or .willowattributes pattern. A pattern without a slash
// matches a file or directory name at any depth; one with a slash matches the
// path from the root (a leading slash is optional), and everything under it.
// Matching ignores letter case, because Willow's namespace does.
func MatchPattern(pattern, p string) bool {
	pattern, p = strings.ToLower(pattern), strings.ToLower(p)
	if strings.Contains(pattern, "/") {
		ok, _ := path.Match(strings.TrimPrefix(pattern, "/"), p)
		return ok || UnderPrefix(p, strings.Trim(pattern, "/"))
	}
	ok, _ := path.Match(pattern, p[strings.LastIndexByte(p, '/')+1:])
	return ok
}

// FoldPath is the key two names share when Windows or macOS would open the
// same file for both: Unicode case folding (NTFS compares names in upper case
// for every script, not only ASCII) and canonical normalisation (macOS
// treats é and e plus a combining accent as one name). Folding fully also
// equates a few pairs NTFS keeps apart, such as ß and ss; refusing those as
// well is the safe side.
func FoldPath(p string) string {
	for i := 0; i < len(p); i++ {
		if p[i] >= 0x80 {
			return norm.NFC.String(cases.Fold().String(norm.NFD.String(p)))
		}
	}
	return strings.ToLower(p) // ASCII: the common case, and much cheaper
}

// IsNFC reports whether p is in Unicode normalisation form C, the form
// Windows and Linux tools type and the one Willow stores new names in.
func IsNFC(p string) bool { return norm.NFC.IsNormalString(p) }

// NFC returns p in Unicode normalisation form C.
func NFC(p string) string { return norm.NFC.String(p) }

// AttributesFile is the line-ending policy at the repository root, read like
// git's .gitattributes and inherited by every path, as svn:auto-props set on
// a repository root is.
const AttributesFile = ".willowattributes"

// Text modes a path can have under AttributesFile.
const (
	TextUnset = iota // no rule: stored byte for byte, as before any policy
	TextAuto         // text=auto: normalised if the content looks like text
	TextOn           // text, or eol=...: always normalised
	TextOff          // -text or binary: never normalised
)

type attrLine struct {
	pattern string
	text    int    // TextUnset when the line does not set it
	eol     string // "" when the line does not set it
}

// Attributes is a parsed AttributesFile. The zero value (and nil) has no
// rules, so every file is stored exactly as written.
type Attributes struct{ lines []attrLine }

// ParseAttributes reads an AttributesFile. Each line is a pattern (as in
// .willowignore) followed by attributes: text, -text, text=auto, binary,
// eol=lf or eol=crlf. Later lines override earlier ones, as in git.
// Unknown attributes are refused, so a typing mistake cannot quietly leave
// files unconverted.
func ParseAttributes(data []byte) (*Attributes, error) {
	a := &Attributes{}
	for n, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) == 1 {
			return nil, BadRequest("%s line %d: %q has no attributes", AttributesFile, n+1, f[0])
		}
		al := attrLine{pattern: f[0]}
		for _, at := range f[1:] {
			switch strings.ToLower(at) {
			case "text":
				al.text = TextOn
			case "text=auto":
				al.text = TextAuto
			case "-text", "binary":
				al.text = TextOff
			case "eol=lf":
				al.eol = "lf"
			case "eol=crlf":
				al.eol = "crlf"
			default:
				return nil, BadRequest("%s line %d: unknown attribute %q (use text, -text, text=auto, binary, eol=lf or eol=crlf)", AttributesFile, n+1, at)
			}
		}
		a.lines = append(a.lines, al)
	}
	return a, nil
}

// Lookup returns the text mode and the working-copy line ending ("lf",
// "crlf", or "" for the platform's own) for a repository path.
func (a *Attributes) Lookup(p string) (text int, eol string) {
	if a == nil {
		return TextUnset, ""
	}
	for _, l := range a.lines {
		if !MatchPattern(l.pattern, p) {
			continue
		}
		if l.text != TextUnset {
			text = l.text
		}
		if l.eol != "" {
			eol = l.eol
		}
	}
	if text == TextUnset && eol != "" {
		text = TextOn // as in git, setting eol makes a path text
	}
	if text == TextOff || text == TextUnset {
		eol = ""
	}
	return text, eol
}

// looksBinary is the test git makes before it converts line endings
// (convert.c, gather_stats and convert_is_binary), over the whole content: a
// NUL byte, a carriage return that is not part of a CRLF, or more than one
// control character for every 128 printable bytes. It is stricter than the
// test a diff makes (diff.IsBinary, a NUL in the first 8 KiB), because a
// wrong answer here does not garble a display, it changes the file: a PDF
// whose first NUL comes late would lose every CRLF in it.
func looksBinary(b []byte) bool {
	var printable, nonprintable int
	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case c == '\r':
			if i+1 >= len(b) || b[i+1] != '\n' {
				return true
			}
			i++
		case c == '\n':
		case c == 0:
			return true
		case c == '\b' || c == '\t' || c == 0x1b || c == '\f':
			printable++
		case c < 32 || c == 127:
			nonprintable++
		default:
			printable++
		}
	}
	// A DOS end-of-file mark that ends the file is not counted.
	if len(b) > 0 && b[len(b)-1] == 0x1a {
		nonprintable--
	}
	return printable>>7 < nonprintable
}

// Normalised reports whether path p, with content data, is stored with LF
// line endings under the policy.
func (a *Attributes) Normalised(p string, data []byte) bool {
	switch text, _ := a.Lookup(p); text {
	case TextOn:
		return true
	case TextAuto:
		return !looksBinary(data)
	}
	return false
}

var crlf, lf = []byte("\r\n"), []byte("\n")

// ToRepo converts a working file to the form the repository stores: CRLF
// becomes LF for normalised paths; anything else is unchanged.
func (a *Attributes) ToRepo(p string, data []byte) []byte {
	if !a.Normalised(p, data) || !bytes.Contains(data, crlf) {
		return data
	}
	return bytes.ReplaceAll(data, crlf, lf)
}

// ToWork converts stored content to a working file on an operating system
// (runtime.GOOS): a normalised path gets CRLF if its eol is crlf, or if it
// has none and the system is Windows. Content that already has a CRLF (it
// was committed before the policy) is written as it is.
func (a *Attributes) ToWork(p string, data []byte, goos string) []byte {
	if !a.Normalised(p, data) {
		return data
	}
	_, eol := a.Lookup(p)
	if eol == "lf" || (eol == "" && goos != "windows") {
		return data
	}
	if bytes.Contains(data, crlf) {
		// Committed before the policy: converting some of its lines would
		// make the checkout differ from every stored form of it.
		return data
	}
	return bytes.ReplaceAll(data, lf, crlf)
}

// CheckStored refuses content a commit would store against the policy: a
// normalised path with CRLF line endings. wlw converts files itself, so this
// only stops other API clients.
func (a *Attributes) CheckStored(p string, data []byte) error {
	if a.Normalised(p, data) && bytes.Contains(data, crlf) {
		return BadRequest("%s has Windows (CRLF) line endings, but %s stores it with LF; convert it, or commit with wlw, which converts it for you", p, AttributesFile)
	}
	return nil
}

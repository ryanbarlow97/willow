// Package core holds the small primitives every other Willow package shares:
// content hashing, canonical encoding, repository path rules and typed errors.
package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// HashBytes returns the lowercase hex SHA-256 of data. Every blob, changeset,
// signature and audit event in Willow is addressed by a SHA-256 digest.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Canonical encodes v as JSON for hashing. Map keys are sorted by
// encoding/json and struct fields follow declaration order, so every hashed
// struct is frozen and carries a "v" version field: changing its fields means
// adding a new version, never editing the old one. HTML escaping is disabled
// so SAS macro references like &trtvar hash as their literal bytes and can be
// re-verified by any external JSON tool.
func Canonical(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(fmt.Sprintf("canonical encode: %v", err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// HashObject hashes the canonical encoding of v.
func HashObject(v any) string { return HashBytes(Canonical(v)) }

var hashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// IsHash reports whether s looks like a SHA-256 hex digest: 64 lowercase hex
// digits and nothing else. The blob store builds file names from hashes that
// pass it, so it is the check that keeps a caller's string from naming a path.
func IsHash(s string) bool { return hashRe.MatchString(s) }

// Now returns the current UTC time truncated to milliseconds, formatted as
// RFC 3339. Willow only ever trusts server clocks for audit timestamps.
func Now() string {
	return time.Now().UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}

// NormPath turns a user supplied path into Willow's canonical repository form:
// forward slashes, no leading or trailing slash, no "." segments. The empty
// string denotes the repository root. Every segment must be a portable file
// name: one that Windows, macOS and Linux can all check out, because a study
// team usually mixes Windows SAS desktops with Linux compute servers.
func NormPath(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	var parts []string
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if err := checkSegment(p, seg); err != nil {
			return "", err
		}
		parts = append(parts, seg)
	}
	return strings.Join(parts, "/"), nil
}

var reservedNames = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	// Windows also reserves the superscript forms, and the console streams
	// (git's is_valid_win32_path in compat/mingw.c refuses those too).
	"COM\u00b9": true, "COM\u00b2": true, "COM\u00b3": true, "LPT\u00b9": true, "LPT\u00b2": true, "LPT\u00b3": true,
	"CONIN$": true, "CONOUT$": true}

// invisibleRune reports the code points HFS+ ignores when comparing names
// (the list in git's utf8.c, next_hfs_char), so ".wil\u200clow" would open
// ".willow" on a Mac. They include the bidirectional overrides that make a
// name display differently from what it is, so Willow refuses them anywhere.
func invisibleRune(c rune) bool {
	switch {
	case c >= 0x200c && c <= 0x200f, c >= 0x202a && c <= 0x202e, c >= 0x206a && c <= 0x206f, c == 0xfeff:
		return true
	}
	return false
}

// isShortNameOfMeta reports names like WILLOW~1: the 8.3 short name Windows
// gives ".willow", which would otherwise be a second way to write into a
// workspace's metadata (git refuses git~1 for the same reason; see is_ntfs_dotgit
// in git's path.c). Workspaces are not always new directories, so .willow is not
// guaranteed to get ~1, and every number is refused.
func isShortNameOfMeta(seg string) bool {
	rest, ok := strings.CutPrefix(strings.ToLower(seg), "willow~")
	if !ok || rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func checkSegment(p, seg string) error {
	switch {
	case seg == "..":
		return BadRequest("path %q may not contain '..'", p)
	case !utf8.ValidString(seg):
		return BadRequest("path %q is not valid UTF-8", p)
	case strings.EqualFold(seg, ".willow") || isShortNameOfMeta(seg):
		return BadRequest("path %q may not contain a .willow directory (reserved for working copy metadata)", p)
	case strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " "):
		return BadRequest("path %q: names may not end with a dot or space (not portable to Windows)", p)
	}
	for _, c := range seg {
		if c < 0x20 || c == 0x7f || strings.ContainsRune(`<>:"|?*`, c) {
			return BadRequest("path %q contains a character that is not allowed in file names: %q", p, c)
		}
		if invisibleRune(c) || unicode.Is(unicode.Bidi_Control, c) {
			return BadRequest("path %q contains an invisible character (U+%04X) that is not allowed in file names", p, c)
		}
	}
	stem := seg
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if reservedNames[strings.ToUpper(strings.TrimRight(stem, " "))] {
		return BadRequest("path %q uses %q, a reserved device name on Windows", p, stem)
	}
	return nil
}

// MustFilePath normalises p and rejects the repository root.
func MustFilePath(p string) (string, error) {
	n, err := NormPath(p)
	if err != nil {
		return "", err
	}
	if n == "" {
		return "", BadRequest("a file path is required")
	}
	return n, nil
}

// UnderPrefix reports whether repository path p is prefix itself or inside it.
func UnderPrefix(p, prefix string) bool {
	return prefix == "" || p == prefix || strings.HasPrefix(p, prefix+"/")
}

// JoinPath joins repository path segments.
func JoinPath(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "/" + b
}

// programExts are the file types Willow treats as controlled programs, which
// carry a QC lifecycle (development, in QC, validated).
var programExts = map[string]bool{
	".sas": true, ".r": true, ".rmd": true, ".qmd": true,
	".py": true, ".sh": true, ".sql": true,
}

// IsProgram reports whether the path names a controlled program.
func IsProgram(p string) bool { return programExts[strings.ToLower(path.Ext(p))] }

// Error is a Willow error with a stable machine readable code and the HTTP
// status the API should answer with.
type Error struct {
	Code    string `json:"error"`
	Message string `json:"message"`
	Status  int    `json:"-"`
}

func (e *Error) Error() string { return e.Message }

func newErr(status int, code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Status: status}
}

func BadRequest(f string, a ...any) *Error   { return newErr(400, "bad_request", f, a...) }
func Unauthorized(f string, a ...any) *Error { return newErr(401, "unauthorized", f, a...) }

// CodeAuthRequired marks a missing, invalid or expired API token, as opposed
// to other 401s such as a rejected signing password; clients sign in again
// and retry only on this code.
const CodeAuthRequired = "auth_required"

func Forbidden(f string, a ...any) *Error    { return newErr(403, "forbidden", f, a...) }
func NotFound(f string, a ...any) *Error     { return newErr(404, "not_found", f, a...) }
func OutOfDate(f string, a ...any) *Error    { return newErr(409, "out_of_date", f, a...) }
func LockConflict(f string, a ...any) *Error { return newErr(423, "locked", f, a...) }
func StateError(f string, a ...any) *Error   { return newErr(409, "invalid_state", f, a...) }

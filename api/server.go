// Package api is the Willow JSON API (served under /api/v1 by willow serve,
// and by servers built on Willow such as Grove). It is the only way clients
// touch a repository: wlw, editors, CI jobs and the Grove
// web UI all go through the same store operations and access checks.
package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store"
)

// MaxBlobSize bounds a single uploaded file (programs, logs, specs).
const MaxBlobSize = 256 << 20

type Server struct {
	Store *store.Store
	// PublicURL is the address clients reach this server at, from willow
	// serve --public-url. SSH sign-ins must be signed for its host, so a
	// server a user signs in to cannot relay their signature here. Without
	// it, SSH sign-in works only on a loopback address (local trials).
	PublicURL string
	// TrustedProxies are the reverse proxies (willow serve --trusted-proxy)
	// whose X-Forwarded-For names the client; see ClientKey.
	TrustedProxies []netip.Prefix
}

type ctxHandler func(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error

// Authenticate resolves the caller from a bearer token. The API deliberately
// ignores browser session cookies (those of a web interface on the same
// server, such as Grove's): browsers attach cookies to cross-site
// requests, bearer tokens they never send on their own, so the API needs no
// CSRF defence of its own.
func (s *Server) Authenticate(r *http.Request) (*store.User, error) {
	tok := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok = strings.TrimPrefix(h, "Bearer ")
	}
	authErr := &core.Error{Code: core.CodeAuthRequired, Status: http.StatusUnauthorized, Message: "authentication required (run 'wlw login')"}
	if tok == "" {
		return nil, authErr
	}
	u, err := s.Store.UserForToken(tok)
	if err != nil {
		authErr.Message = "invalid or expired token (run 'wlw login')"
		return nil, authErr
	}
	return u, nil
}

func (s *Server) wrap(h ctxHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.Authenticate(r)
		if err == nil {
			var a *store.Access
			if a, err = s.Store.Access(u); err == nil {
				err = h(w, r, u, a)
			}
		}
		if err != nil {
			WriteError(w, err)
		}
	}
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func WriteError(w http.ResponseWriter, err error) {
	var we *core.Error
	if errors.As(err, &we) {
		WriteJSON(w, we.Status, we)
		return
	}
	log.Printf("internal error: %v", err)
	WriteJSON(w, 500, &core.Error{Code: "internal", Message: "internal server error"})
}

// The most a JSON request body may hold. A request from a signed-in user can
// be large: a commit names every file it changes. A request that needs no
// token is read before anyone is known or counted, so it gets only what a
// sign-in needs, a public key and a signature of a few kilobytes.
const (
	maxBody     = 16 << 20
	maxAnonBody = 64 << 10
)

func decode(r *http.Request, v any) error { return decodeLimit(r, v, maxBody) }

func decodeLimit(r *http.Request, v any, limit int64) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return core.BadRequest("request body must be application/json")
	}
	body, err := readBody(r, limit)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return core.BadRequest("invalid JSON body: %v", err)
	}
	return nil
}

// readBody reads the whole request body, which may hold limit bytes at most.
func readBody(r *http.Request, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, core.BadRequest("reading the request body: %v", err)
	}
	if int64(len(body)) > limit {
		return nil, &core.Error{Code: "too_large", Status: http.StatusRequestEntityTooLarge,
			Message: fmt.Sprintf("request body is larger than %d KiB", limit>>10)}
	}
	return body, nil
}

func qInt(r *http.Request, k string) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get(k), 10, 64)
	return n
}

// qLimit reads the limit parameter as an int. A value too large for one
// reads as the largest int, which every listing refuses in favour of its
// default; converting a parsed int64 would instead keep only its low bits
// where int is 32 bits wide, and so let 4294967301 through as 5.
func qLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return n
}

func pathInt(r *http.Request, k string) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue(k), 10, 64)
	if err != nil {
		return 0, core.BadRequest("invalid %s", k)
	}
	return n, nil
}

func normQ(r *http.Request) (string, error) { return core.NormPath(r.URL.Query().Get("path")) }

// Handler returns the API mux (mount under /api/v1/).
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /auth/token", s.passwordLogin)
	m.HandleFunc("POST /auth/challenge", s.challenge)
	m.HandleFunc("POST /auth/ssh", s.sshLogin)
	m.HandleFunc("GET /me", s.wrap(func(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
		WriteJSON(w, 200, u)
		return nil
	}))
	m.HandleFunc("GET /head", s.wrap(s.head))
	m.HandleFunc("GET /tree", s.wrap(s.tree))
	m.HandleFunc("POST /presence", s.wrap(s.presence))
	m.HandleFunc("GET /list", s.wrap(s.list))
	m.HandleFunc("GET /stat", s.wrap(s.stat))
	m.HandleFunc("GET /file", s.wrap(s.file))
	m.HandleFunc("POST /blobs/missing", s.wrap(s.missing))
	m.HandleFunc("PUT /blobs/{hash}", s.wrap(s.putBlob))
	m.HandleFunc("GET /blobs/{hash}", s.wrap(s.getBlob))
	m.HandleFunc("POST /commit", s.wrap(s.commit))
	m.HandleFunc("GET /log", s.wrap(s.log))
	m.HandleFunc("GET /changesets/{rev}", s.wrap(s.changeset))
	m.HandleFunc("GET /changesets/{rev}/diff", s.wrap(s.changesetDiff))
	m.HandleFunc("GET /diff", s.wrap(s.diff))
	m.HandleFunc("GET /history", s.wrap(s.history))
	m.HandleFunc("GET /blame", s.wrap(s.blame))
	m.HandleFunc("GET /locks", s.wrap(s.locks))
	m.HandleFunc("POST /locks", s.wrap(s.lock))
	m.HandleFunc("POST /locks/release", s.wrap(s.unlock))
	m.HandleFunc("GET /programs", s.wrap(s.programs))
	m.HandleFunc("GET /program", s.wrap(s.program))
	m.HandleFunc("POST /program/links", s.wrap(s.programLinks))
	m.HandleFunc("GET /reviews", s.wrap(s.reviews))
	m.HandleFunc("POST /reviews", s.wrap(s.requestQC))
	m.HandleFunc("GET /reviews/{id}", s.wrap(s.review))
	m.HandleFunc("GET /reviews/{id}/diff", s.wrap(s.reviewDiff))
	m.HandleFunc("GET /reviews/{id}/approval-scope", s.wrap(s.approvalScope))
	m.HandleFunc("POST /reviews/{id}/approve", s.wrap(s.approve))
	m.HandleFunc("POST /reviews/{id}/reject", s.wrap(s.reject))
	m.HandleFunc("POST /reviews/{id}/withdraw", s.wrap(s.withdraw))
	m.HandleFunc("POST /reviews/{id}/comments", s.wrap(s.comment))
	m.HandleFunc("POST /outputs", s.wrap(s.recordOutput))
	m.HandleFunc("GET /outputs", s.wrap(s.outputs))
	m.HandleFunc("GET /outputs/{id}", s.wrap(s.output))
	m.HandleFunc("GET /audit", s.wrap(s.audit))
	m.HandleFunc("GET /areas", s.wrap(s.areas))
	m.HandleFunc("POST /areas", s.wrap(s.createArea))
	m.HandleFunc("POST /areas/access", s.wrap(s.areaAccess))
	m.HandleFunc("POST /areas/everyone", s.wrap(s.areaEveryone))
	m.HandleFunc("GET /areas/members", s.wrap(s.areaMembers))
	m.HandleFunc("POST /areas/members", s.wrap(s.setAreaMember))
	m.HandleFunc("GET /users", s.wrap(s.users))
	m.HandleFunc("POST /users", s.wrap(s.createUser))
	m.HandleFunc("POST /users/role", s.wrap(s.setUserRole))
	return m
}

// ---------------------------------------------------------------- auth

// passwordLogin is the retired password sign-in. wlw authenticates with SSH
// keys, as git hosts do; a password only ever signs records.
func (s *Server) passwordLogin(w http.ResponseWriter, r *http.Request) {
	WriteError(w, &core.Error{Code: "gone", Status: http.StatusGone,
		Message: "wlw no longer signs in with a password: ask an administrator to register your SSH key, or add it in Grove under Settings, SSH keys, and run 'wlw login' again"})
}

type ChallengeResponse struct {
	Challenge string `json:"challenge"`
	ExpiresIn int    `json:"expires_in"` // seconds
}

func (s *Server) challenge(w http.ResponseWriter, r *http.Request) {
	// The body says nothing, but it is no way round the limit either.
	if _, err := readBody(r, maxAnonBody); err != nil {
		WriteError(w, err)
		return
	}
	c, err := s.Store.NewChallenge(ClientKey(r, s.TrustedProxies))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, 200, ChallengeResponse{Challenge: c, ExpiresIn: int(store.ChallengeTTL.Seconds())})
}

// SSHLoginRequest answers a challenge. Host is the host the client signed for;
// the server checks the signature against its own public host and uses Host
// only to explain a mismatch.
type SSHLoginRequest struct {
	Challenge string `json:"challenge"`
	Host      string `json:"host"`
	PublicKey string `json:"public_key"` // authorized_keys format
	Signature string `json:"signature"`  // base64 SSH signature (sshauth.Sign)
	Label     string `json:"label"`
}

// loopback reports whether host (with an optional port) names this machine.
func loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackAddr reports whether a connection's remote address is this machine.
func loopbackAddr(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	ip := net.ParseIP(h)
	return err == nil && ip != nil && ip.IsLoopback()
}

type LoginResponse struct {
	Token     string      `json:"token"`
	ExpiresAt string      `json:"expires_at"`
	User      *store.User `json:"user"`
	Key       string      `json:"key"` // fingerprint of the key used
}

func (s *Server) sshLogin(w http.ResponseWriter, r *http.Request) {
	var req SSHLoginRequest
	if err := decodeLimit(r, &req, maxAnonBody); err != nil {
		WriteError(w, err)
		return
	}
	host := r.Host
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil {
			WriteError(w, err)
			return
		}
		host = u.Host
	} else if !loopback(r.Host) || !loopbackAddr(r.RemoteAddr) || (req.Host != "" && !loopback(req.Host)) {
		// Both the Host and the connection must be local: a Host header
		// alone is whatever the caller says.
		WriteError(w, core.Unauthorized("this server has no public URL, so it accepts SSH sign-ins only on localhost; an administrator must start it with --public-url"))
		return
	}
	if req.Host != "" && !strings.EqualFold(req.Host, host) {
		WriteError(w, core.Unauthorized("signed for host %q but this server is %s; sign in with: wlw login %s", req.Host, cmp.Or(s.PublicURL, host), cmp.Or(s.PublicURL, host)))
		return
	}
	u, k, err := s.Store.AuthenticateSSH(ClientKey(r, s.TrustedProxies), host, req.Challenge, req.PublicKey, req.Signature)
	if err != nil {
		WriteError(w, err)
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" || len(label) > 100 {
		label = "wlw"
	}
	tok, exp, err := s.Store.IssueKeyToken(u, k, label)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, 200, LoginResponse{Token: tok, ExpiresAt: exp.Format(time.RFC3339), User: u, Key: k.Fingerprint})
}

// ---------------------------------------------------------------- reads

func (s *Server) head(w http.ResponseWriter, r *http.Request, _ *store.User, _ *store.Access) error {
	h, err := s.Store.Head()
	if err != nil {
		return err
	}
	WriteJSON(w, 200, map[string]int64{"rev": h})
	return nil
}

type TreeResponse struct {
	Rev     int64         `json:"rev"`
	Entries []store.Entry `json:"entries"`
	// Incomplete is set when entries were withheld because the caller cannot
	// access them; clients must not treat missing entries as deletions.
	Incomplete bool `json:"incomplete,omitempty"`
}

func (s *Server) tree(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	rev, entries, err := s.Store.Tree(p, qInt(r, "rev"))
	if err != nil {
		return err
	}
	out := TreeResponse{Rev: rev, Entries: []store.Entry{}}
	for _, e := range entries {
		if a.Can(e.Path) {
			out.Entries = append(out.Entries, e)
		} else {
			out.Incomplete = true
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

// PresenceRequest asks whether files exist at a revision.
type PresenceRequest struct {
	Paths []string `json:"paths"`
	Rev   int64    `json:"rev"`
}

// presence answers, per path, "present", "absent" or "unknown" (not
// accessible). Working copies delete a local file only on "absent", so losing
// access to an area never looks like its files were deleted.
func (s *Server) presence(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	var req PresenceRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if len(req.Paths) > 10000 {
		return core.BadRequest("too many paths")
	}
	out := map[string]string{}
	for _, raw := range req.Paths {
		p, err := core.MustFilePath(raw)
		if err != nil {
			return err
		}
		switch {
		case !a.Can(p):
			out[raw] = "unknown"
		default:
			if _, err := s.Store.Stat(p, req.Rev); err == nil {
				out[raw] = "present"
			} else {
				var we *core.Error
				if errors.As(err, &we) && we.Code == "not_found" && strings.Contains(we.Message, "does not exist at") {
					out[raw] = "absent"
				} else if err != nil && !errors.As(err, &we) {
					return err
				} else {
					out[raw] = "unknown"
				}
			}
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	l, err := s.Store.List(p, qInt(r, "rev"))
	if err != nil {
		return err
	}
	FilterListing(l, a)
	WriteJSON(w, 200, l)
	return nil
}

// FilterListing hides entries of a listing the user may not access.
func FilterListing(l *store.Listing, a *store.Access) {
	var dirs []string
	for _, d := range l.Dirs {
		if a.Can(core.JoinPath(l.Path, d)) {
			dirs = append(dirs, d)
		}
	}
	var files []store.Entry
	for _, f := range l.Files {
		if a.Can(f.Path) {
			files = append(files, f)
		}
	}
	l.Dirs, l.Files = dirs, files
}

func (s *Server) stat(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	e, err := s.Store.Stat(p, qInt(r, "rev"))
	if err != nil {
		return err
	}
	WriteJSON(w, 200, e)
	return nil
}

func (s *Server) file(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	e, err := s.Store.Stat(p, qInt(r, "rev"))
	if err != nil {
		return err
	}
	return s.sendObject(w, e.Blob, "X-Willow-Rev", strconv.FormatInt(e.Rev, 10), "X-Willow-Blob", e.Blob)
}

func (s *Server) missing(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req struct {
		Hashes []string `json:"hashes"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	WriteJSON(w, 200, map[string][]string{"missing": s.Store.MissingBlobs(u, req.Hashes)})
	return nil
}

func (s *Server) putBlob(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	if !u.CanWrite() {
		return core.Forbidden("%s has read-only access", u.Username)
	}
	h := r.PathValue("hash")
	if !core.IsHash(h) {
		return core.BadRequest("invalid object id")
	}
	// The upload goes to disk as it arrives: the server holds none of it.
	err := s.Store.PutBlobFrom(u, h, http.MaxBytesReader(w, r.Body, blobLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return core.BadRequest("file exceeds %d MiB; datasets and outputs belong outside Willow", MaxBlobSize>>20)
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// blobLimit is MaxBlobSize, as a variable for a test to lower.
var blobLimit int64 = MaxBlobSize

// sendObject answers with the content of object h, read as it is sent, under
// the given headers, which an answer that is an error does not get.
func (s *Server) sendObject(w http.ResponseWriter, h string, header ...string) error {
	obj, size, err := s.Store.Blobs.Open(h)
	if err != nil {
		return err
	}
	defer obj.Close()
	for i := 0; i+1 < len(header); i += 2 {
		w.Header().Set(header[i], header[i+1])
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	// If the copy fails, part of the object is sent and no error can follow
	// it. The response is then shorter than the length it announced, which
	// ends the connection, so the client does not take it for whole.
	io.Copy(w, obj)
	return nil
}

func (s *Server) getBlob(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	h := r.PathValue("hash")
	if !s.Store.CanReadBlob(a, h) {
		return core.NotFound("object %s not found", h)
	}
	return s.sendObject(w, h, "Cache-Control", "private, max-age=31536000, immutable")
}

func (s *Server) commit(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req store.CommitRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	for _, c := range req.Changes {
		for _, raw := range []string{c.Path, c.From} { // From: a rename's source
			if raw == "" {
				continue
			}
			p, err := core.NormPath(raw)
			if err != nil {
				return err
			}
			if err := a.Require(p); err != nil {
				return err
			}
		}
	}
	res, err := s.Store.Commit(u, req)
	if err != nil {
		return err
	}
	vis := []string{}
	for _, p := range res.Invalidated {
		if a.Can(p) {
			vis = append(vis, p)
		}
	}
	res.Invalidated = vis
	WriteJSON(w, 200, res)
	return nil
}

func (s *Server) log(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	// Revisions the caller may not see are left out, and do not count
	// towards the limit: a page is short only at the end of the history.
	limit, before := qLimit(r), qInt(r, "before")
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	out := []store.Changeset{}
	for batch := max(limit, 100); len(out) < limit; {
		cs, err := s.Store.Log(p, batch, before, a)
		if err != nil {
			return err
		}
		for _, c := range cs {
			before = c.Rev
			if a.RedactChangeset(&c) {
				if out = append(out, c); len(out) == limit {
					break
				}
			}
		}
		if len(cs) < batch {
			break
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) changeset(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	rev, err := pathInt(r, "rev")
	if err != nil {
		return err
	}
	c, err := s.Store.Changeset(rev)
	if err != nil {
		return err
	}
	if !a.RedactChangeset(c) {
		return core.NotFound("revision r%d not found", rev)
	}
	WriteJSON(w, 200, c)
	return nil
}

func (s *Server) changesetDiff(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	rev, err := pathInt(r, "rev")
	if err != nil {
		return err
	}
	ds, err := s.Store.ChangesetDiff(rev, a)
	if err != nil {
		return err
	}
	out := []store.FileDiff{}
	for _, d := range ds {
		if a.Can(d.Path) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return core.NotFound("revision r%d not found", rev)
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) diff(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	d, err := s.Store.DiffRevs(p, qInt(r, "from"), qInt(r, "to"))
	if err != nil {
		return err
	}
	WriteJSON(w, 200, d)
	return nil
}

func (s *Server) history(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	h, err := s.Store.History(p, qInt(r, "rev"), a)
	if err != nil {
		return err
	}
	if err := s.Store.RedactHistory(a, h); err != nil {
		return err
	}
	WriteJSON(w, 200, h)
	return nil
}

func (s *Server) blame(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	b, err := s.Store.Blame(p, qInt(r, "rev"), a)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, b)
	return nil
}

// ---------------------------------------------------------------- locks

func requireAll(a *store.Access, paths []string) error {
	for _, p := range paths {
		n, err := core.NormPath(p)
		if err != nil {
			return err
		}
		if err := a.Require(n); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) locks(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	ls, err := s.Store.Locks(p)
	if err != nil {
		return err
	}
	out := []store.Lock{}
	for _, l := range ls {
		if a.Can(l.Path) {
			out = append(out, l)
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) lock(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req store.LockRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := requireAll(a, req.Paths); err != nil {
		return err
	}
	ls, err := s.Store.AcquireLocks(u, req)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, ls)
	return nil
}

func (s *Server) unlock(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req store.LockRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	// The store decides: a lock of your own you can release where you can
	// no longer see the file.
	if err := s.Store.ReleaseLocks(u, req); err != nil {
		return err
	}
	WriteJSON(w, 200, map[string]bool{"ok": true})
	return nil
}

// ---------------------------------------------------------------- QC lifecycle

func (s *Server) programs(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	rows, err := s.Store.Tracker(p)
	if err != nil {
		return err
	}
	out := []store.TrackerRow{}
	for _, row := range rows {
		if a.Can(row.Path) {
			HideProgramLinks(&row.Program, a)
			out = append(out, row)
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) program(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	prog, err := s.Store.Program(p)
	if err != nil {
		return err
	}
	HideProgramLinks(prog, a)
	WriteJSON(w, 200, prog)
	return nil
}

// HideProgramLinks removes links to files the viewer cannot access, so a
// program's record never reveals restricted paths.
func HideProgramLinks(p *store.Program, a *store.Access) {
	if p.QCPath != "" && !a.Can(p.QCPath) {
		p.QCPath = "(restricted)"
	}
	deps := []string{}
	for _, d := range p.Deps {
		if a.Can(d) {
			deps = append(deps, d)
		} else {
			deps = append(deps, "(restricted)")
		}
	}
	p.Deps = deps
}

// LinksRequest changes a program's QC link and/or dependencies. A nil Deps
// leaves dependencies alone; an empty list clears them.
type LinksRequest struct {
	Path   string    `json:"path"`
	QCPath *string   `json:"qc_path,omitempty"`
	Deps   *[]string `json:"deps,omitempty"`
}

func (s *Server) programLinks(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req LinksRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	all := []string{req.Path}
	var deps []string
	if req.Deps != nil {
		deps = *req.Deps
		if deps == nil {
			deps = []string{}
		}
		all = append(all, deps...)
	}
	if req.QCPath != nil && *req.QCPath != "" {
		all = append(all, *req.QCPath)
	}
	if err := requireAll(a, all); err != nil {
		return err
	}
	prog, err := s.Store.SetProgramLinks(u, req.Path, req.QCPath, deps)
	if err != nil {
		return err
	}
	HideProgramLinks(prog, a)
	WriteJSON(w, 200, prog)
	return nil
}

// reviews lists the reviews the caller may see, newest first: at most limit
// (default 100, at most 500), and with before=<id> only older ones, for
// paging.
func (s *Server) reviews(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	q := r.URL.Query()
	n := qLimit(r)
	if n <= 0 || n > 500 {
		n = 100
	}
	out, _, err := s.Store.VisibleReviews(a, store.ReviewFilter{Prefix: q.Get("path"), State: q.Get("state"), Reviewer: q.Get("reviewer"), Before: qInt(r, "before")}, n)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, out)
	return nil
}

type QCRequest struct {
	Path     string `json:"path"`
	Reviewer string `json:"reviewer"`
	Title    string `json:"title"`
	// ExpectedBlob is the program content the author is signing for; the
	// request is refused if head differs.
	ExpectedBlob string `json:"expected_blob,omitempty"`
	store.SigningCredentials
}

func (s *Server) requestQC(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req QCRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := requireAll(a, []string{req.Path}); err != nil {
		return err
	}
	rv, err := s.Store.RequestQC(u, req.Path, req.Reviewer, req.SigningCredentials, req.Title, req.ExpectedBlob)
	if err != nil {
		return err
	}
	writeReview(w, a, rv)
	return nil
}

func (s *Server) loadReview(r *http.Request, a *store.Access) (*store.Review, error) {
	id, err := pathInt(r, "id")
	if err != nil {
		return nil, err
	}
	rv, err := s.Store.Review(id)
	if err != nil {
		return nil, err
	}
	if !a.CanAll(store.ReviewVisiblePaths(rv)...) {
		return nil, core.NotFound("review not found")
	}
	store.RedactReview(a, rv)
	return rv, nil
}

// ApprovalScopeResponse is what approving a review would sign right now.
type ApprovalScopeResponse struct {
	Scope     *store.ReviewScope `json:"scope"`
	ScopeHash string             `json:"scope_hash"`
}

func (s *Server) approvalScope(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	// An open review's scope follows the program's current links, so they
	// are checked before it is resolved and an error cannot name a
	// restricted file. A closed review's scope is its stored pins.
	if prog, err := s.Store.Program(rv.Path); err == nil && rv.State == store.ReviewOpen && !a.CanAll(append([]string{prog.QCPath}, prog.Deps...)...) {
		return core.NotFound("review not found")
	}
	sc, h, err := s.Store.ApprovalScope(rv.ID)
	if err != nil {
		if a.MentionsRestricted(err.Error()) {
			return core.NotFound("review not found")
		}
		return err
	}
	// Every pinned file, not only the QC program: links can change between
	// the review's load and this scope.
	if !a.CanAll(sc.Paths()...) {
		return core.NotFound("review not found")
	}
	WriteJSON(w, 200, ApprovalScopeResponse{Scope: sc, ScopeHash: h})
	return nil
}

func (s *Server) review(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, rv)
	return nil
}

func (s *Server) reviewDiff(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	ds, err := s.Store.ReviewDiff(rv.ID)
	if err != nil {
		return err
	}
	d := []store.FileDiff{}
	for _, x := range ds {
		if a.Can(x.Path) {
			d = append(d, x)
		}
	}
	WriteJSON(w, 200, d)
	return nil
}

type DecisionRequest struct {
	Comment string `json:"comment"`
	Line    int    `json:"line"`
	// ExpectedScopeHash (approve only) is the approval scope the reviewer
	// was shown; see GET /reviews/{id}/approval-scope.
	ExpectedScopeHash string `json:"expected_scope_hash,omitempty"`
	store.SigningCredentials
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	var req DecisionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.Store.ApproveQC(u, rv.ID, req.SigningCredentials, req.Comment, req.ExpectedScopeHash)
	if err != nil {
		return err
	}
	writeReview(w, a, out)
	return nil
}

// writeReview sends a review as the caller may see it: every response that
// carries a review goes through RedactReview.
func writeReview(w http.ResponseWriter, a *store.Access, rv *store.Review) {
	store.RedactReview(a, rv)
	WriteJSON(w, 200, rv)
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	var req DecisionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.Store.RejectQC(u, rv.ID, req.Comment)
	if err != nil {
		return err
	}
	writeReview(w, a, out)
	return nil
}

func (s *Server) withdraw(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	out, err := s.Store.WithdrawQC(u, rv.ID)
	if err != nil {
		return err
	}
	writeReview(w, a, out)
	return nil
}

func (s *Server) comment(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	rv, err := s.loadReview(r, a)
	if err != nil {
		return err
	}
	var req DecisionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.Comment(u, rv.ID, req.Line, req.Comment); err != nil {
		return err
	}
	out, err := s.Store.Review(rv.ID)
	if err != nil {
		return err
	}
	writeReview(w, a, out)
	return nil
}

// ---------------------------------------------------------------- provenance

func (s *Server) recordOutput(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	var req store.RecordOutputRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	paths := []string{req.Path, req.Program.Path}
	for _, d := range req.Deps {
		paths = append(paths, d.Path)
	}
	if err := requireAll(a, paths); err != nil {
		return err
	}
	o, err := s.Store.RecordOutput(u, req)
	if err != nil {
		return err
	}
	o.RedactReason(a)
	WriteJSON(w, 200, o)
	return nil
}

func (s *Server) outputs(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	q := r.URL.Query()
	var os []store.Output
	var err error
	switch {
	case q.Get("program") != "":
		os, err = s.Store.OutputsOfProgram(q.Get("program"))
	case q.Get("history") != "":
		os, err = s.Store.OutputHistory(q.Get("history"))
	default:
		os, err = s.Store.Outputs(q.Get("path"))
	}
	if err != nil {
		return err
	}
	out := []store.Output{}
	for i := range os {
		if a.CanAll(store.OutputPaths(&os[i])...) {
			os[i].RedactReason(a)
			out = append(out, os[i])
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) output(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	id, err := pathInt(r, "id")
	if err != nil {
		return err
	}
	o, err := s.Store.Output(id)
	if err != nil {
		return err
	}
	if !a.CanAll(store.OutputPaths(o)...) {
		return core.NotFound("output not found")
	}
	o.RedactReason(a)
	WriteJSON(w, 200, o)
	return nil
}

// ---------------------------------------------------------------- admin

func (s *Server) audit(w http.ResponseWriter, r *http.Request, u *store.User, a *store.Access) error {
	q := r.URL.Query()
	target := strings.Trim(q.Get("target"), "/")
	// Each event is authorised on its own: administrators see everything,
	// others only path events for paths they can access. Events left out do
	// not count towards the limit: a page is short only at the end.
	limit, before := qLimit(r), qInt(r, "before")
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	out := []store.AuditEvent{}
	for batch := max(limit, 100); len(out) < limit; {
		evs, err := s.Store.Audit(store.AuditQuery{Target: target, User: q.Get("user"), Before: before, Limit: batch, PathOnly: !u.IsAdmin})
		if err != nil {
			return err
		}
		if len(evs) > 0 {
			before = evs[len(evs)-1].Seq
		}
		out = append(out, store.VisibleAudit(a, evs)...)
		if len(evs) < batch {
			break
		}
	}
	WriteJSON(w, 200, out[:min(len(out), limit)])
	return nil
}

// AreaView is an area as the caller sees it, with the caller's project role
// in it.
type AreaView struct {
	store.Area
	Role string `json:"role"`
}

func (s *Server) areas(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	as, err := s.Store.Areas()
	if err != nil {
		return err
	}
	out := []AreaView{}
	for _, ar := range as {
		if a.Can(ar.Path) {
			out = append(out, AreaView{ar, a.Role(ar.Path)})
		}
	}
	WriteJSON(w, 200, out)
	return nil
}

func (s *Server) createArea(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req store.Area
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.CreateArea(u, req); err != nil {
		return err
	}
	as, err := s.Store.Areas()
	if err != nil {
		return err
	}
	p, _ := core.NormPath(req.Path)
	// The area the store updated: the exact path, or else its case variant.
	for _, exact := range []bool{true, false} {
		for _, x := range as {
			if x.Path == p || (!exact && strings.ToLower(x.Path) == strings.ToLower(p)) {
				WriteJSON(w, 200, x)
				return nil
			}
		}
	}
	return core.NotFound("area %s not found", p)
}

type AreaAccessRequest struct {
	Path       string   `json:"path"`
	Restricted bool     `json:"restricted"`
	Members    []string `json:"members"`
}

func (s *Server) areaAccess(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req AreaAccessRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.SetAreaAccess(u, req.Path, req.Restricted, req.Members); err != nil {
		return err
	}
	WriteJSON(w, 200, req)
	return nil
}

type AreaEveryoneRequest struct {
	Path     string `json:"path"`
	Everyone string `json:"everyone"` // contributor, reader or none
}

func (s *Server) areaEveryone(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req AreaEveryoneRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.SetAreaEveryone(u, req.Path, req.Everyone); err != nil {
		return err
	}
	WriteJSON(w, 200, req)
	return nil
}

func (s *Server) areaMembers(w http.ResponseWriter, r *http.Request, _ *store.User, a *store.Access) error {
	p, err := normQ(r)
	if err != nil {
		return err
	}
	if err := a.Require(p); err != nil {
		return err
	}
	// Only registered areas have members: anything else is not found, as a
	// hidden area is.
	as, err := s.Store.Areas()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(as, func(x store.Area) bool { return x.Path == p }) {
		return core.NotFound("%s not found", p)
	}
	ms, err := s.Store.AreaMembers(p)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, ms)
	return nil
}

type AreaMemberRequest struct {
	Path     string `json:"path"`
	Username string `json:"username"`
	Role     string `json:"role"` // admin, contributor or reader; empty removes the member
}

func (s *Server) setAreaMember(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req AreaMemberRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.SetAreaMember(u, req.Path, req.Username, req.Role); err != nil {
		return err
	}
	WriteJSON(w, 200, req)
	return nil
}

type UserRoleRequest struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

func (s *Server) setUserRole(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req UserRoleRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.Store.SetUserRole(u, req.Username, req.Role); err != nil {
		return err
	}
	nu, err := s.Store.UserByName(req.Username)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, nu)
	return nil
}

// UserName is an account as someone who is no administrator sees it: who
// there is to name (as a reviewer, say), without e-mail address or site role.
type UserName struct {
	Username string `json:"username"`
	FullName string `json:"full_name"`
	Active   bool   `json:"active"`
}

// users lists the accounts: in full for an administrator, as names for
// anyone else.
func (s *Server) users(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	us, err := s.Store.Users()
	if err != nil {
		return err
	}
	if u.IsAdmin {
		WriteJSON(w, 200, us)
		return nil
	}
	names := []UserName{}
	for _, x := range us {
		names = append(names, UserName{x.Username, x.FullName, x.Active})
	}
	WriteJSON(w, 200, names)
	return nil
}

type CreateUserRequest struct {
	Username string `json:"username"`
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request, u *store.User, _ *store.Access) error {
	var req CreateUserRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	nu, err := s.Store.CreateUser(u, req.Username, req.FullName, req.Email, req.Password, req.Role)
	if err != nil {
		return err
	}
	WriteJSON(w, 200, nu)
	return nil
}

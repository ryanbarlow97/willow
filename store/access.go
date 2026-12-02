package store

import (
	"database/sql"
	"strings"

	"github.com/ryanbarlow97/willow/core"
)

// Project roles. A user's role in a project (a registered area) decides what
// they may do with the files under it, in the style of GitLab and Gitea:
//
//   - reader: see, check out and search everything; follow QC and outputs.
//   - contributor: also commit, lock, request and perform QC, comment on
//     reviews and record outputs.
//   - admin: also manage the project's members and who else can access it,
//     register areas inside it, break locks and withdraw anyone's QC request.
//
// Site administrators are admins of every project.
const (
	ProjectReader      = "reader"
	ProjectContributor = "contributor"
	ProjectAdmin       = "admin"
)

// Level orders project roles: each includes everything below it.
type Level int

const (
	LevelNone Level = iota
	LevelRead
	LevelContribute
	LevelAdmin
)

// ProjectRole names a level as its project role ("" for none).
func (l Level) ProjectRole() string {
	switch l {
	case LevelRead:
		return ProjectReader
	case LevelContribute:
		return ProjectContributor
	case LevelAdmin:
		return ProjectAdmin
	}
	return ""
}

// levelOf parses a project role; ok is false for anything else.
func levelOf(role string) (Level, bool) {
	switch role {
	case ProjectReader:
		return LevelRead, true
	case ProjectContributor:
		return LevelContribute, true
	case ProjectAdmin:
		return LevelAdmin, true
	}
	return LevelNone, false
}

// Access settings of an area: who, apart from its members, may use it.
const (
	EveryoneContribute = "contributor" // every user with a programmer account may contribute
	EveryoneRead       = "reader"      // everyone may read; only members contribute
	EveryoneNone       = "none"        // restricted: members only, hidden from everyone else
)

// areaRule is one registered area as it applies to one user.
type areaRule struct {
	path       string
	lpath      string // lower case, for matching (Willow's namespace ignores case)
	restricted bool
	everyone   Level // what non-members get, when not restricted
	member     Level // the user's membership role here (LevelNone: not a member)
}

// Access answers "what may this user do with this path?". It is the user's
// project role there (Level):
//
//  1. Site administrators are admins everywhere.
//  2. Under a restricted area the user is not a direct member of, nothing:
//     the area is hidden (an unblinded reporting effort, say). Membership of
//     an enclosing area does not open a restricted one.
//  3. Otherwise the user's membership of the deepest area that contains the
//     path and lists them, so a role given in a study can be raised or
//     lowered for one of its reporting efforts.
//  4. Otherwise, for non-members, the most limited "everyone" setting of the
//     areas containing the path (contributor where nothing says otherwise).
//
// A viewer account (read only) is never more than a reader.
type Access struct {
	user  *User
	areas []areaRule
}

func (s *Store) Access(u *User) (*Access, error) { return loadAccess(s.db, u) }

// loadAccess reads u's access through q, so a write transaction checks it
// against the same state it changes.
func loadAccess(q querier, u *User) (*Access, error) {
	u, err := currentUser(q, u)
	if err != nil {
		return nil, err
	}
	a := &Access{user: u}
	rows, err := q.Query(`SELECT a.path, a.restricted, a.everyone,
		COALESCE((SELECT m.role FROM area_members m WHERE m.path = a.path AND m.user_id = ?), '')
		FROM areas a`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r areaRule
		var everyone, member string
		if err := rows.Scan(&r.path, &r.restricted, &everyone, &member); err != nil {
			return nil, err
		}
		r.lpath = pathFold(r.path)
		r.everyone, _ = levelOf(everyone)
		if r.everyone == LevelNone || r.everyone > LevelContribute {
			r.everyone = LevelContribute
		}
		r.member, _ = levelOf(member)
		a.areas = append(a.areas, r)
	}
	return a, rows.Err()
}

// currentUser returns u with its site role and active flag as q has them
// now, so a request that started before a demotion or deactivation is
// judged by what the account is now. The System pseudo user is not stored.
func currentUser(q querier, u *User) (*User, error) {
	if u.ID == System.ID {
		return u, nil
	}
	c := *u
	if err := q.QueryRow("SELECT role, active FROM users WHERE id = ?", u.ID).Scan(&c.Role, &c.Active); err != nil {
		return nil, err
	}
	c.IsAdmin = c.Role == RoleAdmin && c.Active
	return &c, nil
}

// readOnly reports whether the account can never change anything.
func (u *User) readOnly() bool { return !u.Active || u.Role == RoleViewer }

// Level is the user's project role at path.
func (a *Access) Level(path string) Level {
	if a.user.IsAdmin {
		return LevelAdmin
	}
	lp := pathFold(path)
	everyone, member, depth := LevelContribute, LevelNone, -1
	for _, r := range a.areas {
		if !core.UnderPrefix(lp, r.lpath) {
			continue
		}
		if r.restricted && r.member == LevelNone {
			return LevelNone
		}
		if r.member != LevelNone && len(r.lpath) > depth {
			member, depth = r.member, len(r.lpath)
		}
		if !r.restricted && r.everyone < everyone {
			everyone = r.everyone
		}
	}
	l := everyone
	if depth >= 0 {
		l = member
	}
	if a.user.readOnly() && l > LevelRead {
		l = LevelRead
	}
	return l
}

// Role is the user's project role at path ("" when they cannot see it).
func (a *Access) Role(path string) string { return a.Level(path).ProjectRole() }

// Can reports whether the user may see path (and everything under it).
// Comparison ignores letter case, because Willow's namespace does.
func (a *Access) Can(path string) bool { return a.Level(path) >= LevelRead }

// CanContribute reports whether the user may change path: commit, lock,
// take part in QC of it, record outputs.
func (a *Access) CanContribute(path string) bool { return a.Level(path) >= LevelContribute }

// CanManage reports whether the user administers path's project.
func (a *Access) CanManage(path string) bool { return a.Level(path) >= LevelAdmin }

// RequireLevel checks the user's role at every non-empty path: a path the
// user cannot see is not found (so restricted areas are not revealed); one
// they can see but not act on is forbidden.
func (a *Access) RequireLevel(l Level, paths ...string) error {
	for _, p := range paths {
		if p == "" {
			continue
		}
		have := a.Level(p)
		if have < LevelRead {
			return core.NotFound("%s not found", p)
		}
		if have < l {
			if a.user.readOnly() {
				return core.Forbidden("%s has read-only access", a.user.Username)
			}
			return core.Forbidden("you are a %s of %s; this needs the %s role", have.ProjectRole(), p, l.ProjectRole())
		}
	}
	return nil
}

// requireLevel checks u's role at paths through q (see RequireLevel).
func requireLevel(q querier, u *User, l Level, paths ...string) error {
	a, err := loadAccess(q, u)
	if err != nil {
		return err
	}
	return a.RequireLevel(l, paths...)
}

// MentionsRestricted reports whether text mentions (ignoring case) the path
// of a restricted area the user is not a member of.
func (a *Access) MentionsRestricted(text string) bool {
	if a.user.IsAdmin {
		return false
	}
	// Windows-style separators name the same paths.
	lt := pathFold(strings.ReplaceAll(text, "\\", "/"))
	for _, r := range a.areas {
		if !r.restricted || r.member != LevelNone {
			continue
		}
		lr := r.lpath
		for i := 0; ; {
			j := strings.Index(lt[i:], lr)
			if j < 0 {
				break
			}
			start, end := i+j, i+j+len(lr)
			// A match counts only on path boundaries, so S/QC does not match
			// S/QC2 or XS/QC.
			if (start == 0 || !nameChar(lt[start-1])) && (end == len(lt) || !nameChar(lt[end])) {
				return true
			}
			i = start + 1
		}
	}
	return false
}

// nameChar reports whether c can continue a path segment name.
func nameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c >= 0x80
}

// CanAll reports whether every non-empty path is accessible.
func (a *Access) CanAll(paths ...string) bool {
	for _, p := range paths {
		if p != "" && !a.Can(p) {
			return false
		}
	}
	return true
}

// IsAdmin reports whether the access set belongs to an administrator.
func (a *Access) IsAdmin() bool { return a.user.IsAdmin }

// ReviewPaths lists every file a review refers to.
func ReviewPaths(r *Review) []string {
	ps := []string{r.Path, r.Scope.Program.Path}
	if r.Scope.QC != nil {
		ps = append(ps, r.Scope.QC.Path)
	}
	for _, d := range r.Scope.Deps {
		ps = append(ps, d.Path)
	}
	return ps
}

// Paths lists every file a review scope pins.
func (sc *ReviewScope) Paths() []string {
	ps := []string{sc.Program.Path}
	if sc.QC != nil {
		ps = append(ps, sc.QC.Path)
	}
	for _, d := range sc.Deps {
		ps = append(ps, d.Path)
	}
	return ps
}

// OutputPaths lists every file an output record refers to.
func OutputPaths(o *Output) []string {
	ps := []string{o.Path, o.Program.Path}
	for _, d := range o.Deps {
		ps = append(ps, d.Path)
	}
	return ps
}

// canAttach reports whether u may reference content h in a commit or output:
// either u uploaded those bytes (proving possession) or u can already read a
// path that holds them. Knowing a hash alone is never enough.
//
// It reads through q. A write transaction passes itself: while it holds the
// database's write lock, every other connection of the pool may be an upload
// waiting for that lock, and a query that asked the pool for one would wait
// for them as they wait for it.
func (s *Store) canAttach(q querier, u *User, h string) bool {
	var ok bool
	q.QueryRow("SELECT EXISTS(SELECT 1 FROM blob_uploads WHERE hash = ? AND user_id = ?)", h, u.ID).Scan(&ok)
	if ok {
		return true
	}
	a, err := loadAccess(q, u)
	return err == nil && canReadBlob(q, a, h)
}

// Require returns a not-found error for inaccessible paths, so restricted
// areas are not even revealed to exist.
func (a *Access) Require(path string) error {
	if !a.Can(path) {
		return core.NotFound("%s not found", path)
	}
	return nil
}

// CanReadBlob reports whether some readable path or output log references h.
func (s *Store) CanReadBlob(a *Access, h string) bool { return canReadBlob(s.db, a, h) }

func canReadBlob(q querier, a *Access, h string) bool {
	if a.user.IsAdmin {
		return true
	}
	rows, err := q.Query(`SELECT path FROM file_changes WHERE blob = ?`, h)
	if err != nil {
		return false
	}
	for rows.Next() {
		var p string
		rows.Scan(&p)
		if a.Can(p) {
			rows.Close()
			return true
		}
	}
	rows.Close()
	// A run log is readable only by those who can see its whole output record.
	outs, err := queryOutputsRaw(q, outputSelect+" WHERE o.log_blob = ?", h)
	if err != nil {
		return false
	}
	for i := range outs {
		if a.CanAll(OutputPaths(&outs[i])...) {
			return true
		}
	}
	return false
}

// requireManager checks that actor administers the project at path p (an
// area's own path): a site administrator, or an admin of it or of an
// enclosing area who can see it.
func requireManager(q querier, actor *User, p string) (*Access, error) {
	a, err := loadAccess(q, actor)
	if err != nil {
		return nil, err
	}
	if !a.Can(p) {
		return nil, core.NotFound("area %s is not registered", p)
	}
	if !a.CanManage(p) {
		return nil, core.Forbidden("only administrators of %s can change who can access it", p)
	}
	return a, nil
}

// areaExists fails with not found unless p is a registered area.
func areaExists(q querier, p string) error {
	var ok bool
	if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM areas WHERE path = ?)", p).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return core.NotFound("area %s is not registered", p)
	}
	return nil
}

// SetAreaAccess marks an area restricted (or open) and sets its members:
// members already listed keep their role, new ones become contributors, and
// anyone not listed stops being a member.
func (s *Store) SetAreaAccess(actor *User, path string, restricted bool, members []string) error {
	p, err := core.MustFilePath(path)
	if err != nil {
		return err
	}
	return s.tx(func(t *sql.Tx) error {
		if err := areaExists(t, p); err != nil {
			return err
		}
		if _, err := requireManager(t, actor, p); err != nil {
			return err
		}
		if _, err := t.Exec("UPDATE areas SET restricted = ? WHERE path = ?", restricted, p); err != nil {
			return err
		}
		keep := map[int64]bool{}
		for _, m := range members {
			u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", m))
			if err != nil {
				return core.BadRequest("user %q does not exist", m)
			}
			role := ProjectContributor
			if u.Role == RoleViewer {
				role = ProjectReader
			}
			if _, err := t.Exec("INSERT INTO area_members(path, user_id, role) VALUES (?,?,?) ON CONFLICT(path, user_id) DO NOTHING", p, u.ID, role); err != nil {
				return err
			}
			keep[u.ID] = true
		}
		rows, err := t.Query("SELECT user_id FROM area_members WHERE path = ?", p)
		if err != nil {
			return err
		}
		var drop []int64
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			if !keep[id] {
				drop = append(drop, id)
			}
		}
		rows.Close()
		for _, id := range drop {
			if _, err := t.Exec("DELETE FROM area_members WHERE path = ? AND user_id = ?", p, id); err != nil {
				return err
			}
		}
		return appendAudit(t, actor, "area.access", p, map[string]any{"restricted": restricted, "members": members})
	})
}

// SetAreaEveryone sets who, apart from its members, may use an area:
// EveryoneContribute, EveryoneRead or EveryoneNone (restricted to members).
func (s *Store) SetAreaEveryone(actor *User, path, everyone string) error {
	p, err := core.MustFilePath(path)
	if err != nil {
		return err
	}
	restricted := everyone == EveryoneNone
	if !restricted && everyone != EveryoneContribute && everyone != EveryoneRead {
		return core.BadRequest("access for everyone else must be contributor, reader or none")
	}
	return s.tx(func(t *sql.Tx) error {
		if err := areaExists(t, p); err != nil {
			return err
		}
		acc, err := requireManager(t, actor, p)
		if err != nil {
			return err
		}
		set := everyone
		if restricted {
			set = EveryoneContribute // what members of an enclosing area get if the restriction is lifted
			if err := t.QueryRow("SELECT everyone FROM areas WHERE path = ?", p).Scan(&set); err != nil {
				return err
			}
		}
		if _, err := t.Exec("UPDATE areas SET restricted = ?, everyone = ? WHERE path = ?", restricted, set, p); err != nil {
			return err
		}
		// A project admin who restricts an area they are not a direct
		// member of would lock themselves out of it: keep them in as admin.
		if restricted && !acc.IsAdmin() {
			if _, err := t.Exec("INSERT INTO area_members(path, user_id, role) VALUES (?,?,?) ON CONFLICT(path, user_id) DO NOTHING", p, actor.ID, ProjectAdmin); err != nil {
				return err
			}
		}
		return appendAudit(t, actor, "area.access", p, map[string]any{"everyone": everyone})
	})
}

// SetAreaMember gives username a project role in an area, changes it, or
// (with role "") removes them from the area's members.
func (s *Store) SetAreaMember(actor *User, path, username, role string) error {
	p, err := core.MustFilePath(path)
	if err != nil {
		return err
	}
	if role != "" {
		if _, ok := levelOf(role); !ok {
			return core.BadRequest("project role must be admin, contributor or reader")
		}
	}
	return s.tx(func(t *sql.Tx) error {
		if err := areaExists(t, p); err != nil {
			return err
		}
		if _, err := requireManager(t, actor, p); err != nil {
			return err
		}
		u, err := scanUser(t.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
		if err != nil {
			return core.BadRequest("user %q does not exist", username)
		}
		action := "area.member"
		if role == "" {
			res, err := t.Exec("DELETE FROM area_members WHERE path = ? AND user_id = ?", p, u.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return core.NotFound("%s is not a member of %s", u.Username, p)
			}
			action = "area.member_remove"
		} else {
			if u.Role == RoleViewer && role != ProjectReader {
				return core.BadRequest("%s has a read-only account, so can only be a reader", u.Username)
			}
			if _, err := t.Exec(`INSERT INTO area_members(path, user_id, role) VALUES (?,?,?)
				ON CONFLICT(path, user_id) DO UPDATE SET role = excluded.role`, p, u.ID, role); err != nil {
				return err
			}
		}
		return appendAudit(t, actor, action, p, map[string]any{"user": u.Username, "role": role})
	})
}

// Member is a user's membership of an area.
type Member struct {
	Username string `json:"username"`
	FullName string `json:"full_name"`
	Role     string `json:"role"`
	Account  string `json:"account"` // the user's site role
	Active   bool   `json:"active"`
}

// AreaMembers lists an area's members, admins first. The caller checks that
// the user may see the area.
func (s *Store) AreaMembers(path string) ([]Member, error) {
	rows, err := s.db.Query(`SELECT u.username, u.full_name, m.role, u.role, u.active FROM area_members m JOIN users u ON u.id = m.user_id
		WHERE m.path = ? ORDER BY CASE m.role WHEN 'admin' THEN 0 WHEN 'contributor' THEN 1 ELSE 2 END, u.username`, path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.Username, &m.FullName, &m.Role, &m.Account, &m.Active); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// HiddenMessage replaces the message of a revision the user can see only part
// of. A reason for change written for a restricted or blinded area can
// describe that area, so it is shown only to people who can see every file
// the revision changed. The wording says nothing about why.
const HiddenMessage = "(message hidden)"

// RedactChangeset removes the changes to files the user cannot access, hides
// the message if the revision touched any such file (including files a
// prefix-scoped Log left out) or the message names a restricted area, and
// reports whether anything remains visible.
func (a *Access) RedactChangeset(c *Changeset) bool {
	var vis []FileChange
	for _, f := range c.Changes {
		if a.Can(f.Path) {
			if f.From != "" && !a.Can(f.From) {
				f.From, f.FromRev = "", 0 // renamed out of an area they cannot see
			}
			vis = append(vis, f)
		}
	}
	if len(vis) < len(c.Changes) || !a.CanAll(c.others...) || a.MentionsRestricted(c.Message) {
		c.Message = HiddenMessage
	}
	c.Changes, c.others = vis, nil
	return len(vis) > 0
}

// RedactHistory applies RedactChangeset's message rule to a file's history.
func (s *Store) RedactHistory(a *Access, vs []Version) error {
	hidden := map[int64]bool{}
	for i := range vs {
		h, ok := hidden[vs[i].Rev]
		if !ok {
			all, err := changes(s.db, vs[i].Rev)
			if err != nil {
				return err
			}
			for _, f := range all {
				if !a.Can(f.Path) {
					h = true
				}
			}
			h = h || a.MentionsRestricted(vs[i].Message)
			hidden[vs[i].Rev] = h
		}
		if h {
			vs[i].Message = HiddenMessage
		}
		if vs[i].From != "" && !a.Can(vs[i].From) {
			vs[i].From, vs[i].FromRev = "", 0
		}
	}
	return nil
}

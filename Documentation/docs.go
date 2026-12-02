// Package docs is the Willow reference documentation: manual pages for every
// wlw and willow command and guides, written in Markdown beside this file
// (wlw-*.md, willow-*.md and willow*.md) and rendered in the style of a
// classic command reference (NAME, SYNOPSIS, DESCRIPTION, OPTIONS, ...).
// Every Willow server serves it at /docs; `willow-docs build` writes the same
// pages as a static site.
//
// A server built on Willow adds its own pages to the reference it serves
// with an Extra.
package docs

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"

	"github.com/ryanbarlow97/willow/version"
)

//go:embed wlw*.md willow*.md templates/*.html assets/*
var files embed.FS

// Extra is what a server built on Willow adds to the reference it serves:
// pages of its own, where the index lists them, and a way back to itself.
type Extra struct {
	// Pages holds manual pages as *.md files at its root, written like
	// Willow's own. A page named like one of Willow's replaces it.
	Pages fs.FS
	// Topics are added to the reference index and the navigation drawer,
	// after Willow's. Their icons must be in the docs icon font (see
	// web/scripts/build.mjs).
	Topics []Topic
	// Commands are the program names that open a synopsis line, formatted as
	// wlw and willow are.
	Commands []string
	// Home, when set, is a link in the page header back to the server's own
	// interface.
	Home *Link
}

// Link is a labelled link with a Material Symbols icon.
type Link struct{ Href, Icon, Label string }

// Page is one manual page or guide.
type Page struct {
	Name    string // URL name, e.g. wlw-commit
	Label   string // how the reference index lists it, e.g. commit
	Summary string // the NAME line description
	Kind    string // command or guide
	Section int    // manual section: 1 commands, 5 file formats, 7 guides
	Updated string // version that last changed the page
	HTML    template.HTML
	TOC     []TOCItem
}

type TOCItem struct{ ID, Title string }

// Topic groups pages on the reference index, in the order a reader meets them.
// Icon is a Material Symbols name; web/scripts/build.mjs reads these lines to
// put the icons in the docs icon font.
type Topic struct {
	Title string
	Icon  string
	Pages []string
}

// Topics mirrors the classic reference layout, adapted to Willow: locking
// replaces branching, and QC and provenance get their own sections.
var Topics = []Topic{
	{"Setup and config", "settings", []string{"wlw", "wlw-login", "wlw-whoami", "willowignore", "willowattributes"}},
	{"Getting and creating projects", "download", []string{"wlw-checkout"}},
	{"Basic snapshotting", "commit", []string{"wlw-status", "wlw-add", "wlw-diff", "wlw-commit", "wlw-revert", "wlw-rm", "wlw-mv", "wlw-chmod"}},
	{"Locking and ownership", "lock", []string{"wlw-lock", "wlw-unlock", "wlw-locks"}},
	{"Sharing and updating projects", "sync", []string{"wlw-update", "wlw-resolve"}},
	{"Inspection and comparison", "manage_search", []string{"wlw-log", "wlw-show", "wlw-diff", "wlw-blame", "wlw-cat"}},
	{"QC lifecycle", "fact_check", []string{"wlw-qc", "willowqc", "willowsignatures"}},
	{"Provenance", "account_tree", []string{"wlw-output", "willowprovenance"}},
	{"Guides", "menu_book", []string{"willowtutorial", "willowglossary", "willowqc", "willowsignatures", "willowprovenance", "willowaccess", "willowignore", "willowattributes", "willowformats", "willowapi"}},
	{"Administration", "admin_panel_settings", []string{"willow-verify", "willow-checkpoint", "willow-backup", "willow-user", "willow-area"}},
	{"Server admin", "dns", []string{"willow", "willow-init", "willow-serve"}},
	{"Interfaces", "api", []string{"willowapi", "willowformats"}},
}

// drawerTopics is Topics with each page listed once, under the first topic
// that names it, so the navigation drawer has one entry per page. The
// tutorial and glossary have their own entries at the top of the drawer.
func drawerTopics(topics []Topic) []Topic {
	seen := map[string]bool{"willowtutorial": true, "willowglossary": true}
	var out []Topic
	for _, t := range topics {
		d := Topic{Title: t.Title, Icon: t.Icon}
		for _, n := range t.Pages {
			if !seen[n] {
				seen[n] = true
				d.Pages = append(d.Pages, n)
			}
		}
		if len(d.Pages) > 0 {
			out = append(out, d)
		}
	}
	return out
}

// Site is the loaded documentation.
type Site struct {
	pages  map[string]*Page
	order  []string
	tmpl   map[string]*template.Template
	topics []Topic
	home   *Link
}

var (
	headingIDs = regexp.MustCompile(`(?i)[^a-z0-9]+`)
	h2re       = regexp.MustCompile(`<h2 id="([^"]+)">(.*?)</h2>`)
	dtRe       = regexp.MustCompile(`<dt>(.*?)</dt>`)
	codeRe     = regexp.MustCompile(`<code>(.*?)</code>`)
	tagRe      = regexp.MustCompile(`<[^>]+>`)
	synopsisRe = regexp.MustCompile("(?s)```synopsis\n(.*?)```")
	placeRe    = regexp.MustCompile(`&lt;([a-zA-Z0-9_.:-]+(?:\.\.\.)?)&gt;`)
	shortCode  = regexp.MustCompile(`<code>([^<\s]{1,32})</code>`)
	punctRe    = regexp.MustCompile(`[\[\]|()]|\.\.\.`)
	nameRe     = regexp.MustCompile(`(?s)^\s*<h2 id="_name">.*?</h2>\s*<p>.*?</p>\s*`)
	preRe      = regexp.MustCompile(`(?s)<pre><code( class="[^"]*")?>(.*?)</code></pre>`)
	iconRe     = regexp.MustCompile(`(<i class="icon[^"]*"[^>]*>)\s*([a-z][a-z0-9_]*)\s*(</i>)`)
)

// icons maps Material Symbols names to the private-use codepoints of the
// subset icon font that web/scripts/build.mjs writes for the docs. Pages
// render icons by codepoint, so the font needs no ligature tables.
var icons = func() map[string]string {
	m := map[string]string{}
	b, _ := files.ReadFile("assets/icons.json")
	var hex map[string]string
	json.Unmarshal(b, &hex)
	for name, h := range hex {
		if n, err := strconv.ParseUint(h, 16, 32); err == nil && n <= unicode.MaxRune {
			m[name] = string(rune(n))
		}
	}
	return m
}()

// iconCodepoints replaces icon names inside <i class="icon"> with their
// Material Symbols codepoints.
func iconCodepoints(page []byte) []byte {
	return iconRe.ReplaceAllFunc(page, func(m []byte) []byte {
		sub := iconRe.FindSubmatch(m)
		if cp, ok := icons[string(sub[2])]; ok {
			return append(append(append([]byte{}, sub[1]...), cp...), sub[3]...)
		}
		return m
	})
}

// acronyms keep their capitals when headings are set in sentence case.
var acronyms = map[string]string{"qc": "QC", "api": "API", "http": "HTTP", "cfr": "CFR", "grove": "Grove", "willow": "Willow"}

// sentenceCase turns a manual-page heading such as SEE ALSO into "See also".
// Headings that are not all capitals are left alone. The first word with a
// letter in it starts with a capital (any letter, not only ASCII), unless it
// is an acronym or wlw, which is always written in lower case.
func sentenceCase(s string) string {
	if s != strings.ToUpper(s) {
		return s
	}
	words := strings.Fields(strings.ToLower(s))
	first := true
	for i, w := range words {
		a, acronym := acronyms[w]
		if acronym {
			words[i] = a
		}
		j := strings.IndexFunc(w, unicode.IsLetter)
		if !first || j < 0 {
			continue
		}
		first = false
		if !acronym && w != "wlw" {
			r, n := utf8.DecodeRuneInString(w[j:])
			words[i] = w[:j] + string(unicode.ToTitle(r)) + w[j+n:]
		}
	}
	return strings.Join(words, " ")
}

// sentenceCaseHTML is sentenceCase for a heading as rendered, where & and
// other characters arrive escaped (&amp;). A heading with markup in it is
// left as written.
func sentenceCaseHTML(s string) string {
	if strings.Contains(s, "<") {
		return s
	}
	return html.EscapeString(sentenceCase(html.UnescapeString(s)))
}

// underscoreIDs gives headings classic manual-page anchors: #_synopsis.
type underscoreIDs struct{ seen map[string]int }

func (u *underscoreIDs) Generate(value []byte, kind ast.NodeKind) []byte {
	id := "_" + strings.Trim(headingIDs.ReplaceAllString(strings.ToLower(string(value)), "_"), "_")
	if n := u.seen[id]; n > 0 {
		u.seen[id] = n + 1
		id = fmt.Sprintf("%s_%d", id, n+1)
	} else {
		u.seen[id] = 1
	}
	return []byte(id)
}

func (u *underscoreIDs) Put(value []byte) { u.seen[string(value)]++ }

// synopsis turns a ```synopsis block into a formatted synopsis: the command
// words in bold, <placeholders> as tokens, and the [optional] brackets,
// alternatives and repeats (... ) dimmed.
func synopsis(src string, programs ...string) string {
	names := []string{"wlw", "willow"}
	for _, p := range programs {
		names = append(names, regexp.QuoteMeta(p))
	}
	commandRe := regexp.MustCompile(`^((?:` + strings.Join(names, "|") + `)(?: [a-z][a-z-]*)*)`)
	return synopsisRe.ReplaceAllStringFunc(src, func(block string) string {
		body := synopsisRe.FindStringSubmatch(block)[1]
		lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		for i, line := range lines {
			cmd := commandRe.FindString(line)
			rest := html.EscapeString(line[len(cmd):])
			var b strings.Builder
			last := 0
			for _, m := range placeRe.FindAllStringSubmatchIndex(rest, -1) {
				b.WriteString(punctRe.ReplaceAllString(rest[last:m[0]], `<span class="op">$0</span>`))
				b.WriteString(`<em class="ph"><span class="op">&lt;</span>` + rest[m[2]:m[3]] + `<span class="op">&gt;</span></em>`)
				last = m[1]
			}
			b.WriteString(punctRe.ReplaceAllString(rest[last:], `<span class="op">$0</span>`))
			rest = b.String()
			if cmd != "" {
				cmd = `<b class="cmd">` + html.EscapeString(cmd) + `</b>`
			}
			lines[i] = cmd + rest
		}
		return "<div class=\"synopsis\"><pre>" + strings.Join(lines, "\n") + "</pre></div>\n"
	})
}

func parseFront(name, raw string) (*Page, string, error) {
	p := &Page{Name: name, Label: name, Kind: "command", Section: 1, Updated: version.Version}
	if !strings.HasPrefix(raw, "---\n") {
		return nil, "", fmt.Errorf("%s: missing front matter", name)
	}
	end := strings.Index(raw[4:], "\n---\n")
	if end < 0 {
		return nil, "", fmt.Errorf("%s: unterminated front matter", name)
	}
	for _, line := range strings.Split(raw[4:4+end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "label":
			p.Label = v
		case "summary":
			p.Summary = v
		case "kind":
			p.Kind = v
		case "section":
			fmt.Sscan(v, &p.Section)
		case "updated":
			p.Updated = v
		}
	}
	if p.Summary == "" {
		return nil, "", fmt.Errorf("%s: summary is required", name)
	}
	return p, raw[4+end+5:], nil
}

// permalinked renders a heading or term with a link to itself. The link is
// focusable and labelled; the element takes its accessible name from its own
// text only (aria-labelledby), so headings do not all end in "Link to ...".
func permalinked(tag, id, text, label string) string {
	return fmt.Sprintf(`<%s id="%s" aria-labelledby="%s-text"><span id="%s-text">%s</span><a class="anchor" href="#%s" aria-label="%s"><i class="icon" aria-hidden="true">link</i></a></%s>`,
		tag, id, id, id, text, id, label, tag)
}

// codeBlock marks up a rendered code block as a terminal: "$ " prompts and
// the commands after them stand out from the output, and a copy button
// copies the commands (see docs.js).
func codeBlock(pre string) string {
	m := preRe.FindStringSubmatch(pre)
	lines := strings.Split(m[2], "\n")
	continued := false // the previous command line ended in a backslash
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(l, "$ "); ok {
			lines[i] = `<span class="prompt">$ </span><span class="line-cmd">` + rest + `</span>`
			continued = strings.HasSuffix(rest, `\`)
		} else if continued {
			lines[i] = `<span class="line-cmd">` + l + `</span>`
			continued = strings.HasSuffix(l, `\`)
		}
	}
	return `<div class="code-block"><pre><code` + m[1] + `>` + strings.Join(lines, "\n") + `</code></pre>` +
		`<button class="copy icon-btn" type="button" data-copy-code aria-label="Copy"><i class="icon" aria-hidden="true">content_copy</i></button></div>`
}

// source is one page's Markdown and the file system it comes from.
type source struct {
	fsys fs.FS
	file string
}

// Load parses and renders every page: Willow's own, and those of each extra.
func Load(extra ...Extra) (*Site, error) {
	s := &Site{pages: map[string]*Page{}, tmpl: map[string]*template.Template{}, topics: append([]Topic(nil), Topics...)}
	sources := map[string]source{}
	var programs []string
	for _, pattern := range []string{"wlw*.md", "willow*.md"} {
		entries, err := fs.Glob(files, pattern)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			sources[strings.TrimSuffix(e, ".md")] = source{files, e}
		}
	}
	for _, x := range extra {
		if x.Pages != nil {
			entries, err := fs.Glob(x.Pages, "*.md")
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				sources[strings.TrimSuffix(e, ".md")] = source{x.Pages, e}
			}
		}
		s.topics = append(s.topics, x.Topics...)
		programs = append(programs, x.Commands...)
		if x.Home != nil {
			s.home = x.Home
		}
	}
	for name, src := range sources {
		raw, err := fs.ReadFile(src.fsys, src.file)
		if err != nil {
			return nil, err
		}
		p, body, err := parseFront(name, string(raw))
		if err != nil {
			return nil, err
		}
		md := goldmark.New(
			goldmark.WithExtensions(extension.GFM, extension.DefinitionList),
			goldmark.WithParserOptions(parser.WithAutoHeadingID()),
			goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
		)
		ctx := parser.NewContext(parser.WithIDs(&underscoreIDs{seen: map[string]int{}}))
		var buf bytes.Buffer
		if err := md.Convert([]byte(synopsis(body, programs...)), &buf, parser.WithContext(ctx)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out := buf.String()
		// Every option gets its own anchor, like #_opt_release.
		used := map[string]bool{}
		out = dtRe.ReplaceAllStringFunc(out, func(dt string) string {
			inner := dtRe.FindStringSubmatch(dt)[1]
			key := inner
			if m := codeRe.FindStringSubmatch(inner); m != nil {
				key = m[1]
			}
			key = html.UnescapeString(tagRe.ReplaceAllString(key, ""))
			id := "_opt_" + strings.Trim(headingIDs.ReplaceAllString(strings.ToLower(key), "_"), "_")
			for used[id] {
				id += "_"
			}
			used[id] = true
			return permalinked("dt", id, inner, "Link to this entry")
		})
		// The NAME section repeats what the page header shows.
		out = nameRe.ReplaceAllString(out, "")
		for _, m := range h2re.FindAllStringSubmatch(out, -1) {
			p.TOC = append(p.TOC, TOCItem{ID: m[1], Title: sentenceCase(html.UnescapeString(tagRe.ReplaceAllString(m[2], "")))})
		}
		out = h2re.ReplaceAllStringFunc(out, func(h string) string {
			m := h2re.FindStringSubmatch(h)
			return permalinked("h2", m[1], sentenceCaseHTML(m[2]), "Link to this section")
		})
		// Code blocks get a copy button; see docs.js for what it copies.
		out = preRe.ReplaceAllStringFunc(out, codeBlock)
		// Short inline code (flags, names) never breaks across lines, even at
		// a hyphen; longer code may wrap anywhere.
		out = shortCode.ReplaceAllString(out, `<code class="nobr">$1</code>`)
		p.HTML = template.HTML(out)
		s.pages[name] = p
		s.order = append(s.order, name)
	}
	sort.Strings(s.order)
	for _, t := range s.topics {
		for _, n := range t.Pages {
			if s.pages[n] == nil {
				return nil, fmt.Errorf("topic %q lists %s, which has no page", t.Title, n)
			}
		}
	}
	layout, _ := files.ReadFile("templates/layout.html")
	for _, name := range []string{"index", "page", "notfound"} {
		body, _ := files.ReadFile("templates/" + name + ".html")
		t, err := template.New(name).Funcs(template.FuncMap{
			"page": func(n string) *Page { return s.pages[n] },
			"item": func(href, icon, label string, current any) map[string]any {
				return map[string]any{"href": href, "icon": icon, "label": label, "current": current}
			},
			"kind": func(p *Page) string {
				switch {
				case p.Kind == "command":
					return "Command"
				case p.Section == 5:
					return "File format"
				}
				return "Guide"
			},
		}).Parse(string(layout))
		if err == nil {
			_, err = t.Parse(string(body))
		}
		if err != nil {
			return nil, fmt.Errorf("docs template %s: %w", name, err)
		}
		s.tmpl[name] = t
	}
	return s, nil
}

type view struct {
	Title    string
	Home     bool // the reference index
	Page     *Page
	Topics   []Topic
	Drawer   []Topic
	Commands []*Page
	Guides   []*Page
	HomeLink *Link // a server's link back to its own interface
	Version  string
	Date     string // of the commit the program was built from; may be empty
}

func (s *Site) view(title string, p *Page) view {
	v := view{Title: title, Page: p, Topics: s.topics, Drawer: drawerTopics(s.topics), HomeLink: s.home, Version: version.Version, Date: version.Date}
	for _, n := range s.order {
		pg := s.pages[n]
		if pg.Kind == "guide" {
			v.Guides = append(v.Guides, pg)
		} else {
			v.Commands = append(v.Commands, pg)
		}
	}
	return v
}

func (s *Site) render(name string, v view) ([]byte, error) {
	var buf bytes.Buffer
	if err := s.tmpl[name].ExecuteTemplate(&buf, "layout", v); err != nil {
		return nil, err
	}
	return iconCodepoints(buf.Bytes()), nil
}

// Index renders the reference index.
func (s *Site) Index() ([]byte, error) {
	v := s.view("Reference", nil)
	v.Home = true
	return s.render("index", v)
}

// Render renders one page, or reports false if it does not exist.
func (s *Site) Render(name string) ([]byte, bool, error) {
	p, ok := s.pages[name]
	if !ok {
		return nil, false, nil
	}
	b, err := s.render("page", s.view(p.Name, p))
	return b, true, err
}

// SearchIndex is the client-side search data.
func (s *Site) SearchIndex() []byte {
	type entry struct {
		Name    string `json:"name"`
		Label   string `json:"label"`
		Summary string `json:"summary"`
		Kind    string `json:"kind"`
	}
	var out []entry
	for _, n := range s.order {
		p := s.pages[n]
		out = append(out, entry{p.Name, p.Label, p.Summary, p.Kind})
	}
	b, _ := json.Marshal(out)
	return b
}

// Pages lists page names.
func (s *Site) Pages() []string { return append([]string(nil), s.order...) }

const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"

// Handler serves the documentation under /docs. It needs no sign-in: the
// reference describes the tool, not any study.
func (s *Site) Handler() http.Handler {
	assets, _ := fs.Sub(files, "assets")
	static := http.StripPrefix("/docs/assets/", http.FileServer(http.FS(assets)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/docs"), "/")
		switch {
		case strings.HasPrefix(rest, "assets/"):
			w.Header().Set("Cache-Control", "no-cache")
			static.ServeHTTP(w, r)
			return
		case rest == "search.json":
			w.Header().Set("Content-Type", "application/json")
			w.Write(s.SearchIndex())
			return
		}
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var b []byte
		var err error
		found := true
		if rest == "" {
			b, err = s.Index()
		} else {
			b, found, err = s.Render(rest)
		}
		if err == nil && !found {
			w.WriteHeader(http.StatusNotFound)
			b, err = s.render("notfound", s.view("Not found", nil))
		}
		if err != nil {
			http.Error(w, "documentation error: "+err.Error(), 500)
			return
		}
		w.Write(b)
	})
}

// rootedRe matches the start of an attribute that links into the reference.
var rootedRe = regexp.MustCompile(`\b(href|src|action)="/docs/`)

// Build writes the documentation as a static site under out: /docs/index.html,
// /docs/<page>/index.html, the assets, and a root page that opens /docs.
func (s *Site) Build(out string) error { return s.BuildAt(out, "") }

// BuildAt is Build for a site that is not served from the root of its host:
// base is the path the site is published under, such as /willow for
// https://example.github.io/willow/, and every link is written below it.
func (s *Site) BuildAt(out, base string) error {
	if base = strings.Trim(base, "/"); base != "" {
		base = "/" + base
	}
	write := func(rel string, b []byte) error {
		if base != "" && strings.HasSuffix(rel, ".html") {
			b = rootedRe.ReplaceAll(b, []byte(`$1="`+html.EscapeString(base)+`/docs/`))
		}
		p := filepath.Join(out, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0o644)
	}
	idx, err := s.Index()
	if err != nil {
		return err
	}
	if err := write("docs/index.html", idx); err != nil {
		return err
	}
	for _, n := range s.order {
		b, _, err := s.Render(n)
		if err != nil {
			return err
		}
		if err := write("docs/"+n+"/index.html", b); err != nil {
			return err
		}
	}
	nf, err := s.render("notfound", s.view("Not found", nil))
	if err != nil {
		return err
	}
	if err := write("404.html", nf); err != nil {
		return err
	}
	if err := write("docs/search.json", s.SearchIndex()); err != nil {
		return err
	}
	home := html.EscapeString(base) + "/docs/"
	if err := write("index.html", []byte(`<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0; url=`+home+`"><title>Willow</title><a href="/docs/">Willow documentation</a>`)); err != nil {
		return err
	}
	return fs.WalkDir(files, "assets", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := files.ReadFile(p)
		return write("docs/"+p, b)
	})
}

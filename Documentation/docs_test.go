package docs

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestEveryPageRendersAndEveryLinkResolves loads the reference, renders the
// index and every page, and checks that every /docs/ link points at a page.
func TestEveryPageRendersAndEveryLinkResolves(t *testing.T) {
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Pages()) < 30 {
		t.Fatalf("only %d pages", len(s.Pages()))
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	link := regexp.MustCompile(`href="/docs/([^"#?]*)`)
	literalEmphasis := regexp.MustCompile(`[_*]&lt;|&gt;[_*]`)
	unresolvedIcon := regexp.MustCompile(`<i class="icon[^"]*"[^>]*>\s*[a-z][a-z0-9_]*\s*</i>`)
	seen := map[string]bool{}
	check := func(url string) string {
		resp, err := http.Get(srv.URL + url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b := new(strings.Builder)
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		if resp.StatusCode != 200 {
			t.Errorf("%s: %s", url, resp.Status)
		}
		return b.String()
	}
	pages := append([]string{""}, s.Pages()...)
	for _, p := range pages {
		body := check("/docs/" + p)
		if p != "" {
			// The NAME section is folded into the page header, which carries
			// its anchor; a NAME heading left in the body would duplicate it.
			if n := strings.Count(body, `id="_name"`); n != 1 || strings.Contains(body, `<h2 id="_name"`) {
				t.Errorf("%s: want the _name anchor once, on the header (found %d)", p, n)
			}
		}
		// Emphasis delimiters straight after a letter, as in r_<n>_ or r*<n>*,
		// cannot open emphasis, so they render literally instead of
		// italicising the placeholder. Write r<em>&lt;n&gt;</em> instead.
		if m := literalEmphasis.FindStringIndex(body); m != nil {
			t.Errorf("/docs/%s: literal emphasis delimiter: %s", p, body[max(0, m[0]-40):min(len(body), m[1]+40)])
		}
		if m := unresolvedIcon.FindString(body); m != "" {
			t.Errorf("/docs/%s: icon without a codepoint (rebuild web assets?): %s", p, m)
		}
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			target := strings.TrimSuffix(m[1], "/")
			if target == "" || strings.HasPrefix(target, "assets/") || seen[target] {
				continue
			}
			seen[target] = true
			if _, ok, _ := s.Render(target); !ok {
				t.Errorf("page %q links to missing /docs/%s", p, target)
			}
		}
	}
	resp, _ := http.Get(srv.URL + "/docs/no-such-page")
	if resp.StatusCode != 404 {
		t.Errorf("missing page: %s", resp.Status)
	}
	if !strings.Contains(string(s.SearchIndex()), `"wlw-commit"`) {
		t.Error("search index lacks wlw-commit")
	}
}

func TestSynopsisFormatting(t *testing.T) {
	got := synopsis("```synopsis\nwlw commit -m <reason> [<path>...]\nwillow serve --addr <host:port>\n```\n")
	for _, want := range []string{
		`<b class="cmd">wlw commit</b>`,
		`<em class="ph"><span class="op">&lt;</span>reason<span class="op">&gt;</span></em>`,
		`<span class="op">[</span><em class="ph"><span class="op">&lt;</span>path<span class="op">&gt;</span></em><span class="op">...</span><span class="op">]</span>`,
		`<em class="ph"><span class="op">&lt;</span>host:port<span class="op">&gt;</span></em>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("synopsis lacks %s\ngot %s", want, got)
		}
	}
}

func TestCodeBlockContinuation(t *testing.T) {
	got := codeBlock("<pre><code>$ wlw output record a \\\n    --log b\nRecorded\n$ wlw output list\n</code></pre>")
	for _, want := range []string{
		`<span class="line-cmd">wlw output record a \</span>`,
		`<span class="line-cmd">    --log b</span>`,
		"\nRecorded\n",
		`<span class="line-cmd">wlw output list</span>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("code block lacks %s\ngot %s", want, got)
		}
	}
}

func TestSentenceCase(t *testing.T) {
	for in, want := range map[string]string{
		"SEE ALSO": "See also", "REQUESTING QC": "Requesting QC", "WLW COMMANDS": "wlw commands",
		"GROVE COMMANDS": "Grove commands", "Working copy": "Working copy",
		"FILES & DIRECTORIES": "Files & directories", "LOCKS & QC": "Locks & QC",
		"& MORE": "& More", "1. OVERVIEW": "1. Overview",
		"ÉTAPES SUIVANTES": "Étapes suivantes", "ÜBERSICHT": "Übersicht", "ΣΥΝΟΨΗ": "Συνοψη",
		"Énfasis ya escrito": "Énfasis ya escrito",
	} {
		if got := sentenceCase(in); got != want {
			t.Errorf("sentenceCase(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"FILES &amp; DIRECTORIES":           "Files &amp; directories",
		"ÉTAPES &amp; R&Eacute;SUM&Eacute;": "Étapes &amp; résumé",
		"QUOTED &quot;NAMES&quot;":          "Quoted &#34;names&#34;",
		"USING <code>WLW</code>":            "USING <code>WLW</code>",
	} {
		if got := sentenceCaseHTML(in); got != want {
			t.Errorf("sentenceCaseHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

// Links to #_willow from before the redesign still land on the suite line
// that used to close every page.
func TestWillowAnchor(t *testing.T) {
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range s.Pages() {
		page, ok, err := s.Render(name)
		if err != nil || !ok {
			t.Fatalf("Render(%q) = %v, %v", name, ok, err)
		}
		if !strings.Contains(string(page), `id="_willow"`) {
			t.Errorf("%s has no #_willow anchor", name)
		}
	}
}

// A static site published below a path (a project site on GitHub Pages is
// at /<repository>/) must keep every link below that path, and every link
// must name a file that the build wrote.
func TestBuildAtBasePath(t *testing.T) {
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := s.BuildAt(out, "/willow/"); err != nil {
		t.Fatal(err)
	}
	rooted := regexp.MustCompile(`(?:href|src|action)="(/[^"#?]*)`)
	pages := 0
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") {
			return err
		}
		pages++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		for _, m := range rooted.FindAllStringSubmatch(string(b), -1) {
			target, ok := strings.CutPrefix(m[1], "/willow/docs/")
			if !ok {
				t.Errorf("%s: link %s is not below /willow/docs/", rel, m[1])
				continue
			}
			file := filepath.Join(out, "docs", filepath.FromSlash(target))
			if fi, err := os.Stat(file); err == nil && fi.IsDir() {
				file = filepath.Join(file, "index.html")
			}
			if _, err := os.Stat(file); err != nil {
				t.Errorf("%s: link %s names no file in the site", rel, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := len(s.Pages()) + 3; pages != want { // and the index, the root page and 404.html
		t.Errorf("built %d HTML files, want %d", pages, want)
	}
	root, _ := os.ReadFile(filepath.Join(out, "index.html"))
	if !strings.Contains(string(root), `url=/willow/docs/"`) {
		t.Errorf("the root page does not open /willow/docs/: %s", root)
	}

	// With no base path the site is as it was: links start at /docs/.
	plain := t.TempDir()
	if err := s.Build(plain); err != nil {
		t.Fatal(err)
	}
	page, _ := os.ReadFile(filepath.Join(plain, "docs", "wlw-commit", "index.html"))
	if !strings.Contains(string(page), `href="/docs/assets/docs.css"`) || strings.Contains(string(page), "/willow/") {
		t.Error("a build with no base path does not link from /docs/")
	}
}

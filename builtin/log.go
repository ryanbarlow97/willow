package builtin

import (
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdLog(args []string, server string) error {
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	n := fs.Int("n", 20, "number of revisions")
	pos := parse(fs, args)
	if err := atMost(1, pos, "wlw log [-n <count>] [<path>]"); err != nil {
		return err
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p := ""
	if c.ws != nil {
		p = c.ws.Cfg.Root
	}
	if len(pos) > 0 {
		if p, err = c.repoPath(pos[0]); err != nil {
			return err
		}
	}
	var cs []store.Changeset
	if err := c.remote.Get("/log", client.Q("path", p, "limit", strconv.Itoa(*n)), &cs); err != nil {
		return err
	}
	emit(cs, func() {
		for _, x := range cs {
			fmt.Printf("r%-6d %s  %-10s %s\n", x.Rev, x.CreatedAt[:16], x.Author, firstLine(x.Message))
			printChanges(x.Changes, "          ")
		}
	})
	return nil
}

// printChanges lists a changeset's files, a rename as one R line with the
// path it came from (its delete half is left out), as svn status shows it.
func printChanges(fcs []store.FileChange, indent string) {
	renamed := map[string]bool{}
	for _, f := range fcs {
		if f.From != "" {
			renamed[f.From] = true
		}
	}
	for _, f := range fcs {
		switch {
		case f.From != "":
			fmt.Printf("%sR %s (from %s@r%d)\n", indent, f.Path, f.From, f.FromRev)
		case f.Action == "D" && renamed[f.Path]:
		default:
			fmt.Printf("%s%s %s\n", indent, f.Action, f.Path)
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

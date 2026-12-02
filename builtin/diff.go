package builtin

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdDiff(args []string, server string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	from := fs.Int64("from", 0, "server-side diff: from revision")
	to := fs.Int64("to", 0, "server-side diff: to revision")
	pos := parse(fs, args)
	c, err := open(server, false)
	if err != nil {
		return err
	}
	if *from > 0 || c.ws == nil {
		if len(pos) != 1 {
			return errors.New("usage: wlw diff --from N [--to M] <path>")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		var d store.FileDiff
		if err := c.remote.Get("/diff", client.Q("path", p, "from", client.Rev(*from), "to", client.Rev(*to)), &d); err != nil {
			return err
		}
		emit(d, func() { printDiff(d) })
		return nil
	}
	ls, err := c.locals(pos)
	if err != nil {
		return err
	}
	out, err := c.ws.LocalDiff(ls)
	if err != nil {
		return err
	}
	emit(map[string]string{"diff": out}, func() { fmt.Print(out) })
	return nil
}

// printDiff prints a file's unified diff, and before it the notes the
// diff does not carry itself (it has the line-ending ones): a change of the
// executable flag.
func printDiff(d store.FileDiff) {
	for _, n := range d.Notes {
		if !strings.Contains(d.Unified, "# "+n+"\n") {
			fmt.Printf("# %s: %s\n", d.Path, n)
		}
	}
	fmt.Print(d.Unified)
}

package builtin

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdShow(args []string, server string) error {
	if len(args) != 1 {
		return errors.New("usage: wlw show <rev>")
	}
	rev, err := strconv.ParseInt(strings.TrimPrefix(args[0], "r"), 10, 64)
	if err != nil {
		return err
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	var cs store.Changeset
	if err := c.remote.Get("/changesets/"+client.Itoa(rev), nil, &cs); err != nil {
		return err
	}
	var ds []store.FileDiff
	if err := c.remote.Get("/changesets/"+client.Itoa(rev)+"/diff", nil, &ds); err != nil {
		return err
	}
	emit(map[string]any{"changeset": cs, "diffs": ds}, func() {
		fmt.Printf("r%d  %s  %s\nid %s\n\n    %s\n\n", cs.Rev, cs.Author, cs.CreatedAt, cs.ID, strings.ReplaceAll(cs.Message, "\n", "\n    "))
		for _, d := range ds {
			if d.From != "" {
				fmt.Printf("R %s (from %s)\n", d.Path, d.From)
			}
			if d.Binary {
				fmt.Printf("%s %s (binary)\n", d.Action, d.Path)
				continue
			}
			printDiff(d)
		}
	})
	return nil
}

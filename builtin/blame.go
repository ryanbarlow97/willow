package builtin

import (
	"errors"
	"flag"
	"fmt"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdBlame(args []string, server string) error {
	fs := flag.NewFlagSet("blame", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: wlw blame <path>")
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p, err := c.repoPath(pos[0])
	if err != nil {
		return err
	}
	var bl []store.BlameLine
	if err := c.remote.Get("/blame", client.Q("path", p, "rev", client.Rev(*rev)), &bl); err != nil {
		return err
	}
	emit(bl, func() {
		for _, l := range bl {
			fmt.Printf("r%-5d %-10s %4d  %s\n", l.Rev, l.Author, l.Line, l.Text)
		}
	})
	return nil
}

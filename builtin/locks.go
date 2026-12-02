package builtin

import (
	"fmt"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdLocks(args []string, server string) error {
	args = noOptions(args)
	if err := atMost(1, args, "wlw locks [<path>]"); err != nil {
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
	if len(args) > 0 {
		if p, err = c.repoPath(args[0]); err != nil {
			return err
		}
	}
	var ls []store.Lock
	if err := c.remote.Get("/locks", client.Q("path", p), &ls); err != nil {
		return err
	}
	emit(ls, func() {
		for _, l := range ls {
			fmt.Printf("%-12s %s  %s  %s\n", l.Owner, l.AcquiredAt[:16], l.Path, l.Comment)
		}
	})
	return nil
}

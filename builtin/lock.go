package builtin

import (
	"flag"
	"fmt"
)

func cmdLock(args []string) error {
	fs := flag.NewFlagSet("lock", flag.ContinueOnError)
	msg := fs.String("m", "", "comment")
	pos := parse(fs, args)
	return wsLocals(pos, func(c *ctx, ls []string) error {
		locks, err := c.ws.Lock(ls, *msg)
		if err != nil {
			return err
		}
		emit(locks, func() {
			for _, l := range locks {
				fmt.Println("Locked", l.Path)
			}
		})
		return nil
	})
}

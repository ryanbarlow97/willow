package builtin

import (
	"flag"
	"fmt"
)

func cmdUnlock(args []string) error {
	fs := flag.NewFlagSet("unlock", flag.ContinueOnError)
	force := fs.Bool("force", false, "administrators: release another user's lock")
	reason := fs.String("reason", "", "reason (required with --force)")
	pos := parse(fs, args)
	return wsLocals(pos, func(c *ctx, ls []string) error {
		if err := c.ws.Unlock(ls, *force, *reason); err != nil {
			return err
		}
		emit(map[string]any{"unlocked": ls}, func() {
			for _, l := range ls {
				fmt.Println("Unlocked", l)
			}
		})
		return nil
	})
}

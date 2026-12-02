package builtin

import (
	"flag"
	"fmt"
)

func cmdRm(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	force := fs.Bool("force", false, "delete files even if they have uncommitted changes")
	return wsLocals(parse(fs, args), func(c *ctx, ls []string) error {
		if err := c.ws.Remove(ls, *force); err != nil {
			return err
		}
		emit(map[string]any{"removed": ls}, func() {
			for _, l := range ls {
				fmt.Println("D", l)
			}
		})
		return nil
	})
}

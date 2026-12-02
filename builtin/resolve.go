package builtin

import (
	"errors"
	"flag"
	"fmt"
)

func cmdResolve(args []string) error {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	mine := fs.Bool("mine", false, "keep your version")
	theirs := fs.Bool("theirs", false, "take the server version")
	pos := parse(fs, args)
	mode := ""
	switch {
	case *mine && !*theirs:
		mode = "mine"
	case *theirs && !*mine:
		mode = "theirs"
	default:
		return errors.New("usage: wlw resolve --mine|--theirs <path>...")
	}
	return wsLocals(pos, func(c *ctx, ls []string) error {
		for _, l := range ls {
			if err := c.ws.Resolve(l, mode); err != nil {
				return err
			}
		}
		emit(map[string]any{"resolved": ls, "kept": mode}, func() {
			for _, l := range ls {
				fmt.Printf("Resolved %s (kept %s)\n", l, mode)
			}
		})
		return nil
	})
}

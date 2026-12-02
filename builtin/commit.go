package builtin

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

func cmdCommit(args []string) error {
	fs := flag.NewFlagSet("commit", flag.ContinueOnError)
	msg := fs.String("m", "", "reason for change (required)")
	release := fs.Bool("release", false, "release your locks on the committed files")
	pos := parse(fs, args)
	c, err := open("", true)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*msg) == "" {
		return errors.New("a reason for change is required: wlw commit -m \"...\"")
	}
	ls, err := c.locals(pos)
	if err != nil {
		return err
	}
	res, err := c.ws.Commit(*msg, ls, *release)
	if err != nil {
		return err
	}
	emit(res, func() {
		printChanges(res.Changeset.Changes, "")
		fmt.Printf("Committed r%d\n", res.Changeset.Rev)
		for _, p := range res.Invalidated {
			fmt.Printf("  validation revoked: %s is back in development\n", p)
		}
	})
	return nil
}

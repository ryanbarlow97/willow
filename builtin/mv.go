package builtin

import (
	"errors"
	"fmt"

	"github.com/ryanbarlow97/willow/core"
)

func cmdMv(args []string) error {
	args = noOptions(args)
	if len(args) != 2 {
		return errors.New("usage: wlw mv <path> <new-path>")
	}
	return wsLocals(args, func(c *ctx, ls []string) error {
		if err := c.ws.Move(ls[0], ls[1]); err != nil {
			return err
		}
		to := core.NFC(ls[1])
		emit(map[string]string{"from": ls[0], "to": to}, func() { fmt.Printf("R %s (from %s)\n", to, ls[0]) })
		return nil
	})
}

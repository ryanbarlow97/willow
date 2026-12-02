package builtin

import (
	"errors"
	"fmt"
)

func cmdChmod(args []string) error {
	args = noOptions(args)
	if len(args) < 2 || (args[0] != "+x" && args[0] != "-x") {
		return errors.New("usage: wlw chmod +x|-x <path>...")
	}
	exec := args[0] == "+x"
	return wsLocals(args[1:], func(c *ctx, ls []string) error {
		if err := c.ws.Chmod(ls, exec); err != nil {
			return err
		}
		emit(map[string]any{"exec": exec, "paths": ls}, func() {
			for _, l := range ls {
				fmt.Println(args[0], l)
			}
		})
		return nil
	})
}

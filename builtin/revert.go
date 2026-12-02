package builtin

import "fmt"

func cmdRevert(args []string) error {
	return wsLocals(noOptions(args), func(c *ctx, ls []string) error {
		done, err := c.ws.Revert(ls)
		if done == nil {
			done = []string{}
		}
		emit(done, func() {
			for _, d := range done {
				fmt.Println("Reverted", d)
			}
		})
		return err
	})
}

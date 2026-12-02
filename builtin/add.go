package builtin

import "fmt"

func cmdAdd(args []string) error {
	return wsLocals(noOptions(args), func(c *ctx, ls []string) error {
		added, err := c.ws.Add(ls)
		if added == nil {
			added = []string{}
		}
		emit(added, func() {
			for _, a := range added {
				fmt.Println("A", a)
			}
		})
		return err
	})
}

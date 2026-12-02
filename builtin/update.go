package builtin

import (
	"flag"
	"fmt"
)

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	if err := atMost(0, parse(fs, args), "wlw update [--rev <n>] (it updates the whole working copy)"); err != nil {
		return err
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	res, err := c.ws.Update(*rev)
	if err != nil {
		return err
	}
	emit(res, func() {
		for _, p := range res.Added {
			fmt.Println("A", p)
		}
		for _, p := range res.Updated {
			fmt.Println("U", p)
		}
		for _, p := range res.Removed {
			fmt.Println("D", p)
		}
		for _, p := range res.Conflicts {
			fmt.Println("C", p, "(server version saved under .willow/conflicts; run 'wlw resolve')")
		}
		fmt.Printf("At r%d\n", res.Rev)
	})
	return nil
}

package builtin

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdStatus(args []string) error {
	if err := atMost(0, noOptions(args), "wlw status"); err != nil {
		return err
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	c.ws.Close() // status only reads the workspace
	sts, err := c.ws.Status(false)
	if err != nil {
		return err
	}
	mine := map[string]bool{}
	var ls []store.Lock
	if c.ws.Remote.Get("/locks", client.Q("path", c.ws.Cfg.Root), &ls) == nil {
		for _, l := range ls {
			if local, ok := c.ws.LocalPath(l.Path); ok && l.Owner == c.user {
				mine[local] = true
			}
		}
	}
	for i := range sts {
		// a renamed file's lock is still on the path it was renamed from
		sts[i].Locked = mine[sts[i].Path] || (sts[i].From != "" && mine[sts[i].From])
	}
	lockedOnly := []string{}
	for l := range mine {
		lockedOnly = append(lockedOnly, l)
	}
	sort.Strings(lockedOnly)
	emit(map[string]any{"rev": c.ws.Cfg.Rev, "root": c.ws.Cfg.Root, "files": sts, "locked": lockedOnly}, func() {
		fmt.Printf("Workspace //%s at r%d\n", c.ws.Cfg.Root, c.ws.Cfg.Rev)
		for _, s := range sts {
			k := " "
			if s.Locked {
				k = "K"
			}
			if s.From != "" {
				fmt.Printf("%s %s %s (from %s)\n", s.Code, k, s.Path, s.From)
				continue
			}
			fmt.Printf("%s %s %s\n", s.Code, k, s.Path)
		}
		if len(lockedOnly) > 0 {
			fmt.Printf("Locked by you: %s\n", strings.Join(lockedOnly, ", "))
		}
	})
	return nil
}

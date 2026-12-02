package builtin

import (
	"fmt"

	"github.com/ryanbarlow97/willow/store"
)

func cmdWhoami(server string) error {
	c, err := open(server, false)
	if err != nil {
		return err
	}
	var u store.User
	if err := c.remote.Get("/me", nil, &u); err != nil {
		return err
	}
	emit(u, func() { fmt.Printf("%s (%s) on %s, role %s\n", u.Username, u.FullName, c.remote.Base, u.Role) })
	return nil
}

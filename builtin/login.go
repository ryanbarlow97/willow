package builtin

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/ryanbarlow97/willow/client"
)

func cmdLogin(args []string, server string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	identity := fs.String("i", "", "private key file")
	fs.StringVar(identity, "identity", "", "private key file")
	pos := parse(fs, args)
	if err := atMost(1, pos, "wlw login <server> [-i <keyfile>]"); err != nil {
		return err
	}
	if len(pos) > 0 {
		server = pos[0]
	}
	server = client.NormServer(server)
	if server == "" {
		return errors.New("usage: wlw login <server> [-i keyfile]")
	}
	host, _ := os.Hostname()
	res, err := client.Login(server, *identity, "", "wlw@"+host)
	if err != nil {
		return err
	}
	if _, err := client.SaveLogin(server, res, true); err != nil {
		return fmt.Errorf("signed in, but could not save the sign-in: %w", err)
	}
	key := res.Key + " (ssh-agent)"
	if res.File != "" {
		key = res.Key + " (" + res.File + ")"
	}
	emit(res.User, func() {
		fmt.Printf("Signed in to %s as %s (%s) with SSH key %s\n", server, res.User.Username, res.User.FullName, key)
	})
	return nil
}

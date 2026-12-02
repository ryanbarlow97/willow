package builtin

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

// stdin is shared so prompts read consecutive lines when input is piped.
var stdin = bufio.NewReader(os.Stdin)

func init() {
	client.PassphrasePrompt = func(path string) ([]byte, error) {
		if jsonOut || !term.IsTerminal(int(os.Stdin.Fd())) {
			return nil, fmt.Errorf("%s is encrypted with a passphrase; load it into ssh-agent to use it from a script or editor", path)
		}
		pp, err := readPassword("Passphrase for " + path + ": ")
		return []byte(pp), err
	}
}

func readPassword(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	// non-interactive (scripts, tests): first line of stdin
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("password required on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// signingCredentials runs the e-signature ceremony: the signer re-enters both
// user name and password and is shown what they are signing.
func signingCredentials(user, meaning string) (store.SigningCredentials, error) {
	if !jsonOut {
		fmt.Fprintf(os.Stderr, "Electronic signature\n  Meaning: %s\n  Signer:  %s\nBy entering your password you sign this record.\n", meaning, user)
	}
	name := user
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "User name: ")
		l, _ := stdin.ReadString('\n')
		name = strings.TrimSpace(l)
	}
	pw, err := readPassword("Password: ")
	return store.SigningCredentials{Username: name, Password: pw}, err
}

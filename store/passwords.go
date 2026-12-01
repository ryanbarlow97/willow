package store

import (
	_ "embed"
	"strings"
	"sync"

	"github.com/ryanbarlow97/willow/core"
)

// Password policy, in the manner of GitLab's: a length range, and no password
// that is among the most common or is the account's own name or address.
// The list is embedded so the server checks it offline; nothing is sent anywhere.

//go:embed common-passwords.txt
var commonPasswordList string

var commonPasswords = sync.OnceValue(func() map[string]bool {
	m := make(map[string]bool, 10000)
	header := true // the leading # lines; later ones are passwords
	for _, l := range strings.Split(commonPasswordList, "\n") {
		header = header && strings.HasPrefix(l, "#")
		if l = strings.TrimSpace(l); l != "" && !header {
			m[l] = true
		}
	}
	return m
})

// checkNewPassword checks a password being set for the account with these
// user name, full name and email address.
func checkNewPassword(pw, username, fullName, email string) error {
	if len(pw) < 8 {
		return core.BadRequest("password must be at least 8 characters")
	}
	if len(pw) > 1024 {
		return core.BadRequest("password must be at most 1024 characters")
	}
	if commonPasswords()[strings.ToLower(pw)] {
		return core.BadRequest("that password is one of the most commonly used, so it is easy to guess; choose another")
	}
	local, _, _ := strings.Cut(email, "@")
	for _, own := range []string{username, email, local, fullName, strings.Join(strings.Fields(fullName), "")} {
		if own = strings.TrimSpace(own); own != "" && strings.EqualFold(strings.TrimSpace(pw), own) {
			return core.BadRequest("password must not be your user name, name or email address")
		}
	}
	return nil
}

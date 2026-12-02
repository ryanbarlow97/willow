package builtin

import (
	"errors"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/core"
)

type ctx struct {
	ws     *client.Workspace
	remote *client.Remote
	user   string
	cache  *client.Cache
}

func open(server string, needWS bool) (*ctx, error) {
	c := &ctx{cache: client.OpenCache()}
	if ws, err := client.FindWorkspace("."); err == nil {
		c.ws, c.remote, c.user = ws, ws.Remote, ws.Username
		if !needWS {
			// These commands only read the workspace: let others use it.
			ws.Close()
		}
	} else if needWS || !errors.Is(err, client.ErrNotWorkspace) {
		return nil, err
	}
	if c.remote == nil || server != "" {
		creds := client.LoadCredentials()
		s := client.NormServer(server)
		if s == "" {
			s = creds.Default
		}
		if s == "" {
			return nil, errors.New("no server: run 'wlw login <server>' or pass --server")
		}
		c.remote, c.user = client.Connect(s)
	}
	return c, nil
}

// repoPath maps an argument to a repository path: relative to the workspace
// when inside one, otherwise taken as a repository path.
func (c *ctx) repoPath(arg string) (string, error) {
	if c.ws != nil {
		if strings.HasPrefix(arg, "//") {
			return core.NormPath(arg[2:])
		}
		l, err := c.ws.Rel(arg)
		if err != nil {
			return "", err
		}
		return c.ws.RepoPath(l), nil
	}
	return core.NormPath(arg)
}

func (c *ctx) locals(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		l, err := c.ws.Rel(a)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func wsLocals(args []string, fn func(*ctx, []string) error) error {
	if len(args) == 0 {
		return errors.New("no paths given")
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	ls, err := c.locals(args)
	if err != nil {
		return err
	}
	return fn(c, ls)
}

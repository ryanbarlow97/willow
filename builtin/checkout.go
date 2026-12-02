package builtin

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/core"
)

func cmdCheckout(args []string, server string) error {
	fs := flag.NewFlagSet("checkout", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	include := fs.String("include", "", "comma separated sub-directories for a sparse checkout")
	pos := parse(fs, args)
	if len(pos) == 0 {
		return errors.New("usage: wlw checkout <repo-path> [dir]")
	}
	if err := atMost(2, pos, "wlw checkout [--rev <n>] [--include <dir>[,<dir>...]] <repo-path> [<directory>]"); err != nil {
		return err
	}
	root, err := core.NormPath(pos[0])
	if err != nil {
		return err
	}
	dir := filepath.Base(root)
	if root == "" {
		dir = "willow"
	}
	if len(pos) > 1 {
		dir = pos[1]
	}
	if _, err := os.Stat(filepath.Join(dir, ".willow")); err == nil {
		return fmt.Errorf("%s is already a workspace", dir)
	}
	creds := client.LoadCredentials()
	s := client.NormServer(server)
	if s == "" {
		s = creds.Default
	}
	if s == "" {
		return errors.New("no server: run 'wlw login <server>' first")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	abs, _ := filepath.Abs(dir)
	cfg := client.WSConfig{Server: s, Root: root}
	for _, inc := range strings.Split(*include, ",") {
		if inc = strings.TrimSpace(inc); inc != "" {
			n, err := core.NormPath(inc)
			if err != nil {
				return err
			}
			cfg.Include = append(cfg.Include, n)
		}
	}
	ws := &client.Workspace{Dir: abs, Cfg: cfg, Files: map[string]client.ManifestEntry{}, Conflicts: map[string]client.Conflict{}}
	if err := ws.Save(); err != nil {
		return err
	}
	ws, err = client.LoadWorkspace(abs)
	if err != nil {
		return err
	}
	res, err := ws.Update(*rev)
	if err != nil {
		ws.Close() // Windows cannot delete the lock file while it is open
		os.RemoveAll(filepath.Join(abs, ".willow"))
		return err
	}
	emit(res, func() {
		fmt.Printf("Checked out %s at r%d into %s (%d files)\n", "//"+root, res.Rev, dir, len(res.Added))
	})
	return nil
}

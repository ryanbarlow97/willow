package builtin

import (
	"encoding/base64"
	"errors"
	"flag"
	"os"
	"unicode/utf8"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdCat(args []string, server string) error {
	fs := flag.NewFlagSet("cat", flag.ContinueOnError)
	rev := fs.Int64("rev", 0, "revision")
	pos := parse(fs, args)
	if len(pos) != 1 {
		return errors.New("usage: wlw cat <path>")
	}
	c, err := open(server, false)
	if err != nil {
		return err
	}
	p, err := c.repoPath(pos[0])
	if err != nil {
		return err
	}
	var e store.Entry
	if err := c.remote.Get("/stat", client.Q("path", p, "rev", client.Rev(*rev)), &e); err != nil {
		return err
	}
	data, err := c.remote.Blob(c.cache, e.Blob)
	if err != nil {
		return err
	}
	if jsonOut {
		out := map[string]any{"path": e.Path, "rev": e.Rev, "blob": e.Blob, "size": e.Size}
		if utf8.Valid(data) {
			out["text"] = string(data)
		} else {
			out["base64"] = base64.StdEncoding.EncodeToString(data)
		}
		emit(out, nil)
		return nil
	}
	os.Stdout.Write(data)
	return nil
}

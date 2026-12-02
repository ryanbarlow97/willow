package builtin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/core"
	"github.com/ryanbarlow97/willow/store"
)

func cmdOutput(args []string, server string) error {
	if len(args) == 0 {
		return errors.New("usage: wlw output <record|list>")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		c, err := open(server, false)
		if err != nil {
			return err
		}
		p := ""
		if c.ws != nil {
			p = c.ws.Cfg.Root
		}
		if len(args) > 0 {
			if p, err = c.repoPath(args[0]); err != nil {
				return err
			}
		}
		var os_ []store.Output
		if err := c.remote.Get("/outputs", client.Q("path", p), &os_); err != nil {
			return err
		}
		emit(os_, func() {
			for _, o := range os_ {
				fmt.Printf("%-12s %-44s %s@r%d  %s\n", o.Status, o.Path, o.Program.Path, o.Program.Rev, o.StatusReason)
			}
		})
		return nil
	case "record":
		return cmdOutputRecord(args)
	}
	return fmt.Errorf("unknown output command %q", sub)
}

func cmdOutputRecord(args []string) error {
	fs := flag.NewFlagSet("output record", flag.ContinueOnError)
	program := fs.String("program", "", "program that produced the output")
	logf := fs.String("log", "", "log file of the run")
	as := fs.String("as", "", "repository path to record the output under (default: its workspace path)")
	var inputs, envs multi
	fs.Var(&inputs, "input", "name=file (repeatable)")
	fs.Var(&envs, "env", "KEY=VALUE environment detail (repeatable)")
	pos := parse(fs, args)
	if len(pos) != 1 || *program == "" {
		return errors.New("usage: wlw output record <file> --program <program> [--input name=file]...")
	}
	c, err := open("", true)
	if err != nil {
		return err
	}
	ws := c.ws
	ws.Close() // recording an output only reads the workspace
	outHash, err := hashFile(pos[0])
	if err != nil {
		return err
	}
	outPath := *as
	if outPath == "" {
		l, err := ws.Rel(pos[0])
		if err != nil {
			return err
		}
		outPath = ws.RepoPath(l)
	}
	// The program and its declared dependencies must be byte-identical to
	// committed content; the server re-checks every pin.
	pinOf := func(repo string) (store.Pin, error) {
		local, ok := ws.LocalPath(repo)
		m, tracked := ws.Files[local]
		if !ok || !tracked {
			return store.Pin{}, fmt.Errorf("%s is not checked out in this workspace", repo)
		}
		same, err := ws.Unchanged(local)
		if err != nil {
			return store.Pin{}, err
		}
		if !same {
			return store.Pin{}, fmt.Errorf("%s has uncommitted changes; commit before recording outputs", local)
		}
		return store.Pin{Path: repo, Rev: m.Rev, Blob: m.Blob}, nil
	}
	progRepo, err := c.repoPath(*program)
	if err != nil {
		return err
	}
	req := store.RecordOutputRequest{Path: outPath, Hash: outHash, Environment: map[string]string{
		"os": runtime.GOOS + "/" + runtime.GOARCH, "wlw_rev": client.Itoa(ws.Cfg.Rev),
	}}
	if req.Program, err = pinOf(progRepo); err != nil {
		return err
	}
	var prog store.Program
	if err := c.remote.Get("/program", client.Q("path", progRepo), &prog); err == nil {
		for _, d := range prog.Deps {
			pin, err := pinOf(d)
			if err != nil {
				return fmt.Errorf("dependency: %w", err)
			}
			req.Deps = append(req.Deps, pin)
		}
	}
	if host, err := os.Hostname(); err == nil {
		req.Environment["host"] = host
	}
	for _, e := range envs {
		k, v, _ := strings.Cut(e, "=")
		req.Environment[k] = v
	}
	for _, in := range inputs {
		name, file, ok := strings.Cut(in, "=")
		if !ok {
			return fmt.Errorf("--input must be name=file, got %q", in)
		}
		h, err := hashFile(file)
		if err != nil {
			return err
		}
		abs, _ := filepath.Abs(file)
		req.Inputs = append(req.Inputs, store.OutputInput{Name: name, Hash: h, Location: abs})
	}
	if *logf != "" {
		b, err := os.ReadFile(*logf)
		if err != nil {
			return err
		}
		h := core.HashBytes(b)
		if err := c.remote.Upload(c.cache, map[string][]byte{h: b}); err != nil {
			return err
		}
		req.LogBlob = h
	}
	var o store.Output
	if err := c.remote.Post("/outputs", req, &o); err != nil {
		return err
	}
	emit(o, func() { fmt.Printf("Recorded %s from %s@r%d: %s\n", o.Path, o.Program.Path, o.Program.Rev, o.Status) })
	return nil
}

// hashFile streams a file through SHA-256, so multi-gigabyte datasets are
// never loaded into memory.
func hashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

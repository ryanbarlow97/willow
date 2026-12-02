package builtin

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ryanbarlow97/willow/api"
	"github.com/ryanbarlow97/willow/client"
	"github.com/ryanbarlow97/willow/store"
)

func cmdQC(args []string, server string) error {
	if len(args) == 0 {
		return errors.New("usage: wlw qc <status|request|approve|reject|withdraw|comment|show|list|link|deps>")
	}
	sub, args := args[0], args[1:]
	c, err := open(server, false)
	if err != nil {
		return err
	}
	reviewID := func(pos []string) (string, error) {
		if len(pos) != 1 {
			return "", errors.New("a review id is required")
		}
		return strings.TrimPrefix(pos[0], "#"), nil
	}
	switch sub {
	case "status", "tracker":
		p := ""
		if c.ws != nil {
			p = c.ws.Cfg.Root
		}
		if len(args) > 0 {
			if p, err = c.repoPath(args[0]); err != nil {
				return err
			}
		}
		var rows []store.TrackerRow
		if err := c.remote.Get("/programs", client.Q("path", p), &rows); err != nil {
			return err
		}
		emit(rows, func() {
			fmt.Printf("%-44s %-12s %-6s %-9s %-10s %-10s %s\n", "PROGRAM", "STATE", "HEAD", "VALIDATED", "AUTHOR", "QC BY", "LOCK")
			for _, r := range rows {
				qcBy := r.Reviewer
				if qcBy == "" {
					qcBy = r.LastReviewer
				}
				v := "-"
				if r.ValidatedRev > 0 {
					v = fmt.Sprintf("r%d", r.ValidatedRev)
				}
				fmt.Printf("%-44s %-12s r%-5d %-9s %-10s %-10s %s\n", r.Path, r.State, r.HeadRev, v, r.LastAuthor, qcBy, r.LockOwner)
			}
		})
		return nil
	case "request":
		fs := flag.NewFlagSet("qc request", flag.ContinueOnError)
		reviewer := fs.String("reviewer", "", "independent QC reviewer (user name)")
		title := fs.String("title", "", "title")
		pos := parse(fs, args)
		if len(pos) != 1 || *reviewer == "" {
			return errors.New("usage: wlw qc request <program> --reviewer <user>")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		// Sign for the content in this working copy, if it is checked out and clean.
		expected := ""
		if c.ws != nil {
			if local, ok := c.ws.LocalPath(p); ok {
				if m, tracked := c.ws.Files[local]; tracked {
					same, err := c.ws.Unchanged(local)
					if err != nil {
						return err
					}
					if !same {
						return fmt.Errorf("%s has uncommitted changes; commit them before requesting QC", local)
					}
					expected = m.Blob
				}
			}
		}
		cred, err := signingCredentials(c.user, store.MeaningAuthor+" ("+p+")")
		if err != nil {
			return err
		}
		var rv store.Review
		if err := c.remote.Post("/reviews", api.QCRequest{Path: p, Reviewer: *reviewer, Title: *title, ExpectedBlob: expected, SigningCredentials: cred}, &rv); err != nil {
			return err
		}
		emit(rv, func() {
			fmt.Printf("Opened QC review #%d for %s at r%d, assigned to %s\n", rv.ID, rv.Path, rv.Rev, rv.Reviewer)
		})
		return nil
	case "approve", "reject", "withdraw", "comment":
		fs := flag.NewFlagSet("qc "+sub, flag.ContinueOnError)
		msg := fs.String("m", "", "comment or findings")
		line := fs.Int("line", 0, "line number (comment)")
		pos := parse(fs, args)
		id, err := reviewID(pos)
		if err != nil {
			return err
		}
		req := api.DecisionRequest{Comment: *msg, Line: *line}
		path := "/reviews/" + id + "/" + sub
		switch sub {
		case "approve":
			// Show exactly what the signature will cover, and bind to it.
			var as api.ApprovalScopeResponse
			if err := c.remote.Get("/reviews/"+id+"/approval-scope", nil, &as); err != nil {
				return err
			}
			if !jsonOut {
				fmt.Fprintf(os.Stderr, "You are signing review #%s, which covers:\n", id)
				fmt.Fprintf(os.Stderr, "  program     %s at r%d (%s)\n", as.Scope.Program.Path, as.Scope.Program.Rev, as.Scope.Program.Blob[:12])
				if as.Scope.QC != nil {
					fmt.Fprintf(os.Stderr, "  QC program  %s at r%d (%s)\n", as.Scope.QC.Path, as.Scope.QC.Rev, as.Scope.QC.Blob[:12])
				}
				for _, d := range as.Scope.Deps {
					fmt.Fprintf(os.Stderr, "  dependency  %s at r%d (%s)\n", d.Path, d.Rev, d.Blob[:12])
				}
			}
			req.ExpectedScopeHash = as.ScopeHash
			if req.SigningCredentials, err = signingCredentials(c.user, store.MeaningApproved+" (review #"+id+")"); err != nil {
				return err
			}
		case "comment":
			path = "/reviews/" + id + "/comments"
		}
		var rv store.Review
		if err := c.remote.Post(path, req, &rv); err != nil {
			return err
		}
		emit(rv, func() { fmt.Printf("Review #%d (%s) is %s\n", rv.ID, rv.Path, rv.State) })
		return nil
	case "show":
		id, err := reviewID(args)
		if err != nil {
			return err
		}
		var rv store.Review
		if err := c.remote.Get("/reviews/"+id, nil, &rv); err != nil {
			return err
		}
		var ds []store.FileDiff
		if err := c.remote.Get("/reviews/"+id+"/diff", nil, &ds); err != nil {
			return err
		}
		emit(map[string]any{"review": rv, "diffs": ds}, func() {
			fmt.Printf("#%d %s\n  program  %s at r%d (since r%d)\n  state    %s\n  by       %s, reviewer %s\n", rv.ID, rv.Title, rv.Path, rv.Rev, rv.SinceRev, rv.State, rv.Requester, rv.Reviewer)
			for _, s := range rv.Signatures {
				fmt.Printf("  signed   %s (%s) %s: %s\n", s.SignerName, s.Signer, s.SignedAt, s.Meaning)
			}
			for _, cm := range rv.Comments {
				fmt.Printf("  %s %s: %s\n", cm.CreatedAt[:16], cm.Author, cm.Body)
			}
			fmt.Println()
			for _, d := range ds {
				fmt.Print(d.Unified)
			}
		})
		return nil
	case "list":
		fs := flag.NewFlagSet("qc list", flag.ContinueOnError)
		mine := fs.Bool("mine", false, "reviews assigned to me")
		state := fs.String("state", "", "open, approved, changes_requested, superseded, withdrawn")
		if err := atMost(0, parse(fs, args), "wlw qc list [--mine] [--state <state>]"); err != nil {
			return err
		}
		q := client.Q("state", *state)
		if *mine {
			q.Set("reviewer", c.user)
		}
		if c.ws != nil {
			q.Set("path", c.ws.Cfg.Root)
		}
		var rs []store.Review
		if err := c.remote.Get("/reviews", q, &rs); err != nil {
			return err
		}
		emit(rs, func() {
			for _, r := range rs {
				fmt.Printf("#%-5d %-18s %-44s r%-5d %s -> %s\n", r.ID, r.State, r.Path, r.Rev, r.Requester, r.Reviewer)
			}
		})
		return nil
	case "link", "deps":
		fs := flag.NewFlagSet("qc "+sub, flag.ContinueOnError)
		qc := fs.String("qc", "", "QC program (empty string with --unlink)")
		unlink := fs.Bool("unlink", false, "remove the QC program link")
		clear := fs.Bool("clear", false, "remove all dependencies")
		pos := parse(fs, args)
		if len(pos) == 0 {
			return errors.New("a program path is required")
		}
		p, err := c.repoPath(pos[0])
		if err != nil {
			return err
		}
		req := api.LinksRequest{Path: p}
		if sub == "link" {
			q := ""
			if !*unlink {
				if *qc == "" {
					return errors.New("usage: wlw qc link <program> --qc <qc-program>")
				}
				if q, err = c.repoPath(*qc); err != nil {
					return err
				}
			}
			req.QCPath = &q
		} else {
			deps := []string{}
			if !*clear {
				for _, d := range pos[1:] {
					dp, err := c.repoPath(d)
					if err != nil {
						return err
					}
					deps = append(deps, dp)
				}
				if len(deps) == 0 {
					return errors.New("usage: wlw qc deps <program> <dependency>... (or --clear)")
				}
			}
			req.Deps = &deps
		}
		var prog store.Program
		if err := c.remote.Post("/program/links", req, &prog); err != nil {
			return err
		}
		emit(prog, func() {
			fmt.Printf("%s: state %s, QC program %q, dependencies %v\n", prog.Path, prog.State, prog.QCPath, prog.Deps)
		})
		return nil
	}
	return fmt.Errorf("unknown qc command %q", sub)
}

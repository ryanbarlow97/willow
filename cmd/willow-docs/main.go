// Command willow-docs builds or serves the Willow reference documentation
// on its own (every Willow server serves the same pages at /docs).
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/ryanbarlow97/willow/Documentation"
)

func main() {
	if len(os.Args) < 2 || (os.Args[1] != "build" && os.Args[1] != "serve") {
		fmt.Fprintln(os.Stderr, "usage: willow-docs build [--out site] [--base /path] | willow-docs serve [--addr :8081]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	out := fs.String("out", "site", "output directory for build")
	base := fs.String("base", "", "path the built site is published under, such as /willow")
	addr := fs.String("addr", ":8081", "listen address for serve")
	fs.Parse(os.Args[2:])
	site, err := docs.Load()
	if err != nil {
		log.Fatal(err)
	}
	if os.Args[1] == "build" {
		if err := site.BuildAt(*out, *base); err != nil {
			log.Fatal(err)
		}
		at := "rooted at " + *out
		if b := strings.Trim(*base, "/"); b != "" {
			at = "that serves " + *out + " at /" + b
		}
		fmt.Printf("Wrote %d pages to %s (open docs/index.html through a web server %s)\n", len(site.Pages())+1, *out, at)
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/docs/", site.Handler())
	mux.Handle("/", http.RedirectHandler("/docs/", http.StatusFound))
	log.Printf("Willow documentation on %s/docs/", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

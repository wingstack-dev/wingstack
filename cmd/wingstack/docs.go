package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/wingstack-dev/wingstack/internal/docs"
)

var docsCommands []command

func init() {
	docsCommands = []command{
		{"read", "Print one page", (*cli).docsRead},
	}
}

const docsUsage = `Read wingstack's documentation. The pages are compiled into the binary, so
they describe the build you are running.

Usage:
  wingstack docs                  list the pages
  wingstack docs read --slug <slug>
                                  print one page
  wingstack docs --web            serve the pages on 127.0.0.1 and print the URL

Flags:
  --web                  serve the pages over HTTP on 127.0.0.1 until interrupted
  -o, --output <format>  pretty, json or plain

Examples:
  wingstack docs
  wingstack docs read --slug running-evals
  wingstack docs read --slug file-contracts -o json
`

const docsReadUsage = `Print one documentation page as Markdown.

Usage:
  wingstack docs read --slug <slug>

The page prints as Markdown in every context; -o json prints it as one
{"slug","title","blurb","body"} record.

Flags:
  --slug <slug>          the page to print (see ` + "`wingstack docs`" + `)
  -o, --output <format>  pretty, json or plain

Examples:
  wingstack docs read --slug overview
`

// docsIndexFooter closes the pretty page listing.
const docsIndexFooter = "Read one with `wingstack docs read --slug <slug>`, or serve them all with `wingstack docs --web`.\n"

type docsIndexEntry struct {
	Kind  string `json:"kind"`
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Blurb string `json:"blurb"`
}

func (c *cli) docs(args []string) int {
	return c.route(args, docsCommands, "docs", c.docsIndex)
}

func (c *cli) docsIndex(args []string) int {
	var web bool
	rest, mode, code, ok := c.parse(args, flagSet{bools: map[string]*bool{"web": &web}}, func() string { return docsUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	if web {
		return c.serveDocs(mode)
	}
	pages := docs.Pages()
	switch mode {
	case modeJSON:
		for _, p := range pages {
			c.emit(docsIndexEntry{Kind: "page", Slug: p.Slug, Title: p.Title, Blurb: p.Blurb})
		}
	case modePlain:
		for _, p := range pages {
			fmt.Fprintln(c.stdout, p.Slug)
		}
	default:
		fmt.Fprint(c.stdout, "wingstack docs\n\n")
		for _, p := range pages {
			fmt.Fprintf(c.stdout, "  %-16s %s\n", p.Slug, p.Title)
			if p.Blurb != "" {
				fmt.Fprintf(c.stdout, "  %-16s %s\n", "", p.Blurb)
			}
			fmt.Fprintln(c.stdout)
		}
		fmt.Fprint(c.stdout, docsIndexFooter)
	}
	return 0
}

func (c *cli) docsRead(args []string) int {
	var slug string
	rest, _, code, ok := c.parse(args, flagSet{strings: map[string]*string{"slug": &slug}}, func() string { return docsReadUsage })
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	if slug == "" {
		return c.usageError(errors.New("--slug <slug> is required; run `wingstack docs` for the list"))
	}
	p, found := docs.Find(strings.ToLower(slug))
	if !found {
		return c.fail(fmt.Errorf("no doc page %q; run `wingstack docs` for the list", slug))
	}
	// A page is a document: it prints as Markdown unless JSON is asked for.
	if outputOf(args) == modeJSON {
		c.emit(pageRecord{Kind: "page", Page: p})
		return 0
	}
	fmt.Fprint(c.stdout, p.Body)
	return 0
}

// outputOf returns the output mode written in args, or "" when none was.
func outputOf(args []string) string {
	for i, a := range args {
		var v string
		switch {
		case a == "--":
			return ""
		case (a == "-o" || a == "--output") && i+1 < len(args):
			v = args[i+1]
		case strings.HasPrefix(a, "-o=") || strings.HasPrefix(a, "--output="):
			_, v, _ = strings.Cut(a, "=")
		default:
			continue
		}
		mode, _ := parseMode(v)
		return mode
	}
	return ""
}

// serveDocs binds an ephemeral loopback port and serves until interrupted.
// Loopback-only is the whole guard this surface needs.
// pageRecord is a page read as JSON, typed like the index's records.
type pageRecord struct {
	Kind string `json:"kind"`
	docs.Page
}

func (c *cli) serveDocs(mode string) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return c.fail(fmt.Errorf("listen: %w", err))
	}
	defer func() { _ = ln.Close() }()
	url := "http://" + ln.Addr().String()
	switch mode {
	case modeJSON:
		c.emit(map[string]string{"kind": "docs-web", "url": url})
	case modePlain:
		fmt.Fprintln(c.stdout, url)
	default:
		fmt.Fprintf(c.stdout, "wingstack docs: %s\n", url)
		fmt.Fprintln(c.stdout, "Press Ctrl-C to stop.")
	}

	srv := &http.Server{Handler: docs.Handler()}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
		_ = srv.Close()
		return 0
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return 0
		}
		return c.fail(err)
	}
}

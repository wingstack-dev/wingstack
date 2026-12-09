// Command wingstack tests whether agent instructions change what agents do.
//
// Point it at a suite of rules, cases and fixtures, then:
//
//	wingstack evals check --suite examples/evals
//	wingstack evals run --suite examples/evals --out /tmp/eval-1 --dry-run
//	wingstack docs
//
// Run `wingstack help` for every command.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	os.Exit(newCLI(os.Stdout, os.Stderr, stdoutIsTerminal()).run(os.Args[1:]))
}

// cli carries the process's streams, so tests drive the real command routes.
type cli struct {
	stdout, stderr io.Writer
	tty            bool
	// claude overrides the claude executable for tests; empty means PATH.
	claude string
}

func newCLI(stdout, stderr io.Writer, tty bool) *cli {
	return &cli{stdout: stdout, stderr: stderr, tty: tty}
}

func stdoutIsTerminal() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// command is one verb. The tables below are the dispatch: the honesty test
// reads them, so help and docs cannot name a verb the binary refuses.
type command struct {
	name    string
	summary string
	run     func(c *cli, args []string) int
}

// topCommands is filled in init because help and run refer back to it.
var topCommands []command

func init() {
	topCommands = []command{
		{"evals", "Check, run and regrade agent-instruction evals", (*cli).evals},
		{"docs", "Read the documentation built into this binary", (*cli).docs},
		{"info", "Explain what wingstack is and what to run next", (*cli).info},
		{"version", "Print this build's version and commit", (*cli).version},
		{"help", "Show this help", (*cli).help},
	}
}

func findCommand(table []command, name string) (command, bool) {
	for _, c := range table {
		if c.name == strings.ToLower(name) {
			return c, true
		}
	}
	return command{}, false
}

func (c *cli) run(args []string) int {
	if len(args) > 0 && (args[0] == "-v" || args[0] == "--version") {
		return c.version(args[1:])
	}
	return c.route(args, topCommands, "", c.help)
}

// route dispatches args to a verb in table. Output flags written before the
// verb travel with it, so `evals -o=json check` reads like `evals check
// -o=json`. With no verb, local handles the arguments.
func (c *cli) route(args []string, table []command, group string, local func([]string) int) int {
	mode, rest, err := splitLeadingOutput(args)
	if err != nil {
		return c.usageError(err)
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return local(args)
	}
	cmd, ok := findCommand(table, rest[0])
	if !ok {
		if group == "" {
			return c.usageError(fmt.Errorf("unknown command %q; run `wingstack help` for the list", rest[0]))
		}
		return c.usageError(fmt.Errorf("unknown %s command %q; run `wingstack %s --help`", group, rest[0], group))
	}
	return cmd.run(c, append(append([]string{}, mode...), rest[1:]...))
}

// splitLeadingOutput separates the output flags written before a verb and
// validates them. It stops at the first other word or flag.
func splitLeadingOutput(args []string) (mode, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var v string
		switch {
		case a == "-o" || a == "--output":
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag %s needs a value; valid formats: pretty, json, plain", a)
			}
			v = args[i+1]
			mode = append(mode, a, v)
			i++
		case strings.HasPrefix(a, "-o=") || strings.HasPrefix(a, "--output="):
			_, v, _ = strings.Cut(a, "=")
			mode = append(mode, a)
		default:
			return mode, args[i:], nil
		}
		if _, err := parseMode(v); err != nil {
			return nil, nil, err
		}
	}
	return mode, nil, nil
}

func (c *cli) usageError(err error) int {
	fmt.Fprintf(c.stderr, "wingstack: %v\n", err)
	return 2
}

func (c *cli) fail(err error) int {
	fmt.Fprintf(c.stderr, "wingstack: %v\n", err)
	return 1
}

// mode resolves the output mode: an explicit flag wins, then pretty on a
// terminal and JSON on a pipe.
func (c *cli) mode(flag string) string {
	if flag != "" {
		return flag
	}
	if c.tty {
		return modePretty
	}
	return modeJSON
}

// emit writes one compact JSON record per line.
func (c *cli) emit(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(c.stderr, "wingstack: encode output: %v\n", err)
		return
	}
	fmt.Fprintf(c.stdout, "%s\n", b)
}

// text prints prose in the selected mode: as-is for pretty and plain, as a
// typed record for JSON.
func (c *cli) text(kind, mode, body string) {
	if mode == modeJSON {
		c.emit(map[string]string{"kind": kind, "text": body})
		return
	}
	fmt.Fprint(c.stdout, body)
}

// parse runs extractFlags with -o/--output and -h/--help added, then handles
// help itself. ok is false when the caller should return code.
func (c *cli) parse(args []string, fs flagSet, usage func() string) (rest []string, mode string, code int, ok bool) {
	var out string
	var help bool
	if fs.strings == nil {
		fs.strings = map[string]*string{}
	}
	if fs.bools == nil {
		fs.bools = map[string]*bool{}
	}
	fs.strings["o"], fs.strings["output"] = &out, &out
	fs.bools["h"], fs.bools["help"] = &help, &help
	rest, err := extractFlags(args, fs)
	if err != nil {
		return nil, "", c.usageError(err), false
	}
	mode = c.mode(out)
	if help {
		c.text("help", mode, usage())
		return nil, mode, 0, false
	}
	return rest, mode, 0, true
}

// noArgs refuses stray positional words: new inputs use named flags.
func (c *cli) noArgs(rest []string) (int, bool) {
	if len(rest) > 0 {
		return c.usageError(fmt.Errorf("unexpected argument %q; inputs are named flags, see --help", rest[0])), false
	}
	return 0, true
}

func (c *cli) help(args []string) int {
	mode, rest, err := splitLeadingOutput(args)
	if err != nil {
		return c.usageError(err)
	}
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		// `wingstack help evals run` reads as `wingstack evals run --help`.
		return c.run(append(append(append([]string{}, rest...), mode...), "--help"))
	}
	rest, out, code, ok := c.parse(args, flagSet{}, topUsage)
	if !ok {
		return code
	}
	if code, ok := c.noArgs(rest); !ok {
		return code
	}
	c.text("help", out, topUsage())
	return 0
}

func topUsage() string {
	var b strings.Builder
	b.WriteString(`Test whether agent instructions change what agents do.

Usage:
  wingstack <command> [flags]

Commands:
`)
	for _, cmd := range topCommands {
		fmt.Fprintf(&b, "  %-9s %s\n", cmd.name, cmd.summary)
	}
	b.WriteString(`
Flags:
  -o, --output <format>  pretty, json or plain (default: pretty on a terminal, json on a pipe)
  -h, --help             show help for any command

Examples:
  wingstack evals check --suite examples/evals
  wingstack evals run --suite examples/evals --out /tmp/eval-1 --dry-run
  wingstack docs read --slug running-evals
`)
	return b.String()
}

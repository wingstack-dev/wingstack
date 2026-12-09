package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wingstack-dev/wingstack/internal/docs"
)

var invocation = regexp.MustCompile(`\bwingstack ([a-z][a-z-]*)(?: ([a-z][a-z-]*))?`)

var subTables = map[string]*[]command{"evals": &evalsCommands, "docs": &docsCommands}

// undispatched returns the invocations in text that name a verb the binary
// does not dispatch.
func undispatched(text string) []string {
	var bad []string
	for _, m := range invocation.FindAllStringSubmatch(text, -1) {
		top, sub := m[1], m[2]
		if _, ok := findCommand(topCommands, top); !ok {
			bad = append(bad, m[0])
			continue
		}
		if sub == "" {
			continue
		}
		switch table, ok := subTables[top]; {
		case top == "help":
			if _, ok := findCommand(topCommands, sub); !ok {
				bad = append(bad, m[0])
			}
		case ok:
			if _, ok := findCommand(*table, sub); !ok {
				bad = append(bad, m[0])
			}
		}
	}
	return bad
}

var fence = regexp.MustCompile("(?s)```.*?```")

var inlineCode = regexp.MustCompile("`[^`\n]+`")

// codeText keeps only code spans and fenced blocks: where a page presents
// something as runnable. Prose like "the wingstack binary" is a noun.
func codeText(md string) string {
	var b strings.Builder
	for _, f := range fence.FindAllString(md, -1) {
		b.WriteString(f + "\n")
	}
	for _, s := range inlineCode.FindAllString(fence.ReplaceAllString(md, ""), -1) {
		b.WriteString(s + "\n")
	}
	return b.String()
}

// invocationLines keeps the lines of help or a package comment that open
// with the tool name, which is how an invocation reads without code spans.
func invocationLines(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "wingstack ") {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func TestDocPagesNameOnlyDispatchedCommands(t *testing.T) {
	for _, p := range docs.Pages() {
		if bad := undispatched(codeText(p.Body)); len(bad) > 0 {
			t.Errorf("docs page %q names commands the binary does not dispatch: %v", p.Slug, bad)
		}
	}
}

func TestReadmeNamesOnlyDispatchedCommands(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	code := codeText(string(b))
	if !invocation.MatchString(code) {
		t.Fatal("the README names no invocations, so this check reads nothing")
	}
	if bad := undispatched(code); len(bad) > 0 {
		t.Errorf("README names commands the binary does not dispatch: %v", bad)
	}
}

func TestPrintedHelpNamesOnlyDispatchedCommands(t *testing.T) {
	for _, route := range helpRoutes {
		text := runCLI(true, route...).stdout
		if bad := undispatched(invocationLines(text)); len(bad) > 0 {
			t.Errorf("help for %q names commands the binary does not dispatch: %v", strings.Join(route, " "), bad)
		}
	}
}

func TestPackageCommentNamesOnlyDispatchedCommands(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.ParseComments|parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	lines := invocationLines(f.Doc.Text())
	if lines == "" {
		t.Fatal("the package comment names no invocations, so this check reads nothing")
	}
	if bad := undispatched(lines); len(bad) > 0 {
		t.Errorf("the package comment names commands the binary does not dispatch: %v", bad)
	}
}

func TestEveryDispatchedVerbIsListedInItsHelp(t *testing.T) {
	top := runCLI(true, "help").stdout
	for _, c := range topCommands {
		if !strings.Contains(top, "\n  "+c.name+" ") {
			t.Errorf("top-level help does not list %q", c.name)
		}
	}
	for parent, table := range subTables {
		text := runCLI(true, parent, "--help").stdout
		for _, c := range *table {
			if !strings.Contains(text, "  "+c.name+" ") && !strings.Contains(text, "wingstack "+parent+" "+c.name) {
				t.Errorf("help for %s does not list %q", parent, c.name)
			}
		}
	}
}

func TestHonestyCheckReadsInvocationsAndIgnoresProse(t *testing.T) {
	cases := []struct {
		md   string
		want int
	}{
		{"```\nwingstack evals launch\n```", 1},
		{"Run `wingstack deploy` first.", 1},
		{"Run `wingstack help frobnicate`.", 1},
		{"the wingstack evals launch story", 0},
		{"`wingstack evals run --dry-run` and `wingstack docs read --slug x`", 0},
	}
	for _, tc := range cases {
		if got := undispatched(codeText(tc.md)); len(got) != tc.want {
			t.Errorf("%q: got %v, want %d", tc.md, got, tc.want)
		}
	}
}

// private is what must never reach a published surface. The host pattern
// needs the host to start its token, so a file name such as .env.local reads
// as a file name.
var private = []struct {
	name string
	pat  *regexp.Regexp
}{
	{"a ticket identifier", regexp.MustCompile(`\b[A-Z]{2,}-\d+\b`)},
	{"an absolute home path", regexp.MustCompile(`/(Users|home)/[a-z]|~/[a-z]`)},
	{"a tailnet or LAN host", regexp.MustCompile("(^|[\\s\"'`(])[\\w-]+\\.(ts\\.net|local)\\b")},
	{"a bearer token or key", regexp.MustCompile(`(?i)\b(api[_-]?key|secret[_-]?key|bearer|password)\s*[:=]\s*\S`)},
}

func scrub(t *testing.T, where, text string) {
	t.Helper()
	for _, rule := range private {
		if m := rule.pat.FindString(text); m != "" {
			t.Errorf("%s contains %s (%q); it is published, so it cannot ship", where, rule.name, m)
		}
	}
}

func TestPublishedTextCarriesNothingPrivate(t *testing.T) {
	for _, p := range docs.Pages() {
		scrub(t, "docs page "+p.Slug, p.Body)
	}
	for _, route := range helpRoutes {
		scrub(t, "help for "+strings.Join(route, " "), runCLI(true, route...).stdout)
	}
	scrub(t, "info --for-agent", runCLI(true, "info", "--for-agent").stdout)
	for _, path := range []string{"../../README.md", "../../AGENTS.md", "../../CHANGELOG.md", "../../DELIVERY.md"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		scrub(t, path, string(b))
	}
	walked := 0
	err := walkFiles("../../examples", func(path string, body []byte) {
		walked++
		scrub(t, path, string(body))
	})
	if err != nil || walked == 0 {
		t.Fatalf("read %d example files: %v", walked, err)
	}
}

func TestScrubCatchesEachPrivatePattern(t *testing.T) {
	for _, sample := range []string{"see ABC-12", "/Users/someone/x", "~/notes/x", "host.ts.net", "api_key: abc"} {
		hit := false
		for _, rule := range private {
			hit = hit || rule.pat.MatchString(sample)
		}
		if !hit {
			t.Errorf("no rule catches %q", sample)
		}
	}
}

func walkFiles(root string, fn func(path string, body []byte)) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fn(p, b)
		return nil
	})
}

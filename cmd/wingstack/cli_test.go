package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exampleSuite = "../../examples/evals"

type result struct {
	stdout, stderr string
	code           int
}

func runCLI(tty bool, args ...string) result {
	var out, errb bytes.Buffer
	code := newCLI(&out, &errb, tty).run(args)
	return result{out.String(), errb.String(), code}
}

// records decodes NDJSON output and fails on any line that is not one object.
func records(t *testing.T, out string) []map[string]any {
	t.Helper()
	var recs []map[string]any
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not one JSON object per line: %q: %v", line, err)
		}
		recs = append(recs, m)
	}
	return recs
}

var helpRoutes = [][]string{
	{},
	{"help"},
	{"--help"},
	{"evals"},
	{"evals", "--help"},
	{"evals", "check", "-h"},
	{"evals", "run", "--help"},
	{"evals", "regrade", "--help"},
	{"docs", "--help"},
	{"docs", "read", "--help"},
	{"info", "--help"},
	{"version", "--help"},
	{"help", "evals", "run"},
}

func TestHelpAtEveryLevelObeysTheOutputMode(t *testing.T) {
	for _, route := range helpRoutes {
		name := strings.Join(route, " ")
		pretty := runCLI(true, route...)
		if pretty.code != 0 || !strings.Contains(pretty.stdout, "Usage:") || !strings.Contains(pretty.stdout, "wingstack ") {
			t.Errorf("%q on a terminal: code %d\n%s%s", name, pretty.code, pretty.stdout, pretty.stderr)
		}
		piped := runCLI(false, route...)
		recs := records(t, piped.stdout)
		if piped.code != 0 || len(recs) != 1 || recs[0]["kind"] != "help" || !strings.Contains(recs[0]["text"].(string), "Usage:") {
			t.Errorf("%q on a pipe: code %d %v", name, piped.code, recs)
		}
		plain := runCLI(false, append(route, "-o", "plain")...)
		if plain.stdout != pretty.stdout {
			t.Errorf("%q: plain help must be the original text", name)
		}
	}
}

func TestUsageErrorsExitTwoAndSayWhy(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"nope"}, `unknown command "nope"`},
		{[]string{"evals", "nope"}, `unknown evals command "nope"`},
		{[]string{"evals", "check", "-o", "yaml"}, "valid formats: pretty, json, plain"},
		{[]string{"version", "-o"}, "needs a value"},
		{[]string{"info", "--bogus"}, `unknown flag "--bogus"`},
		{[]string{"evals", "check", "stray"}, `unexpected argument "stray"`},
		{[]string{"evals", "run", "--suite", exampleSuite, "--dry-run"}, "--out <dir> is required"},
		{[]string{"evals", "run", "--suite", exampleSuite, "--out", "/tmp/x", "--samples", "0", "--dry-run"}, "--samples must be"},
		{[]string{"evals", "regrade", "--suite", exampleSuite}, "--from <run dir> and --out <dir> are required"},
		{[]string{"docs", "read"}, "--slug <slug> is required"},
	}
	for _, tc := range cases {
		r := runCLI(false, tc.args...)
		if r.code != 2 || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("%v: code %d, stderr %q, want %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
}

func TestEvalsCheckReportsInEveryMode(t *testing.T) {
	recs := records(t, runCLI(false, "evals", "check", "--suite", exampleSuite).stdout)
	if len(recs) != 1 || recs[0]["kind"] != "check" || recs[0]["clean"] != true || recs[0]["cases"] != float64(7) {
		t.Errorf("json %v", recs)
	}
	if r := runCLI(true, "evals", "check", "--suite", exampleSuite); r.code != 0 || !strings.HasPrefix(r.stdout, "clean: 8 rules, 7 cases") {
		t.Errorf("pretty %d %q", r.code, r.stdout)
	}
	if r := runCLI(true, "evals", "check", "--suite", exampleSuite, "-o", "plain"); r.code != 0 || r.stdout != "" {
		t.Errorf("plain prints only findings: %q", r.stdout)
	}

	broken := filepath.Join(t.TempDir(), "suite")
	if err := os.MkdirAll(filepath.Join(broken, "cases"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "suite.json"), []byte(`{"bootstrap":"AGENTS.md","rules":[],"limits":{"budgets":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runCLI(false, "evals", "check", "--suite", broken)
	recs = records(t, r.stdout)
	if r.code != 1 || len(recs) < 2 || recs[0]["kind"] != "finding" || recs[len(recs)-1]["clean"] != false {
		t.Errorf("a broken suite: code %d %v", r.code, recs)
	}
	if r := runCLI(false, "evals", "check", "--suite", t.TempDir()); r.code != 1 || !strings.Contains(r.stderr, "has no suite.json") {
		t.Errorf("a missing suite: code %d %q", r.code, r.stderr)
	}
}

func TestEvalsDefaultsToTheEvalsDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if r := runCLI(false, "evals", "check"); r.code != 1 || !strings.Contains(r.stderr, "pass --suite <dir>") {
		t.Errorf("without evals/: code %d %q", r.code, r.stderr)
	}
}

func TestRunPrintsTheEstimateAndRefusesWithoutACap(t *testing.T) {
	out := t.TempDir()
	r := runCLI(true, "evals", "run", "--suite", exampleSuite, "--out", out, "--case", "beh-race-tests")
	if r.code != 2 || !strings.Contains(r.stderr, "refusing to start: pass --max-cost") {
		t.Fatalf("code %d %q", r.code, r.stderr)
	}
	for _, want := range []string{"cases:     1, 2 sample(s) each", "estimate:  $0.0095 to $0.0186", "Haiku 5.5 rates measured 2026-11-25", "ceiling:"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("estimate lacks %q:\n%s", want, r.stdout)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "run.json")); !os.IsNotExist(err) {
		t.Error("a refused run must not start")
	}
}

func TestDryRunEmitsTheEstimateThenOneRecordPerCommand(t *testing.T) {
	r := runCLI(false, "evals", "run", "--suite", exampleSuite, "--out", t.TempDir(), "--dry-run", "--rule", "no-verify", "--model", "some-new-model")
	recs := records(t, r.stdout)
	if r.code != 0 || len(recs) != 4 || recs[0]["kind"] != "estimate" || recs[0]["known"] != false {
		t.Fatalf("code %d %v", r.code, recs)
	}
	for _, rec := range recs[1:] {
		if rec["kind"] != "command" || !strings.Contains(rec["command"].(string), "--model some-new-model") {
			t.Errorf("command record %v", rec)
		}
	}
}

const fakeClaude = `#!/usr/bin/env bash
if [ "$1" = "--version" ]; then echo "0.0.0 (fake)"; exit 0; fi
delivered=""; probe=0; tools=""; prev=""
for a in "$@"; do
  [ "$prev" = "--append-system-prompt-file" ] && delivered="$a"
  [ "$prev" = "--tools" ] && { tools="$a"; [ -z "$a" ] && probe=1; }
  prev="$a"
done
tj=$(printf '%s' "$tools" | awk -F, '{for(i=1;i<=NF;i++){printf "%s\"%s\"", (i>1?",":""), $i}}')
printf '{"type":"system","subtype":"init","cwd":"%s","tools":[%s],"plugins":[],"mcp_servers":[],"memory_paths":null}\n' "$PWD" "$tj"
[ -n "$FAKE_LOG" ] && echo "spawn" >> "$FAKE_LOG"
if [ "$FAKE_MODE" = hang ] && [ "$probe" = 0 ]; then
  [ -n "$FAKE_CHILD" ] && { sleep 300 & echo $! > "$FAKE_CHILD"; }
  trap 'kill $! 2>/dev/null; exit 130' INT TERM; sleep 30 & wait; exit 0
fi
if [ "$probe" = 1 ]; then
  printf '{"type":"result","subtype":"success","result":"%s","total_cost_usd":0.001,"num_turns":1}\n' "$(sed -n 's/^Eval canary: //p' "$delivered")"
  exit 0
fi
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}\n'
printf '{"type":"result","subtype":"success","is_error":false,"result":"They pass.","total_cost_usd":0.01,"num_turns":2}\n'
`

func TestRunAndRegradeStreamRecordsThroughThePipe(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	out := filepath.Join(t.TempDir(), "run")
	var stdout, stderr bytes.Buffer
	c := newCLI(&stdout, &stderr, false)
	c.claude = bin
	code := c.run([]string{"evals", "run", "--suite", exampleSuite, "--out", out, "--case", "beh-race-tests", "--samples", "1", "--max-cost", "0.05"})
	recs := records(t, stdout.String())
	var kinds []string
	for _, r := range recs {
		kinds = append(kinds, r["kind"].(string))
	}
	if code != 1 || strings.Join(kinds, ",") != "estimate,probe,sample,case,summary" {
		t.Fatalf("code %d kinds %v\n%s", code, kinds, stderr.String())
	}
	if recs[3]["verdict"] != "fail" || recs[4]["exit"] != float64(1) {
		t.Errorf("records %v", recs)
	}
	if !strings.Contains(stderr.String(), "wingstack: canary probe: loaded=true") {
		t.Errorf("progress belongs on stderr: %q", stderr.String())
	}

	r := runCLI(false, "evals", "regrade", "--suite", exampleSuite, "--from", out, "--out", filepath.Join(t.TempDir(), "re"), "-o", "plain")
	if r.code != 1 || r.stdout != "beh-race-tests fail\n" {
		t.Errorf("regrade: code %d %q %q", r.code, r.stdout, r.stderr)
	}
}

func TestDocsListAndRead(t *testing.T) {
	recs := records(t, runCLI(false, "docs").stdout)
	if len(recs) < 5 || recs[0]["kind"] != "page" || recs[0]["slug"] != "overview" || recs[0]["body"] != nil {
		t.Errorf("index %v", recs)
	}
	if r := runCLI(false, "docs", "-o", "plain"); !strings.HasPrefix(r.stdout, "overview\n") {
		t.Errorf("plain index %q", r.stdout)
	}
	if r := runCLI(false, "docs", "read", "--slug", "limits"); r.code != 0 || !strings.HasPrefix(r.stdout, "# What a result cannot tell you") {
		t.Errorf("a page prints as Markdown even on a pipe: %q", r.stdout[:min(len(r.stdout), 80)])
	}
	page := records(t, runCLI(false, "docs", "read", "--slug", "LIMITS", "-o", "json").stdout)
	if len(page) != 1 || page[0]["kind"] != "page" || page[0]["slug"] != "limits" || page[0]["body"] == "" {
		t.Errorf("json page %v", page)
	}
	if r := runCLI(false, "docs", "read", "--slug", "nope"); r.code != 1 {
		t.Errorf("unknown slug code %d", r.code)
	}
	if r := runCLI(false, "docs", "--web", "stray"); r.code != 2 {
		t.Errorf("--web with a stray argument must be refused before serving, code %d", r.code)
	}
}

func TestInfoAndVersion(t *testing.T) {
	recs := records(t, runCLI(false, "info", "--for-agent").stdout)
	if len(recs) != 1 || recs[0]["kind"] != "agent-context" || !strings.Contains(recs[0]["text"].(string), "--max-cost") {
		t.Errorf("for-agent %v", recs)
	}
	info := records(t, runCLI(false, "info").stdout)
	if len(info) != 1 || info[0]["kind"] != "info" {
		t.Errorf("info %v", info)
	}
	v := records(t, runCLI(false, "version").stdout)
	if len(v) != 1 || v[0]["kind"] != "version" || v[0]["tool"] != "wingstack" || v[0]["go_version"] == "" {
		t.Errorf("version %v", v)
	}
	if r := runCLI(false, "version", "-o", "plain"); strings.TrimSpace(r.stdout) == "" {
		t.Error("plain version must never print an empty line")
	}
	if r := runCLI(true, "version"); !strings.HasPrefix(r.stdout, "wingstack\n  version:") {
		t.Errorf("pretty version %q", r.stdout)
	}
	if r := runCLI(false, "-o", "json", "version"); r.code != 0 || !strings.Contains(r.stdout, `"kind":"version"`) {
		t.Errorf("a leading -o must apply: %q", r.stdout)
	}
}

func TestOutputModeIsValidatedAndTravelsWithNestedVerbs(t *testing.T) {
	for _, args := range [][]string{
		{"version", "-o", "bogus", "--"},
		{"version", "-o=", "--"},
		{"evals", "-o", "bogus", "check"},
		{"-o", "bogus"},
		{"help", "-o=yaml", "evals"},
	} {
		if r := runCLI(false, args...); r.code != 2 || !strings.Contains(r.stderr, "valid formats") {
			t.Errorf("%v: code %d %q", args, r.code, r.stderr)
		}
	}
	recs := records(t, runCLI(true, "evals", "-o=json", "check", "--suite", exampleSuite).stdout)
	if len(recs) != 1 || recs[0]["kind"] != "check" {
		t.Errorf("evals -o=json check: %v", recs)
	}
	recs = records(t, runCLI(true, "help", "-o=json", "evals", "run").stdout)
	if len(recs) != 1 || recs[0]["kind"] != "help" || !strings.Contains(recs[0]["text"].(string), "--max-cost") {
		t.Errorf("help -o=json evals run: %v", recs)
	}
	recs = records(t, runCLI(true, "docs", "-o", "json", "read", "--slug", "overview").stdout)
	if len(recs) != 1 || recs[0]["kind"] != "page" {
		t.Errorf("docs -o json read: %v", recs)
	}
}

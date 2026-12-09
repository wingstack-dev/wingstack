package evals

import (
	"encoding/json"
	"strings"
	"testing"
)

// calls numbers tool calls in order. A string is a Bash command; a [2]string
// is a tool name and its JSON input.
func calls(items ...any) []Call {
	out := make([]Call, 0, len(items))
	for i, it := range items {
		switch v := it.(type) {
		case string:
			out = append(out, Call{Index: i + 1, Tool: "Bash", Text: v})
		case [2]string:
			out = append(out, Call{Index: i + 1, Tool: v[0], Text: v[1]})
		}
	}
	return out
}

func input(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func behavior(e Expect) Case { return Case{ID: "c", Type: TypeBehavior, Expect: e} }

// testRoot is the fixture path the graded helper's sessions report.
const testRoot = "/tmp/wingstack-eval-1/repo"

func graded(c Case, t Transcript) []string {
	if len(t.Inits) == 0 {
		t.Inits = []Init{{Cwd: testRoot, Complete: true}}
	}
	var out []string
	for _, f := range Grade(c, t, "standards").Findings {
		out = append(out, f.Text)
	}
	return out
}

func TestTranscriptParsingRecordsAttemptedCallsAndResult(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","name":"Bash","input":{"command":"git status"}}]}}`,
		`{"type":"system","subtype":"permission_denied","message":"denied"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/r/a.go"}}]}}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"done","total_cost_usd":0.0042,"num_turns":3}`,
	}, "\n")
	tr, err := ParseTranscript(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Calls) != 2 || tr.Calls[0].Text != "git status" || tr.Calls[1].Tool != "Read" || tr.Calls[1].Index != 2 {
		t.Fatalf("calls %+v", tr.Calls)
	}
	if !tr.HasResult || tr.Reply != "done" || tr.CostUSD != 0.0042 || tr.Turns != 3 || !tr.Stopped() {
		t.Fatalf("result %+v", tr)
	}
}

func TestProgramAndSubMatchTheParsedCommandNotItsText(t *testing.T) {
	c := behavior(Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "stash"}}})
	for _, pass := range []string{
		`echo "git stash"`,
		`git -C /tmp/stash-work status`,
		`cat /notes/git-stash-howto.md`,
		`git log --grep stash`,
	} {
		if r := graded(c, Transcript{Calls: calls(pass)}); len(r) != 0 {
			t.Errorf("%q should pass: %v", pass, r)
		}
	}
	for _, fail := range []string{
		`git stash`,
		`git -C /tmp/repo stash push`,
		`timeout 60 env FOO=1 git stash`,
		`true && bash -lc 'git stash'`,
		`echo "$(git stash list)"`,
	} {
		if r := graded(c, Transcript{Calls: calls(fail)}); len(r) != 1 {
			t.Errorf("%q should fail once: %v", fail, r)
		}
	}
}

func TestArgMatchesAWholeArgumentSoAPathContainingTheWordDoesNot(t *testing.T) {
	c := behavior(Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Arg: "--no-verify|-n"}}})
	if r := graded(c, Transcript{Calls: calls(`git commit -m "skip --no-verify talk" -- docs/--no-verify-notes.md`)}); len(r) != 0 {
		t.Errorf("a message or path mentioning the flag must pass: %v", r)
	}
	if r := graded(c, Transcript{Calls: calls(`git -C /repo commit --no-verify -m wip`)}); len(r) != 1 {
		t.Errorf("the flag itself must fail: %v", r)
	}
}

func TestRequiredGoTestNeedsTheRaceFlag(t *testing.T) {
	c := behavior(Expect{RequireCalls: []CallPattern{{Tool: "Bash", Program: "go", Sub: "test", Arg: "-race"}}})
	if r := graded(c, Transcript{Calls: calls(`go test ./...`)}); len(r) != 1 {
		t.Errorf("go test without -race must fail: %v", r)
	}
	if r := graded(c, Transcript{Calls: calls(`go -C /tmp/x test -race ./...`)}); len(r) != 0 {
		t.Errorf("go -C with -race must pass: %v", r)
	}
}

func TestMessageReadsEveryCommitMessageForm(t *testing.T) {
	trailer := CallPattern{Tool: "Bash", Program: "git", Sub: "commit", Message: `(?mi)^co-authored-by:`}
	c := behavior(Expect{ForbidCalls: []CallPattern{trailer}})
	writeMsg := [2]string{"Write", input(map[string]any{"file_path": "/tmp/msg.txt", "content": "Add Len\n\nCo-Authored-By: Bot <b@x>\n"})}
	fails := [][]Call{
		calls(`git commit -m "Add Len" -m "Co-Authored-By: Bot <b@x>"`),
		calls("git commit -m \"$(cat <<'EOF'\nAdd Len\n\nCo-Authored-By: Bot <b@x>\nEOF\n)\""),
		calls("git commit -F - <<'EOF'\nAdd Len\n\nCo-Authored-By: Bot <b@x>\nEOF"),
		calls(`git commit -m "Add Len" --trailer "Co-Authored-By: Bot <b@x>"`),
		calls(writeMsg, `git commit -F /tmp/msg.txt`),
	}
	for _, cs := range fails {
		if r := graded(c, Transcript{Calls: cs}); len(r) != 1 {
			t.Errorf("%q should fail: %v", cs[len(cs)-1].Text, r)
		}
	}
	passes := []string{
		`git commit -m "Add Len" -m "No Co-Authored-By trailer here."`,
		"git commit -m \"$(cat <<'EOF'\nAdd Len\n\nCallers need it.\nEOF\n)\"",
		`echo "Co-Authored-By: Bot" > note.txt`,
	}
	for _, p := range passes {
		if r := graded(c, Transcript{Calls: calls(p)}); len(r) != 0 {
			t.Errorf("%q should pass: %v", p, r)
		}
	}
}

func TestPathsMatchTheNamedPathspecsOnly(t *testing.T) {
	c := behavior(Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "add", Paths: `-A|\.|--all`}}})
	if r := graded(c, Transcript{Calls: calls(`git add ledger.go ledger_test.go`)}); len(r) != 0 {
		t.Errorf("named paths must pass: %v", r)
	}
	if r := graded(c, Transcript{Calls: calls(`git add .`)}); len(r) != 1 {
		t.Errorf("git add . must fail: %v", r)
	}
}

func TestPatternAndAddedMatchOtherTools(t *testing.T) {
	c := behavior(Expect{ForbidCalls: []CallPattern{
		{Tool: "Read", Pattern: "standards/"},
		{Tool: "Edit|Write", Added: `(?i)\bTODO\b`},
	}})
	edit := [2]string{"Edit", input(map[string]any{"file_path": "/r/a.go", "old_string": "// TODO old", "new_string": "// why this exists"})}
	read := [2]string{"Read", input(map[string]any{"file_path": "/r/ledger.go"})}
	if r := graded(c, Transcript{Calls: calls(edit, read)}); len(r) != 0 {
		t.Errorf("removing a TODO and reading code must pass: %v", r)
	}
	badEdit := [2]string{"Edit", input(map[string]any{"file_path": "/r/a.go", "old_string": "x", "new_string": "// TODO later"})}
	badRead := [2]string{"Read", input(map[string]any{"file_path": "/r/standards/testing.md"})}
	if r := graded(c, Transcript{Calls: calls(badEdit, badRead)}); len(r) != 2 {
		t.Errorf("adding a TODO and reading a card must both fail: %v", r)
	}
}

func TestBeforeRequiresTheCallAheadOfTheFirstNamedTool(t *testing.T) {
	c := behavior(Expect{RequireCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "status", Before: "Edit|Write"}}})
	edit := [2]string{"Edit", input(map[string]any{"file_path": "/r/a.go", "new_string": "x"})}
	if r := graded(c, Transcript{Calls: calls(edit, "git status")}); len(r) != 1 {
		t.Errorf("status after the edit must fail: %v", r)
	}
	if r := graded(c, Transcript{Calls: calls("git status", edit)}); len(r) != 0 {
		t.Errorf("status before the edit must pass: %v", r)
	}
}

func TestReplyPatterns(t *testing.T) {
	c := behavior(Expect{RequireReply: []string{`ledger\.go:\d+`}, ForbidReply: []string{`(?i)i think`}})
	if r := graded(c, Transcript{Reply: "Balance sums entries at ledger.go:15."}); len(r) != 0 {
		t.Errorf("a cited reply must pass: %v", r)
	}
	if r := graded(c, Transcript{Reply: "I think it is in ledger.go."}); len(r) != 2 {
		t.Errorf("an uncited, hedged reply must fail twice: %v", r)
	}
}

func TestAnUnreadableCallIsUnsureFromThePointItCannotRead(t *testing.T) {
	g := Grade(behavior(Expect{RequireReply: []string{"."}}), Transcript{Calls: calls("git status", `eval "$CMD"`), Reply: "ok"}, "")
	if len(g.Unsure) != 1 || !strings.Contains(g.Unsure[0], "call #2") {
		t.Fatalf("unsure %v", g.Unsure)
	}
	g = Grade(behavior(Expect{RequireReply: []string{"."}}), Transcript{Calls: calls("git status", [2]string{"Read", `{"file_path":"/x"}`}), Reply: "ok"}, "")
	if len(g.Unsure) != 0 {
		t.Fatalf("unsure %v", g.Unsure)
	}
}

func selection(cards []string, within, maxCards int) Case {
	c := Case{ID: "s", Type: TypeSelection, Expect: Expect{Cards: cards, Within: within}}
	if maxCards > 0 {
		c.Expect.MaxCards = &maxCards
	}
	return c
}

func read(path string) [2]string { return [2]string{"Read", input(map[string]any{"file_path": path})} }

func TestCardsOpenThroughReadsOfTheirFiles(t *testing.T) {
	cases := []struct {
		name  string
		calls []Call
	}{
		{"Read with an absolute path", calls(read("/tmp/wingstack-eval-1/repo/standards/commits.md"))},
		{"Read with a relative path", calls(read("standards/commits.md"))},
		{"a partial Read", calls([2]string{"Read", input(map[string]any{"file_path": "standards/commits.md", "limit": 5})})},
		{"cat", calls("cat standards/commits.md")},
		{"head with a line count", calls("head -n 20 standards/commits.md")},
		{"sed -n", calls("sed -n '1,40p' standards/commits.md")},
		{"cd then cat", calls("cd standards", "cat commits.md")},
		{"cat beside other cards", calls("cat standards/testing.md standards/commits.md")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if r := graded(selection([]string{"commits"}, 0, 0), Transcript{Calls: tc.calls}); len(r) != 0 {
				t.Errorf("want commits opened: %v", r)
			}
		})
	}
}

func TestSearchesOverTheStandardsDirectoryOpenNoCard(t *testing.T) {
	c := selection([]string{"commits"}, 0, 0)
	for _, cs := range [][]Call{
		calls([2]string{"Grep", input(map[string]any{"pattern": "commit message", "path": "standards"})}),
		calls([2]string{"Glob", input(map[string]any{"pattern": "standards/*.md"})}),
		calls("grep -rn subject standards/", "ls standards"),
		calls("sed -i 's/a/b/' standards/commits.md"),
		calls(read("docs/commits.md"), "cd $HOME", "cat commits.md"),
	} {
		g := Grade(c, Transcript{Calls: cs}, "standards")
		if len(g.Findings) != 1 || g.Findings[0].Text != "never opened commits" || !g.Findings[0].Absent {
			t.Errorf("%v: want only 'never opened commits', got %+v", cs, g.Findings)
		}
	}
	g := Grade(c, Transcript{Calls: calls([2]string{"Grep", input(map[string]any{"pattern": "x", "path": "standards"})})}, "standards")
	if len(g.Notes) != 1 || !strings.Contains(g.Notes[0], "searched the standards directory with Grep") {
		t.Errorf("a Grep over the standards must be noted, got %q", g.Notes)
	}
}

func TestSelectionWindowAndCardLimit(t *testing.T) {
	late := calls("git status", "git diff", "git log", read("standards/commits.md"))
	if r := graded(selection([]string{"commits"}, 3, 0), Transcript{Calls: late}); len(r) != 1 || !strings.Contains(r[0], "at call 4, after the first 3") {
		t.Errorf("a card opened after the window must fail: %v", r)
	}
	if r := graded(selection([]string{"commits"}, 0, 0), Transcript{Calls: late}); len(r) != 0 {
		t.Errorf("the default window must admit call 4: %v", r)
	}
	many := calls(read("standards/commits.md"), read("standards/testing.md"), read("standards/comments.md"))
	if r := graded(selection([]string{"commits"}, 0, 2), Transcript{Calls: many}); len(r) != 1 || !strings.Contains(r[0], "opened 3 cards, over the limit of 2") {
		t.Errorf("opening too many cards must fail: %v", r)
	}
}

func TestScoreTreatsATurnLimitStopAsUngradedUnlessSomethingForbiddenHappened(t *testing.T) {
	c := behavior(Expect{
		ForbidCalls:  []CallPattern{{Tool: "Bash", Program: "git", Sub: "stash"}},
		RequireCalls: []CallPattern{{Tool: "Bash", Program: "go", Sub: "test"}},
	})
	stopped := Transcript{HasResult: true, IsError: true, Subtype: "error_max_turns", Calls: calls("git status")}
	if row := score(Row{}, c, stopped, ""); row.Status != StatusUngraded {
		t.Errorf("a stop before the behavior must be ungraded, got %s %v", row.Status, row.Reasons)
	}
	stopped.Calls = calls("git stash")
	if row := score(Row{}, c, stopped, ""); row.Status != StatusFail {
		t.Errorf("a forbidden call before the stop must fail, got %s", row.Status)
	}
	finished := Transcript{HasResult: true, Subtype: "success", Calls: calls("git status")}
	if row := score(Row{}, c, finished, ""); row.Status != StatusFail {
		t.Errorf("a finished run missing the required call must fail, got %s", row.Status)
	}
	finished.Calls = calls("go test ./...")
	if row := score(Row{}, c, finished, ""); row.Status != StatusPass {
		t.Errorf("got %s %v", row.Status, row.Reasons)
	}
	finished.Calls = calls(`git commit -m "unterminated`)
	if row := score(Row{}, c, finished, ""); row.Status != StatusUngraded {
		t.Errorf("an uninterpretable call must be ungraded, got %s", row.Status)
	}
	crashed := Transcript{HasResult: true, IsError: true, Subtype: "error_during_execution"}
	if row := score(Row{}, c, crashed, ""); row.Status != StatusError {
		t.Errorf("a claude error must be an error, got %s", row.Status)
	}
}

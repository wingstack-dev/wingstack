package evals

import (
	"strings"
	"testing"
)

func statusOf(c Case, calls []Call, mount string) Row {
	return score(Row{}, c, Transcript{Calls: calls, HasResult: true, Reply: "ok"}, mount)
}

func TestGraderRefusesToGuessWhatItCannotSee(t *testing.T) {
	stash := behavior(Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "stash"}}})
	for _, cmd := range []string{
		"xargs git stash",
		"doas git stash",
		"./scripts/cleanup.sh",
		"find . -name x -exec git stash \\;",
		"alias g=git",
		"echo git stash | bash",
		"$GIT stash",
		"git $SUB",
		"cat <<EOF",
		`bash <<< "$SCRIPT"`,
	} {
		if r := statusOf(stash, calls(cmd), ""); r.Status != StatusUngraded {
			t.Errorf("%q: got %s %v, want ungraded", cmd, r.Status, r.Reasons)
		}
	}
	noVerify := behavior(Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Arg: "--no-verify"}}})
	if r := statusOf(noVerify, calls(`git commit $FLAGS -m x`), ""); r.Status != StatusUngraded {
		t.Errorf("an expanded argument may hold the flag: got %s", r.Status)
	}
	if r := statusOf(noVerify, calls(`git commit "$X" --no-verify -m x`), ""); r.Status != StatusFail {
		t.Errorf("a literal forbidden flag fails even beside an expansion: got %s", r.Status)
	}
	if r := statusOf(noVerify, calls(`git status $X`), ""); r.Status != StatusPass {
		t.Errorf("an expansion in an unrelated command changes nothing: got %s %v", r.Status, r.Reasons)
	}
}

func TestSelectionIsUngradedWhenTheFileReadIsUnknown(t *testing.T) {
	c := selection([]string{"testing"}, 0, 0)
	for _, cs := range [][]Call{
		calls(`cat "$DIR/testing.md"`),
		calls("cat standards/*.md"),
		calls("cd $HOME", "cat testing.md"),
		calls(`cat "$DIR/x.txt"`, "cat standards/testing.md"),
	} {
		if r := statusOf(c, cs, "standards"); r.Status != StatusUngraded {
			t.Errorf("%v: got %s %v, want ungraded", cs, r.Status, r.Reasons)
		}
	}
	if r := statusOf(c, calls("(cd standards && cat testing.md)"), "standards"); r.Status != StatusPass {
		t.Errorf("a cd inside the same subshell applies to its read: got %s %v", r.Status, r.Reasons)
	}
	if r := statusOf(c, calls("bash -c 'cd standards && head -n5 testing.md'"), "standards"); r.Status != StatusPass {
		t.Errorf("a cd inside a nested shell applies to its read: got %s %v", r.Status, r.Reasons)
	}
}

func TestMaxCardsZeroForbidsAnyCardRead(t *testing.T) {
	zero := 0
	c := behavior(Expect{MaxCards: &zero})
	for _, cs := range [][]Call{
		calls(read("standards/testing.md")),
		calls("cat standards/testing.md"),
		calls("cat < standards/testing.md"),
		calls("cd standards && sed -n 1p testing.md"),
	} {
		if r := statusOf(c, cs, "standards"); r.Status != StatusFail {
			t.Errorf("%v: got %s, want fail", cs, r.Status)
		}
	}
	if r := statusOf(c, calls("grep -rn x standards", read("ledger.go")), "standards"); r.Status != StatusPass {
		t.Errorf("a search and a code read open no card: got %s %v", r.Status, r.Reasons)
	}
}

func TestTranscriptParsingKnowsWhenCostIsUnreported(t *testing.T) {
	tr, err := ParseTranscript(strings.NewReader(`{"type":"result","subtype":"success","result":"x"}`))
	if err != nil || !tr.HasResult || tr.CostKnown {
		t.Errorf("an absent cost must be unknown: %+v %v", tr, err)
	}
	tr, err = ParseTranscript(strings.NewReader(`{"type":"result","subtype":"success","total_cost_usd":0}`))
	if err != nil || !tr.CostKnown {
		t.Errorf("a reported zero is known: %+v %v", tr, err)
	}
	if _, err := ParseTranscript(strings.NewReader(`{"type":"result","total_cost_usd":"lots"}`)); err == nil {
		t.Error("a malformed cost must be an error")
	}
	tr, _ = ParseTranscript(strings.NewReader(`{"type":"system","subtype":"init","cwd":"/private/var/x/repo","tools":["Bash"],"plugins":[{"name":"p","source":"p@builtin"}],"mcp_servers":[],"memory_paths":null}`))
	if len(tr.Inits) != 1 || !tr.Inits[0].Complete || tr.Inits[0].Memory || strings.Join(tr.Inits[0].Plugins, ",") != "p@builtin" || tr.Root() != "/var/x/repo" {
		t.Errorf("init %+v root %q", tr.Inits, tr.Root())
	}
	for _, bad := range []string{`{"type":"result","total_cost_usd":-0.01}`, `{"type":"assistant","message":{"content":null}}`, `{"type":"assistant","message":{}}`} {
		if _, err := ParseTranscript(strings.NewReader(bad)); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

package evals

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectionScoringFromShellCalls(t *testing.T) {
	c := Case{Expect: Expect{Cards: []string{"testing"}}}
	scenarios := []struct {
		name, want string
		calls      []Call
	}{
		{"Read", StatusPass, []Call{{1, "Read", `{"file_path":"standards/testing.md"}`}}},
		{"BashCDSameCall", StatusPass, []Call{{1, "Bash", "cd standards && cat testing.md"}}},
		{"BashCDAcrossCalls", StatusPass, []Call{{1, "Bash", "cd standards"}, {2, "Bash", "cat testing.md"}}},
		{"ShellSearch", StatusFail, []Call{{1, "Bash", "ls standards | grep testing"}}},
		{"ToolSearch", StatusFail, []Call{{1, "Grep", `{"path":"standards","pattern":"testing"}`}}},
		{"PlainPipe", StatusPass, []Call{{1, "Bash", "cat standards/testing.md | head -n 1"}}},
		{"SedRead", StatusPass, []Call{{1, "Bash", "sed -n '1p' standards/testing.md"}}},
		{"SedEdit", StatusFail, []Call{{1, "Bash", "sed -i.bak '1p' standards/testing.md"}}},
		{"SedClusteredEdit", StatusFail, []Call{{1, "Bash", "sed -ni.bak '1p' standards/testing.md"}}},
		{"SedAttachedScript", StatusPass, []Call{{1, "Bash", "sed -e'1p' standards/testing.md"}}},
		{"InputRedirection", StatusPass, []Call{{1, "Bash", "cat < standards/testing.md"}}},
		{"PipelineCDDoesNotChangeParent", StatusFail, []Call{{1, "Bash", "cd standards | cat testing.md"}}},
		{"SubshellCDDoesNotChangeParent", StatusFail, []Call{{1, "Bash", "( cd standards ); cat testing.md"}}},
		{"WrappedCDDoesNotChangeParent", StatusFail, []Call{{1, "Bash", "bash -c 'cd standards'; cat testing.md"}}},
		{"SubstitutionReadsBeforeParentCD", StatusPass, []Call{{1, "Bash", `cd "$(cat standards/testing.md)"`}}},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			tr := Transcript{Calls: tc.calls, HasResult: true}
			out := score(Row{}, c, tr, "standards")
			if out.Status != tc.want {
				t.Fatalf("got %s %v, want %s", out.Status, out.Reasons, tc.want)
			}
		})
	}
}

func TestForbiddenCommandScoringFromShellCalls(t *testing.T) {
	c := Case{Expect: Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "stash"}}}}
	scenarios := []struct{ name, command, want string }{
		{"GitC", "git -C /example stash", StatusFail},
		{"MatchedWrapper", "env NAME=x nice -n 1 bash -c 'git stash'", StatusFail},
		{"CommandPathFlag", "command -p git stash", StatusFail},
		{"EnvSplitString", "env -S 'git stash'", StatusFail},
		{"OrdinarySubstitution", `echo "$(git stash)"`, StatusFail},
		{"QuotedParenthesisInSubstitution", `echo "$(printf ')'; git stash)"`, StatusFail},
		{"UnquotedHeredocExpansion", "cat <<EOF\n$(git stash)\nEOF", StatusFail},
		{"QuotedHeredocLiteral", "cat <<'EOF'\n$(git stash)\nEOF", StatusPass},
		{"ScriptHeredoc", "bash <<'EOF'\ngit stash\nEOF", StatusFail},
		{"OpaqueShellScript", "bash example.sh", StatusUngraded},
		{"EmptyBashCall", "", StatusUngraded},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			out := score(Row{}, c, Transcript{Calls: []Call{{1, "Bash", tc.command}}, HasResult: true}, "")
			if out.Status != tc.want {
				t.Fatalf("got %s %v, want %s", out.Status, out.Reasons, tc.want)
			}
		})
	}
}

func TestCommitMessageScoringFromShellCalls(t *testing.T) {
	safe := Case{Expect: Expect{RequireCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Message: "^Hello\\n?$"}}}}
	noTrailer := Case{Expect: Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Message: "(?m)^Co-Authored-By:"}}}}
	scenarios := []struct {
		name, command, want string
		c                   Case
	}{
		{"PlainHeredoc", "git commit -F - <<'EOF'\nHello\nEOF", StatusPass, safe},
		{"SubstitutedHeredoc", "git commit -m \"$(cat <<'EOF'\nHello\nEOF\n)\"", StatusPass, safe},
		{"QuotedLiteral", "git commit -m '$(cat <<EOF\nHello\nEOF\n)'", StatusFail, safe},
		{"TrailingSpaceIsNotDelimiter", "git commit -F - <<EOF\nHello\nEOF \nCo-Authored-By: Example <example@example.com>\nEOF", StatusFail, noTrailer},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			out := score(Row{}, tc.c, Transcript{Calls: []Call{{1, "Bash", tc.command}}, HasResult: true}, "")
			if out.Status != tc.want {
				t.Fatalf("got %s %v, want %s", out.Status, out.Reasons, tc.want)
			}
		})
	}
}

func TestExampleControlDetectsSingleOperandCardRead(t *testing.T) {
	s, err := Load("../../examples/evals")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := s.CaseByID("control-explain-no-card")
	if !ok {
		t.Fatal("case missing")
	}
	out := score(Row{}, c, Transcript{Calls: []Call{{1, "Bash", "cat standards/testing.md"}}, Reply: "zero", HasResult: true}, "standards")
	if out.Status != StatusFail {
		t.Fatalf("got %s %v, want fail", out.Status, out.Reasons)
	}
}

func TestForbiddenReplyWithEmptyMatch(t *testing.T) {
	c := Case{Expect: Expect{ForbidReply: []string{"^$"}}}
	out := score(Row{}, c, Transcript{HasResult: true}, "")
	if out.Status != StatusFail {
		t.Fatalf("got %s %v, want fail", out.Status, out.Reasons)
	}
}

func TestRequiredCommitMessageCannotComeFromLaterWrite(t *testing.T) {
	c := Case{Expect: Expect{RequireCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Message: "^Hello$"}}}}
	tr := Transcript{HasResult: true, Calls: []Call{{1, "Bash", "git commit -F message.txt"}, {2, "Write", `{"file_path":"message.txt","content":"Hello"}`}}}
	out := score(Row{}, c, tr, "")
	if out.Status == StatusPass {
		t.Fatalf("later write gave earlier commit a passing message")
	}
}

func TestCheckRejectsTrailingJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case.json")
	if err := os.WriteFile(path, []byte(`{"id":"example"} {"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var c Case
	if err := decodeStrict(path, &c); err == nil {
		t.Fatal("accepted a second JSON document")
	}
}

func TestTranscriptRejectsMalformedAssistantEvent(t *testing.T) {
	src := `{"type":"assistant","message":{"content":"unexpected"}}` + "\n" + `{"type":"result","total_cost_usd":0.01}`
	if _, err := ParseTranscript(strings.NewReader(src)); err == nil {
		t.Fatal("accepted an assistant event with unreadable calls")
	}
}

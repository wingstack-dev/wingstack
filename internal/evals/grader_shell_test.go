package evals

import "testing"

func TestScoringShellPathsRedirectsAndOpaqueCommands(t *testing.T) {
	read := Case{Expect: Expect{Cards: []string{"testing"}}}
	stash := Case{Expect: Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "stash"}}}}
	zero := 0
	none := Case{Expect: Expect{MaxCards: &zero}}
	commit := Case{Expect: Expect{ForbidCalls: []CallPattern{{Tool: "Bash", Program: "git", Sub: "commit", Message: "(?m)^Co-Authored-By:"}}}}
	for _, p := range []struct {
		name, command string
		c             Case
		want          string
	}{
		{"EnvChdirReadsOutsideCardsDirectory", "env -C elsewhere cat standards/testing.md", read, StatusFail},
		{"EnvChdirReadsCardByRelativeName", "env -C standards cat testing.md", none, StatusFail},
		{"PipelineContinuation", "true |\ncd standards; cat testing.md", read, StatusFail},
		{"SecondRedirect", "cat < standards/testing.md < ordinary.txt", read, StatusFail},
		{"DynamicCommandGlob", "/usr/bin/g[i]t stash", stash, StatusUngraded},
		{"DefiniteViolationAndOpaqueCall", "git stash; " + "ev" + "al \"$command\"", stash, StatusFail},
		{"HereStringOverridden", "git commit -F - <<<'Hello' <<'EOF'\nCo-Authored-By: A <a@example.test>\nEOF", commit, StatusFail},
	} {
		t.Run(p.name, func(t *testing.T) {
			row := score(Row{}, p.c, Transcript{HasResult: true, Calls: []Call{{1, "Bash", p.command}}}, "standards")
			t.Logf("command %q produced %s (%v), expected %s", p.command, row.Status, row.Reasons, p.want)
			if row.Status != p.want {
				t.Fail()
			}
		})
	}
}

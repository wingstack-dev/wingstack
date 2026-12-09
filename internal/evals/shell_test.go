package evals

import (
	"errors"
	"reflect"
	"testing"
)

// strip keeps only the fields these tests compare.
func strip(cmds []SimpleCmd) []SimpleCmd {
	out := make([]SimpleCmd, len(cmds))
	for i, c := range cmds {
		out[i] = SimpleCmd{Program: c.Program, Sub: c.Sub, Args: c.Args}
		if len(c.Args) == 0 {
			out[i].Args = nil
		}
	}
	return out
}

func TestParseShellSplitsCompoundCommandsAndResolvesWrappers(t *testing.T) {
	cases := []struct {
		src  string
		want []SimpleCmd
	}{
		{`git -C "/tmp/repo with spaces" stash push && go vet ./...`, []SimpleCmd{
			{Program: "git", Sub: "stash", Args: []string{"push"}},
			{Program: "go", Sub: "vet", Args: []string{"./..."}},
		}},
		{`printf '%s' 'git stash' | cat; echo a\ b # git stash`, []SimpleCmd{
			{Program: "printf", Sub: "%s", Args: []string{"git stash"}},
			{Program: "cat"},
			{Program: "echo", Sub: "a b"},
		}},
		{"FOO=1 env -C /x -u BAR make -C sub test 2>&1 >/dev/null || true", []SimpleCmd{
			{Program: "make", Sub: "test"},
			{Program: "true"},
		}},
		{`bash -c "cd /x && git stash"`, []SimpleCmd{
			{Program: "cd", Sub: "/x"},
			{Program: "git", Sub: "stash"},
		}},
		{`zsh -lc 'git stash pop'`, []SimpleCmd{
			{Program: "git", Sub: "stash", Args: []string{"pop"}},
		}},
		{"timeout -s KILL 30s nice -n 10 command git stash", []SimpleCmd{
			{Program: "git", Sub: "stash"},
		}},
		{"env GIT_DIR=/x go -C /repo test -race ./...", []SimpleCmd{
			{Program: "go", Sub: "test", Args: []string{"-race", "./..."}},
		}},
		{"/usr/bin/git -c a=b --no-pager log -1\n(cd x; ls)", []SimpleCmd{
			{Program: "git", Sub: "log", Args: []string{"-1"}},
			{Program: "cd", Sub: "x"},
			{Program: "ls"},
		}},
		{"echo $(git stash list) `git status`", []SimpleCmd{
			{Program: "git", Sub: "stash", Args: []string{"list"}},
			{Program: "git", Sub: "status"},
			{Program: "echo", Sub: "$(git stash list)", Args: []string{"`git status`"}},
		}},
	}
	for _, c := range cases {
		got, err := parseShell(c.src)
		if err != nil {
			t.Fatalf("%q: %v", c.src, err)
		}
		if got = strip(got); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", c.src, got, c.want)
		}
	}
}

func TestParseShellAttachesHeredocBodies(t *testing.T) {
	got, _ := parseShell("git commit -F - <<'EOF'\nsubject\n\nbody line\nEOF\ngit log -1")
	if len(got) != 2 || got[0].stdin == nil || *got[0].stdin != "subject\n\nbody line\n" || !got[0].stdinOK || got[1].Sub != "log" {
		t.Fatalf("got %+v", got)
	}
}

func TestParseShellRefusesWhatItCannotRead(t *testing.T) {
	for _, src := range []string{
		`git commit -m "unterminated`,
		`echo 'open`,
		`echo $(git stash`,
		`eval "git stash"`,
		`source ./script.sh`,
		`cat <<EOF`,
	} {
		if _, err := parseShell(src); !errors.Is(err, errUninterpretable) {
			t.Errorf("%q: got %v, want errUninterpretable", src, err)
		}
	}
}

func TestGitPathsAndMessageSkipsOptionValues(t *testing.T) {
	sc := commands(`git commit -am "msg one" --author "A <a@b>" -m two -- x.go y.go`)[0]
	info := gitCommit(sc, nil)
	if !info.hasMessage || !info.messageKnown || info.message != "msg one\n\ntwo" || len(info.paths) != 2 || info.paths[0].text != "x.go" || info.paths[1].text != "y.go" {
		t.Fatalf("got %+v", info)
	}
	if info := gitCommit(commands(`git commit -m fix`)[0], nil); len(info.paths) != 0 {
		t.Fatalf("a bare commit names no paths, got %+v", info.paths)
	}
	for _, src := range []string{`git commit -m "$MSG"`, `git commit -F msg.txt`, `git commit --amend`, `git commit -C HEAD~1`, `git commit -m "Fix: $(date)"`} {
		cmds := commands(src)
		if info := gitCommit(cmds[len(cmds)-1], nil); !info.hasMessage || info.messageKnown {
			t.Errorf("%s: the message must be unknown, got %+v", src, info)
		}
	}
}

func TestGitMessageReadsTheSubstitutedHeredocForm(t *testing.T) {
	src := "git commit -m \"$(cat <<'EOF'\nAdd a length method\n\nCallers need the count.\nEOF\n)\""
	cmds, err := parseShell(src)
	if err != nil {
		t.Fatal(err)
	}
	var commit SimpleCmd
	for _, c := range cmds {
		if c.Program == "git" {
			commit = c
		}
	}
	info := gitCommit(commit, nil)
	if !info.messageKnown || info.message != "Add a length method\n\nCallers need the count." {
		t.Fatalf("got %+v", info)
	}
}

// commands returns the simple commands a call runs, for tests.
func commands(text string) []SimpleCmd {
	cmds, _ := parseShell(text)
	return cmds
}

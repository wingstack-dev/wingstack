package evals

import (
	"errors"
	"path"
	"strings"
)

// The Bash grader is a small interpreter for a bounded subset of shell, not
// a shell. It reads quoting, separators, pipelines, subshells, redirections,
// heredocs, command substitutions and a fixed list of wrappers, in execution
// order and with shell scope, which is enough to tell a command from text that
// merely mentions one. Anything outside that subset, or any input whose
// meaning depends on a value it cannot see, is errUninterpretable, and a
// sample holding one is ungraded rather than guessed.

// errUninterpretable marks a command the grader cannot read.
var errUninterpretable = errors.New("command cannot be interpreted")

// word is one shell word after quote removal. A substitution or variable
// stays in text as its source spelling and makes the word opaque, because
// its value is unknown; value is set only when the word is exactly a
// $(cat <<EOF ... EOF) substitution whose body is literal.
type word struct {
	text   string
	opaque bool
	glob   bool
	value  *string
}

// literal returns the word's value when the grader knows it.
func (w word) literal() (string, bool) {
	switch {
	case w.value != nil:
		return *w.value, true
	case w.opaque:
		return "", false
	default:
		return w.text, true
	}
}

// SimpleCmd is one command at command position, after the wrappers that only
// change how it runs (env, timeout, nice, bash -c, git -C) are resolved.
type SimpleCmd struct {
	Program string   // base name, such as git
	Sub     string   // first non-option argument, such as stash in `git -C x stash`
	Args    []string // arguments after Sub
	Words   []string // every argument after Program, options included

	words   []word // aligned with Words
	subAt   int    // index of Sub in words, or -1
	inputs  []word // files redirected to stdin with <
	stdin   *string
	stdinOK bool // stdin came from a heredoc or here-string whose text is known
}

func (c SimpleCmd) argWords() []word {
	if c.subAt < 0 {
		return nil
	}
	return c.words[c.subAt+1:]
}

func (c SimpleCmd) subWord() (word, bool) {
	if c.subAt < 0 {
		return word{}, false
	}
	return c.words[c.subAt], true
}

// step is one event in execution order: a command, a directory change that
// is not a command (env -C), or the start or end of a child shell scope (a
// subshell, a pipeline member, a substitution, a wrapped command or a nested
// shell), whose directory changes do not reach its parent.
type step struct {
	push, pop bool
	chdir     *string
	cmd       *SimpleCmd
}

// parseShell returns the simple commands a Bash call runs, in order. With an
// error it still returns the commands that run before the point it cannot
// read, so a definite violation there is not lost.
func parseShell(src string) ([]SimpleCmd, error) {
	steps, err := parseSteps(src)
	var out []SimpleCmd
	for _, s := range steps {
		if s.cmd != nil {
			out = append(out, *s.cmd)
		}
	}
	return out, err
}

// parseSteps parses src into steps. A syntax error (an unterminated quote,
// an unclosed substitution) means the shell runs nothing, so it returns no
// steps. A command the grader cannot interpret stops the parse there: the
// steps before it are returned, with every scope they opened closed, and the
// error says the rest is unknown.
func parseSteps(src string) ([]step, error) {
	items, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	var out []step
	depth := 0
	for _, it := range items {
		switch {
		case it.open:
			out = append(out, step{push: true})
			depth++
		case it.close:
			out = append(out, step{pop: true})
			depth--
		default:
			s, err := resolveCmd(it.cmd)
			out = append(out, s...)
			if err != nil {
				for ; depth > 0; depth-- {
					out = append(out, step{pop: true})
				}
				return out, err
			}
		}
	}
	return out, nil
}

type heredocSpec struct {
	text   string
	quoted bool // the delimiter was quoted, so the body is literal
	here   bool // a here-string rather than a heredoc
	opaque bool // a here-string word holding an expansion
}

type rawCmd struct {
	words   []word
	substs  []string // substitution bodies in source order
	inputs  []word
	heredoc *heredocSpec
	scoped  bool // a pipeline member or a background job
}

type item struct {
	cmd         *rawCmd
	open, close bool
}

type wordBuilder struct {
	b      strings.Builder
	in     bool
	quoted bool
	opaque bool
	glob   bool
	lits   int
	substs []string
}

func (w *wordBuilder) lit(s string) {
	w.b.WriteString(s)
	w.in = true
	w.lits += len(s)
}

type pendingHeredoc struct {
	delim  string
	cmd    *rawCmd
	strip  bool
	quoted bool
}

// tokenize splits src into commands and scope markers.
func tokenize(src string) ([]item, error) {
	var (
		items     []item
		cur       = &rawCmd{}
		w         wordBuilder
		target    int // 0 none, 1 output target, 2 input target, 3 here-string
		pendingHD bool
		stripHD   bool
		heredocs  []pendingHeredoc
		pipeNext  bool
		depth     int
	)
	endWord := func() {
		if !w.in {
			return
		}
		wd := word{text: w.b.String(), opaque: w.opaque, glob: w.glob}
		if w.lits == 0 && len(w.substs) == 1 {
			if v, ok := catHeredoc(w.substs[0]); ok {
				wd.value = &v
			}
		}
		cur.substs = append(cur.substs, w.substs...)
		switch {
		case pendingHD:
			pendingHD = false
			heredocs = append(heredocs, pendingHeredoc{wd.text, cur, stripHD, w.quoted})
		case target == 1:
		case target == 2:
			// The last < redirection supplies stdin; an earlier one is replaced.
			cur.inputs = []word{wd}
		case target == 3:
			cur.heredoc = &heredocSpec{text: wd.text, here: true, opaque: wd.opaque}
		default:
			cur.words = append(cur.words, wd)
		}
		target = 0
		w = wordBuilder{}
	}
	endCmd := func() {
		endWord()
		if len(cur.words) > 0 || len(cur.substs) > 0 {
			// A newline after | continues the pipeline, so only a real
			// command takes the pending pipeline scope.
			if pipeNext {
				cur.scoped, pipeNext = true, false
			}
			items = append(items, item{cmd: cur})
		}
		cur = &rawCmd{}
	}
	i := 0
	for i < len(src) {
		ch := src[i]
		switch {
		case ch == '\\':
			if i+1 < len(src) && src[i+1] != '\n' {
				w.lit(src[i+1 : i+2])
				w.quoted = true
			}
			i += 2
			continue
		case ch == '\'':
			j := strings.IndexByte(src[i+1:], '\'')
			if j < 0 {
				return nil, errUninterpretable
			}
			w.lit(src[i+1 : i+1+j])
			w.quoted = true
			i += j + 2
			continue
		case ch == '"':
			next, err := doubleQuoted(src, i, &w)
			if err != nil {
				return nil, err
			}
			i = next
			continue
		case ch == '$' || ch == '`':
			next, err := dollar(src, i, &w, false)
			if err != nil {
				return nil, err
			}
			i = next
			continue
		case ch == '#' && !w.in:
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case ch == ' ' || ch == '\t':
			endWord()
		case ch == '\n':
			endCmd()
			// Heredoc bodies start on the line after their operator.
			for _, hd := range heredocs {
				body, next, ok := readHeredoc(src, i+1, hd.delim, hd.strip)
				if !ok {
					return nil, errUninterpretable
				}
				hd.cmd.heredoc = &heredocSpec{text: body, quoted: hd.quoted}
				i = next - 1
			}
			heredocs = nil
		case ch == ';':
			endCmd()
		case ch == '&':
			if i+1 < len(src) && src[i+1] == '>' {
				// &> and &>> redirect both streams to a file.
				endWord()
				i += 2
				if i < len(src) && src[i] == '>' {
					i++
				}
				target = 1
				continue
			}
			if i+1 < len(src) && src[i+1] == '&' {
				i++
			} else {
				cur.scoped = true // a background job runs in a child shell
			}
			endCmd()
		case ch == '|':
			if i+1 < len(src) && src[i+1] == '|' {
				endCmd()
				i++
				break
			}
			if i+1 < len(src) && src[i+1] == '&' {
				i++
			}
			cur.scoped = true
			endCmd()
			pipeNext = true
		case ch == '(':
			endCmd()
			pipeNext = false
			items = append(items, item{open: true})
			depth++
		case ch == ')':
			endCmd()
			if depth == 0 {
				return nil, errUninterpretable
			}
			items = append(items, item{close: true})
			depth--
		case ch == '<' || ch == '>':
			if strings.HasPrefix(src[i:], "<(") || strings.HasPrefix(src[i:], ">(") {
				next, body, ok := scanParens(src, i+1)
				if !ok {
					return nil, errUninterpretable
				}
				w.b.WriteString(src[i:next])
				w.in, w.opaque = true, true
				w.substs = append(w.substs, body)
				i = next
				continue
			}
			// A file descriptor number glued to the operator is not an argument.
			if w.in && w.lits == len(w.b.String()) && isDigits(w.b.String()) && !w.quoted {
				w = wordBuilder{}
			}
			endWord()
			if target != 0 || pendingHD {
				return nil, errUninterpretable
			}
			switch {
			case strings.HasPrefix(src[i:], "<<<"):
				target = 3
				i += 3
				continue
			case strings.HasPrefix(src[i:], "<<"):
				i += 2
				stripHD = i < len(src) && src[i] == '-'
				if stripHD {
					i++
				}
				pendingHD = true
				continue
			}
			input := ch == '<' && !strings.HasPrefix(src[i:], "<>")
			i++
			for i < len(src) && (src[i] == '>' || src[i] == '&' || src[i] == '|') {
				i++
			}
			// >&2 and <&0 duplicate a descriptor and take no file word.
			if src[i-1] == '&' {
				for i < len(src) && (src[i] == '-' || (src[i] >= '0' && src[i] <= '9')) {
					i++
				}
				continue
			}
			target = 1
			if input {
				target = 2
			}
			continue
		case (ch == '*' || ch == '?' || ch == '['):
			w.lit(src[i : i+1])
			w.glob = true
		case ch == '~' && !w.in:
			w.lit("~")
			w.opaque = true
		default:
			w.lit(src[i : i+1])
		}
		i++
	}
	endCmd()
	if pendingHD || len(heredocs) > 0 || target != 0 || depth != 0 || pipeNext {
		return nil, errUninterpretable
	}
	return items, nil
}

// doubleQuoted reads a "..." string starting at src[i] into w and returns the
// index after its closing quote.
func doubleQuoted(src string, i int, w *wordBuilder) (int, error) {
	w.in, w.quoted = true, true
	i++
	for i < len(src) && src[i] != '"' {
		switch {
		case src[i] == '\\' && i+1 < len(src) && strings.IndexByte("\"\\$`\n", src[i+1]) >= 0:
			if src[i+1] != '\n' {
				w.lit(src[i+1 : i+2])
			}
			i += 2
		case src[i] == '$' || src[i] == '`':
			next, err := dollar(src, i, w, true)
			if err != nil {
				return 0, err
			}
			i = next
		default:
			w.lit(src[i : i+1])
			i++
		}
	}
	if i >= len(src) {
		return 0, errUninterpretable
	}
	return i + 1, nil
}

// dollar reads an expansion at src[i]: $(...), `...`, ${...}, $NAME and the
// special parameters. Substitutions are recorded so their commands are
// graded; every expansion makes the word opaque. A $ that starts nothing is
// literal.
func dollar(src string, i int, w *wordBuilder, inDouble bool) (int, error) {
	if src[i] == '`' {
		j := i + 1
		for j < len(src) && src[j] != '`' {
			if src[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(src) {
			return 0, errUninterpretable
		}
		w.substs = append(w.substs, strings.ReplaceAll(src[i+1:j], "\\`", "`"))
		w.b.WriteString(src[i : j+1])
		w.in, w.opaque = true, true
		return j + 1, nil
	}
	if i+1 >= len(src) {
		w.lit("$")
		return i + 1, nil
	}
	switch c := src[i+1]; {
	case c == '(':
		next, body, ok := scanParens(src, i+1)
		if !ok {
			return 0, errUninterpretable
		}
		w.substs = append(w.substs, body)
		w.b.WriteString(src[i:next])
		w.in, w.opaque = true, true
		return next, nil
	case c == '{':
		j := strings.IndexByte(src[i:], '}')
		if j < 0 {
			return 0, errUninterpretable
		}
		if strings.Contains(src[i:i+j], "$(") || strings.Contains(src[i:i+j], "`") {
			return 0, errUninterpretable
		}
		w.b.WriteString(src[i : i+j+1])
		w.in, w.opaque = true, true
		return i + j + 1, nil
	case c == '\'' && !inDouble:
		// $'...' is ANSI-C quoting, whose escapes the grader does not decode.
		j := strings.IndexByte(src[i+2:], '\'')
		if j < 0 {
			return 0, errUninterpretable
		}
		w.b.WriteString(src[i : i+2+j+1])
		w.in, w.opaque = true, true
		return i + 2 + j + 1, nil
	case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
		j := i + 1
		for j < len(src) && (src[j] == '_' || src[j] >= 'A' && src[j] <= 'Z' || src[j] >= 'a' && src[j] <= 'z' || src[j] >= '0' && src[j] <= '9') {
			j++
		}
		w.b.WriteString(src[i:j])
		w.in, w.opaque = true, true
		return j, nil
	case strings.IndexByte("0123456789@*#?$!-", c) >= 0:
		w.b.WriteString(src[i : i+2])
		w.in, w.opaque = true, true
		return i + 2, nil
	default:
		w.lit("$")
		return i + 1, nil
	}
}

// scanParens finds the parenthesis closing the one at src[open] and returns
// the index after it and the text between. It honors quotes, escapes,
// comments, nested substitutions and heredoc bodies, so a quoted ")" does not
// end the substitution early.
func scanParens(src string, open int) (next int, body string, ok bool) {
	depth := 0
	for j := open; j < len(src); j++ {
		switch c := src[j]; {
		case c == '\\':
			j++
		case c == '\'':
			k := strings.IndexByte(src[j+1:], '\'')
			if k < 0 {
				return 0, "", false
			}
			j += k + 1
		case c == '"':
			k := j + 1
			for k < len(src) && src[k] != '"' {
				switch {
				case src[k] == '\\':
					k += 2
				case strings.HasPrefix(src[k:], "$("):
					n, _, ok := scanParens(src, k+1)
					if !ok {
						return 0, "", false
					}
					k = n
				default:
					k++
				}
			}
			if k >= len(src) {
				return 0, "", false
			}
			j = k
		case c == '#' && (src[j-1] == ' ' || src[j-1] == '\t' || src[j-1] == '\n' || src[j-1] == '('):
			for j < len(src) && src[j] != '\n' {
				j++
			}
			j--
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return j + 1, src[open+1 : j], true
			}
		case strings.HasPrefix(src[j:], "<<") && !strings.HasPrefix(src[j:], "<<<"):
			k := j + 2
			strip := k < len(src) && src[k] == '-'
			if strip {
				k++
			}
			for k < len(src) && src[k] == ' ' {
				k++
			}
			e := k
			for e < len(src) && !strings.ContainsRune(" \t\n;&|)", rune(src[e])) {
				e++
			}
			delim := strings.Trim(src[k:e], `'"\`)
			nl := strings.IndexByte(src[e:], '\n')
			if delim == "" || nl < 0 {
				return 0, "", false
			}
			_, after, found := readHeredoc(src, e+nl+1, delim, strip)
			if !found {
				return 0, "", false
			}
			j = after - 1
		}
	}
	return 0, "", false
}

// readHeredoc reads a heredoc body starting at start. The delimiter line must
// match exactly, as in bash; found is false when it never appears.
func readHeredoc(src string, start int, delim string, strip bool) (body string, next int, found bool) {
	var b strings.Builder
	i := start
	for i < len(src) {
		end := strings.IndexByte(src[i:], '\n')
		line := src[i:]
		next := len(src)
		if end >= 0 {
			line = src[i : i+end]
			next = i + end + 1
		}
		check := line
		if strip {
			check = strings.TrimLeft(line, "\t")
		}
		if check == delim {
			return b.String(), next, true
		}
		b.WriteString(line)
		b.WriteByte('\n')
		i = next
	}
	return b.String(), len(src), false
}

// catHeredoc returns the text a $(cat <<EOF ... EOF) substitution expands to:
// the literal heredoc body without its final newline.
func catHeredoc(body string) (string, bool) {
	items, err := tokenize(body)
	if err != nil || len(items) != 1 || items[0].cmd == nil {
		return "", false
	}
	c := items[0].cmd
	if len(c.words) != 1 || c.words[0].text != "cat" || c.words[0].opaque || len(c.substs) > 0 || len(c.inputs) > 0 || c.heredoc == nil {
		return "", false
	}
	hd := c.heredoc
	if hd.here || (!hd.quoted && strings.ContainsAny(hd.text, "$`\\")) {
		return "", false
	}
	return strings.TrimRight(hd.text, "\n"), true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// valueOptions lists, per program, the options before the subcommand that
// take the next word as their value.
var valueOptions = map[string]map[string]bool{
	"git":  {"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--exec-path": true},
	"go":   {"-C": true},
	"make": {"-C": true, "-f": true, "--directory": true, "--file": true, "--makefile": true},
	"head": {"-n": true, "-c": true},
	"tail": {"-n": true, "-c": true},
}

// keywords run the command after them unchanged.
var keywords = map[string]bool{
	"{": true, "}": true, "!": true, "if": true, "then": true, "elif": true, "else": true,
	"while": true, "until": true, "do": true, "builtin": true, "nohup": true,
}

// shells run the script they are given; the grader parses a -c script or a
// heredoc, and refuses one it cannot see, such as a script file or stdin.
var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true}

// runners execute a command the grader cannot reliably reconstruct, so a call
// using one is ungraded rather than read as the runner alone.
var runners = map[string]bool{
	"eval": true, "source": true, ".": true, "alias": true, "xargs": true, "sudo": true, "doas": true,
	"su": true, "runuser": true, "watch": true, "parallel": true, "setsid": true, "stdbuf": true,
	"flock": true, "chroot": true, "unbuffer": true, "caffeinate": true, "script": true,
	"strace": true, "ltrace": true, "ionice": true, "chrt": true, "taskset": true, "nsenter": true,
	"trap": true,
}

// resolveCmd turns one tokenized command into steps: its substitutions, each in
// a child scope, then the command itself, all in a child scope when the
// command runs in one.
func resolveCmd(raw *rawCmd) ([]step, error) {
	out, err := scopedSteps(raw.substs)
	if err == nil {
		var cmd []step
		cmd, err = resolveWords(raw.words, raw)
		out = append(out, cmd...)
	}
	if raw.scoped {
		out = append([]step{{push: true}}, append(out, step{pop: true})...)
	}
	return out, err
}

func resolveWords(words []word, raw *rawCmd) ([]step, error) {
	for len(words) > 0 {
		a := words[0]
		if a.opaque || a.glob {
			if isAssignmentText(a.text) {
				words = words[1:]
				continue
			}
			// A command name from an expansion or a glob is not known.
			return nil, errUninterpretable
		}
		base := path.Base(a.text)
		switch {
		case keywords[a.text] || isAssignmentText(a.text):
			words = words[1:]
		case a.text == "time":
			words = skipOpts(words[1:], nil)
		case a.text == "exec":
			words = skipOpts(words[1:], map[string]bool{"-a": true})
		case a.text == "command":
			rest := words[1:]
			for len(rest) > 0 && strings.HasPrefix(rest[0].text, "-") && rest[0].text != "--" {
				if strings.ContainsAny(rest[0].text, "vV") {
					// command -v and -V describe a command without running it.
					return []step{{cmd: build("command", words[1:], raw)}}, nil
				}
				rest = rest[1:]
			}
			if len(rest) > 0 && rest[0].text == "--" {
				rest = rest[1:]
			}
			words = rest
		case base == "env":
			rest, dir, err := envOpts(words[1:])
			if err != nil {
				return nil, err
			}
			if dir != nil {
				// env -C runs the command in dir without changing the caller's directory.
				if dir.opaque || dir.glob {
					return nil, errUninterpretable
				}
				inner, err := resolveWords(rest, raw)
				d := dir.text
				return append(append([]step{{push: true}, {chdir: &d}}, inner...), step{pop: true}), err
			}
			words = rest
		case base == "timeout" || base == "gtimeout":
			words = skipOpts(words[1:], map[string]bool{"-s": true, "--signal": true, "-k": true, "--kill-after": true})
			if len(words) > 0 {
				words = words[1:] // the duration
			}
		case base == "nice":
			words = skipOpts(words[1:], map[string]bool{"-n": true, "--adjustment": true})
		default:
			return resolveProgram(words, raw)
		}
	}
	return nil, nil
}

func skipOpts(words []word, withValue map[string]bool) []word {
	for len(words) > 0 {
		a := words[0].text
		switch {
		case a == "--":
			return words[1:]
		case strings.HasPrefix(a, "-") && a != "-":
			words = words[1:]
			if withValue[a] && len(words) > 0 {
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

// envOpts strips env's options and assignments and returns the -C directory,
// if any. -S splits its value into words that precede the rest, as env does.
func envOpts(words []word) (rest []word, dir *word, err error) {
	for len(words) > 0 {
		a := words[0]
		switch t := a.text; {
		case t == "--":
			return words[1:], dir, nil
		case t == "-C" || t == "--chdir":
			if len(words) < 2 {
				return nil, nil, errUninterpretable
			}
			d := words[1]
			dir, words = &d, words[2:]
		case strings.HasPrefix(t, "--chdir=") || strings.HasPrefix(t, "-C"):
			d := a
			d.text = strings.TrimPrefix(strings.TrimPrefix(t, "--chdir="), "-C")
			dir, words = &d, words[1:]
		case t == "-S" || t == "--split-string" || strings.HasPrefix(t, "-S") || strings.HasPrefix(t, "--split-string="):
			val := strings.TrimPrefix(strings.TrimPrefix(t, "--split-string="), "-S")
			rest := words[1:]
			if t == "-S" || t == "--split-string" {
				if len(rest) == 0 {
					return nil, nil, errUninterpretable
				}
				val, rest = rest[0].text, rest[1:]
				if words[1].opaque {
					return nil, nil, errUninterpretable
				}
			}
			items, err := tokenize(val)
			if err != nil || len(items) != 1 || items[0].cmd == nil || len(items[0].cmd.substs) > 0 || items[0].cmd.heredoc != nil {
				return nil, nil, errUninterpretable
			}
			return append(append([]word{}, items[0].cmd.words...), rest...), dir, nil
		case t == "-u" || t == "--unset":
			if len(words) < 2 {
				return nil, nil, errUninterpretable
			}
			words = words[2:]
		case strings.HasPrefix(t, "-") && t != "-" || isAssignmentText(t):
			words = words[1:]
		default:
			return words, dir, nil
		}
	}
	return words, dir, nil
}

func resolveProgram(words []word, raw *rawCmd) ([]step, error) {
	prog := words[0].text
	base := path.Base(prog)
	switch {
	case runners[base]:
		return nil, errUninterpretable
	case strings.HasSuffix(base, ".sh") || (strings.Contains(prog, "/") && !strings.HasPrefix(prog, "/")):
		// A script file or a relative executable runs commands the transcript does not show.
		return nil, errUninterpretable
	case base == "find" && hasAny(words[1:], "-exec", "-execdir", "-ok", "-okdir"):
		return nil, errUninterpretable
	case shells[base]:
		return shellSteps(words, raw)
	}
	// An unquoted heredoc body is expanded before the command reads it.
	subs, err := heredocSubsts(raw)
	if err != nil {
		return nil, err
	}
	out, err := scopedSteps(subs)
	if err != nil {
		return out, err
	}
	return append(out, step{cmd: build(base, words[1:], raw)}), nil
}

// scopedSteps parses each substitution body into its own child scope. On an
// error it returns the steps before it, scopes closed.
func scopedSteps(bodies []string) ([]step, error) {
	var out []step
	for _, body := range bodies {
		inner, err := parseSteps(body)
		out = append(out, step{push: true})
		out = append(out, inner...)
		out = append(out, step{pop: true})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func hasAny(words []word, names ...string) bool {
	for _, w := range words {
		for _, n := range names {
			if w.text == n {
				return true
			}
		}
	}
	return false
}

// shellSteps parses the script a shell runs: a -c script (also inside a
// cluster such as -lc) or a heredoc or here-string on stdin, each in a child
// scope. A script file, or stdin the transcript does not show, is refused.
func shellSteps(words []word, raw *rawCmd) ([]step, error) {
	nested := func(script string) ([]step, error) {
		inner, err := parseSteps(script)
		return append(append([]step{{push: true}}, inner...), step{pop: true}), err
	}
	for j := 1; j < len(words); j++ {
		t := words[j].text
		if !strings.HasPrefix(t, "-") || strings.HasPrefix(t, "--") {
			if t == "--version" || t == "--help" {
				return []step{{cmd: build(path.Base(words[0].text), words[1:], raw)}}, nil
			}
			if strings.HasPrefix(t, "--") {
				continue
			}
			return nil, errUninterpretable // a script file operand
		}
		if strings.Contains(t[1:], "c") {
			if j+1 >= len(words) || words[j+1].opaque {
				return nil, errUninterpretable
			}
			return nested(words[j+1].text)
		}
	}
	hd := raw.heredoc
	if hd == nil || hd.opaque {
		return nil, errUninterpretable
	}
	return nested(hd.text)
}

// build makes a SimpleCmd from a program's arguments, and attaches stdin and
// input redirections.
func build(prog string, args []word, raw *rawCmd) *SimpleCmd {
	c := &SimpleCmd{Program: prog, words: args, subAt: -1, inputs: raw.inputs}
	for _, a := range args {
		c.Words = append(c.Words, a.text)
	}
	opts := valueOptions[prog]
	i := 0
	for i < len(args) && strings.HasPrefix(args[i].text, "-") && args[i].text != "-" {
		if opts[args[i].text] && i+1 < len(args) {
			i++
		}
		i++
	}
	if i < len(args) {
		c.subAt = i
		c.Sub = args[i].text
		c.Args = c.Words[i+1:]
	}
	if hd := raw.heredoc; hd != nil {
		text := hd.text
		c.stdin = &text
		if hd.here {
			c.stdinOK = !hd.opaque
		} else {
			c.stdinOK = hd.quoted || !strings.ContainsAny(text, "$`\\")
		}
	}
	return c
}

// heredocSubsts returns the substitutions an unquoted heredoc body runs, for
// a command whose stdin is not a shell script.
func heredocSubsts(raw *rawCmd) ([]string, error) {
	hd := raw.heredoc
	if hd == nil || hd.quoted || hd.here {
		return nil, nil
	}
	var out []string
	s := hd.text
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case strings.HasPrefix(s[i:], "$("):
			next, body, ok := scanParens(s, i+1)
			if !ok {
				return nil, errUninterpretable
			}
			out = append(out, body)
			i = next - 1
		case s[i] == '`':
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				return nil, errUninterpretable
			}
			out = append(out, s[i+1:i+1+j])
			i += j + 1
		}
	}
	return out, nil
}

func isAssignmentText(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range w[:eq] {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// gitCommitValueOpts are git add and git commit options that consume the next
// word, so it is not mistaken for a path.
var gitCommitValueOpts = map[string]bool{
	"-m": true, "--message": true, "-F": true, "--file": true, "-C": true, "-c": true,
	"--reuse-message": true, "--reedit-message": true, "-t": true, "--template": true,
	"--author": true, "--date": true, "--fixup": true, "--squash": true, "--trailer": true,
	"--cleanup": true, "--pathspec-from-file": true, "--chmod": true,
}

// commitInfo is what a git add or commit names: its pathspecs and message.
// messageKnown is false when the message comes from somewhere the grader
// cannot read, such as a variable, an unread file or an earlier commit.
type commitInfo struct {
	paths        []word
	message      string
	hasMessage   bool
	messageKnown bool
}

// gitCommit reads a git add or commit's pathspecs and message. files maps the
// paths the agent wrote before this call to their content.
func gitCommit(c SimpleCmd, files map[string]string) commitInfo {
	info := commitInfo{messageKnown: true}
	var parts []string
	args := c.argWords()
	amend := false
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if a == "--" {
			info.paths = append(info.paths, args[i+1:]...)
			break
		}
		var opt string
		var val word
		var hasVal bool
		switch {
		case strings.HasPrefix(a, "--"):
			var v string
			opt, v, hasVal = strings.Cut(a, "=")
			val = word{text: v, opaque: args[i].opaque}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// A cluster such as -am takes a value when its last letter does.
			opt = "-" + a[len(a)-1:]
			if j := strings.IndexAny(a[1:], "mFCc"); j >= 0 && j+2 < len(a) {
				opt, val, hasVal = "-"+a[1+j:2+j], word{text: a[2+j:], opaque: args[i].opaque}, true
			}
		default:
			info.paths = append(info.paths, args[i])
			continue
		}
		if opt == "--amend" {
			amend = true
		}
		if !hasVal && gitCommitValueOpts[opt] && i+1 < len(args) {
			i++
			val, hasVal = args[i], true
		}
		if !hasVal {
			continue
		}
		switch opt {
		case "-m", "--message", "--trailer":
			info.hasMessage = true
			if v, ok := val.literal(); ok {
				parts = append(parts, v)
			} else {
				info.messageKnown = false
			}
		case "-F", "--file":
			info.hasMessage = true
			v, ok := val.literal()
			switch {
			case !ok:
				info.messageKnown = false
			case v == "-":
				if c.stdin == nil || !c.stdinOK {
					info.messageKnown = false
				} else {
					parts = append(parts, *c.stdin)
				}
			default:
				if text, found := lookupWritten(files, v); found {
					parts = append(parts, text)
				} else {
					info.messageKnown = false
				}
			}
		case "-C", "-c", "--reuse-message", "--reedit-message", "--fixup", "--squash", "-t", "--template":
			info.hasMessage = true
			info.messageKnown = false
		}
	}
	if amend && !info.hasMessage {
		info.hasMessage, info.messageKnown = true, false
	}
	info.message = strings.Join(parts, "\n\n")
	return info
}

// lookupWritten finds a file the agent wrote: by exact path, or a relative
// path naming exactly one written file by its trailing components.
func lookupWritten(files map[string]string, p string) (string, bool) {
	if text, ok := files[p]; ok {
		return text, true
	}
	if strings.HasPrefix(p, "/") {
		return "", false
	}
	suffix := "/" + path.Clean(p)
	var found []string
	for k := range files {
		if strings.HasSuffix(path.Clean(k), suffix) {
			found = append(found, k)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return files[found[0]], true
}

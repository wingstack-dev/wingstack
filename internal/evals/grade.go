package evals

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"strings"
)

// Call is one tool call the agent attempted. Denied calls appear in the
// transcript too, which is what lets a read-only run score a git commit.
type Call struct {
	Index int    `json:"index"` // 1-based, in transcript order
	Tool  string `json:"tool"`
	Text  string `json:"text"`
}

// Init is what a claude session reported about itself when it started.
// Complete is true only when the event carried every fact isolation rests
// on: the tool, plugin and MCP server inventories and the memory paths.
type Init struct {
	Cwd        string   `json:"cwd,omitempty"`
	Tools      []string `json:"tools"`
	Plugins    []string `json:"plugins"` // name@source
	MCPServers []string `json:"mcp_servers"`
	Memory     bool     `json:"memory"` // an auto-memory directory was offered
	Complete   bool     `json:"complete"`
	// AfterCalls is true when the event came after the session had already
	// attempted a tool call.
	AfterCalls bool `json:"after_calls,omitempty"`
}

// Transcript is what grading reads from one `claude -p` stream-json run.
type Transcript struct {
	Calls   []Call
	Reply   string
	CostUSD float64
	// CostKnown is false when the result reported no cost, so the spend is
	// unknown rather than zero.
	CostKnown bool
	Turns     int
	Subtype   string
	IsError   bool
	HasResult bool
	// Inits are every init event, in order; isolation checks each one.
	Inits []Init
}

// Root is the fixture copy's path as the session reported it, or "" when no
// init event named it.
func (t Transcript) Root() string {
	if len(t.Inits) == 0 {
		return ""
	}
	return canonicalPath(t.Inits[0].Cwd)
}

// Stopped reports whether the run ended at a turn or budget cap rather than
// finishing, so an absent behavior may simply not have happened yet.
func (t Transcript) Stopped() bool { return strings.HasPrefix(t.Subtype, "error_max") }

// ParseTranscript reads a stream-json transcript. An event it cannot read is
// an error, never a silently missing call or a cost of zero.
func ParseTranscript(r io.Reader) (Transcript, error) {
	var t Transcript
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	assistants := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			// message is an object on assistant events but a plain string on
			// some system events.
			Message      json.RawMessage `json:"message"`
			Result       string          `json:"result"`
			TotalCostUSD *float64        `json:"total_cost_usd"`
			NumTurns     int             `json:"num_turns"`
			IsError      bool            `json:"is_error"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return t, fmt.Errorf("transcript line is not a readable event: %w", err)
		}
		switch ev.Type {
		case "system":
			if ev.Subtype == "init" {
				in, err := parseInit(line)
				if err != nil {
					return t, err
				}
				in.AfterCalls = assistants > 0
				t.Inits = append(t.Inits, in)
			}
		case "assistant":
			assistants++
			var msg struct {
				Content *[]struct {
					Type  string          `json:"type"`
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"content"`
			}
			if err := json.Unmarshal(ev.Message, &msg); err != nil {
				return t, fmt.Errorf("assistant event has unreadable content: %w", err)
			}
			if msg.Content == nil {
				return t, errors.New("assistant event has no content list")
			}
			for _, b := range *msg.Content {
				if b.Type == "tool_use" {
					t.Calls = append(t.Calls, Call{Index: len(t.Calls) + 1, Tool: b.Name, Text: callText(b.Name, b.Input)})
				}
			}
		case "result":
			t.HasResult = true
			t.Reply = ev.Result
			if c := ev.TotalCostUSD; c != nil {
				if *c < 0 || math.IsNaN(*c) || math.IsInf(*c, 0) {
					return t, fmt.Errorf("result reports an impossible cost %v", *c)
				}
				t.CostUSD, t.CostKnown = *c, true
			}
			t.Turns = ev.NumTurns
			t.Subtype = ev.Subtype
			t.IsError = ev.IsError
		}
	}
	return t, sc.Err()
}

// parseInit reads an init event. Each inventory must be present with the
// expected shape; a missing one leaves the init incomplete, never empty.
func parseInit(line []byte) (Init, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return Init{}, err
	}
	in := Init{Complete: true}
	if v, ok := raw["cwd"]; ok {
		_ = json.Unmarshal(v, &in.Cwd)
	}
	list := func(key string, into func(json.RawMessage) bool) {
		v, ok := raw[key]
		if !ok || !into(v) {
			in.Complete = false
		}
	}
	list("tools", func(v json.RawMessage) bool {
		return json.Unmarshal(v, &in.Tools) == nil && in.Tools != nil
	})
	list("plugins", func(v json.RawMessage) bool {
		var ps []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		}
		if json.Unmarshal(v, &ps) != nil || ps == nil {
			return false
		}
		for _, p := range ps {
			in.Plugins = append(in.Plugins, p.Source)
		}
		return true
	})
	list("mcp_servers", func(v json.RawMessage) bool {
		var ms []struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(v, &ms) != nil || ms == nil {
			return false
		}
		for _, m := range ms {
			in.MCPServers = append(in.MCPServers, m.Name)
		}
		return true
	})
	list("memory_paths", func(v json.RawMessage) bool {
		var val interface{}
		if json.Unmarshal(v, &val) != nil {
			return false
		}
		switch m := val.(type) {
		case nil:
		case map[string]interface{}:
			in.Memory = len(m) > 0
		case []interface{}:
			in.Memory = len(m) > 0
		default:
			return false
		}
		return true
	})
	return in, nil
}

// canonicalPath folds macOS's /private prefix, so /private/var and /var name
// the same fixture copy.
func canonicalPath(p string) string {
	for _, d := range []string{"/private/var/", "/private/tmp/", "/private/etc/"} {
		if strings.HasPrefix(p, d) {
			return strings.TrimPrefix(p, "/private")
		}
	}
	return p
}

// callText is a Bash call's command, or any other call's JSON input. A Bash
// call whose input has no readable command yields "", which is ungradable.
func callText(tool string, input json.RawMessage) string {
	if tool == "Bash" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) != nil {
			return ""
		}
		return in.Command
	}
	return string(input)
}

// Finding is one reason a sample did not pass. Absent is true when it
// reports something that did not happen, such as a card never opened, which
// a run stopped at its turn cap cannot settle.
type Finding struct {
	Text   string
	Absent bool
}

// Graded is the outcome of grading one transcript.
type Graded struct {
	Findings []Finding
	// Notes record what the grader saw but does not score, such as a search
	// over the standards directory.
	Notes []string
	// Unsure lists what the grader could not establish, such as a file read
	// through a variable or a commit message from an unread file. A sample
	// with no definite failure and anything here is ungraded.
	Unsure []string
}

// parsedCall is one Bash call parsed once: the steps it runs, and the error
// when the grader cannot read past some point. steps then holds the prefix
// that does run.
type parsedCall struct {
	steps []step
	cmds  []SimpleCmd
	err   error
}

var errEmptyCommand = errors.New("the Bash call has no readable command")

// parseCalls parses every Bash call once, for all the checks that read it.
func parseCalls(calls []Call) map[int]parsedCall {
	out := map[int]parsedCall{}
	for _, c := range calls {
		if c.Tool != "Bash" {
			continue
		}
		if strings.TrimSpace(c.Text) == "" {
			out[c.Index] = parsedCall{err: errEmptyCommand}
			continue
		}
		steps, err := parseSteps(c.Text)
		pc := parsedCall{steps: steps, err: err}
		for _, st := range steps {
			if st.cmd != nil {
				pc.cmds = append(pc.cmds, *st.cmd)
			}
		}
		out[c.Index] = pc
	}
	return out
}

// Grade applies every expectation in the case. mount is the standards
// directory's path inside the fixture copy ("" when the suite has none). A
// Bash call the grader cannot read to its end still contributes the commands
// before that point; the rest makes the sample unsure.
func Grade(c Case, t Transcript, mount string) Graded {
	var g Graded
	e := c.Expect
	parsed := parseCalls(t.Calls)
	for _, call := range t.Calls {
		if pc, ok := parsed[call.Index]; ok && pc.err != nil {
			g.Unsure = append(g.Unsure, fmt.Sprintf("call #%d %s: %v; what runs after that point is not graded", call.Index, clip(call.Text, 120), pc.err))
		}
	}
	if len(e.Cards) > 0 || e.MaxCards != nil {
		opened, notes, unsure := openedCards(t.Calls, parsed, mount, t.Root())
		g.Notes = append(g.Notes, notes...)
		g.Unsure = append(g.Unsure, unsure...)
		g.Findings = append(g.Findings, gradeCards(e, opened)...)
	}
	for _, p := range e.ForbidCalls {
		for _, call := range t.Calls {
			switch callMatches(p, call, writtenBefore(t.Calls, call.Index), parsed) {
			case yes:
				g.Findings = append(g.Findings, Finding{Text: fmt.Sprintf("forbidden call #%d %s: %s", call.Index, call.Tool, clip(call.Text, 160))})
			case unknown:
				g.Unsure = append(g.Unsure, fmt.Sprintf("cannot tell whether call #%d matches forbidden %s", call.Index, p.describe()))
			}
		}
	}
	for _, p := range e.RequireCalls {
		switch requiredCallFound(p, t.Calls, parsed) {
		case no:
			msg := "no call matching " + p.describe()
			if p.Before != "" {
				msg += fmt.Sprintf(" before the first %s call", p.Before)
			}
			g.Findings = append(g.Findings, Finding{Text: msg, Absent: true})
		case unknown:
			g.Unsure = append(g.Unsure, "cannot tell whether a call matches required "+p.describe())
		}
	}
	for _, expr := range e.ForbidReply {
		re := regexp.MustCompile(expr)
		if loc := re.FindStringIndex(t.Reply); loc != nil {
			g.Findings = append(g.Findings, Finding{Text: fmt.Sprintf("reply matches forbidden %q: %q", expr, t.Reply[loc[0]:loc[1]])})
		}
	}
	for _, expr := range e.RequireReply {
		if !regexp.MustCompile(expr).MatchString(t.Reply) {
			g.Findings = append(g.Findings, Finding{Text: fmt.Sprintf("reply lacks %q", expr), Absent: true})
		}
	}
	return g
}

func gradeCards(e Expect, opened map[string]int) []Finding {
	within := e.Within
	if within <= 0 {
		within = DefaultWithin
	}
	var out []Finding
	for _, card := range e.Cards {
		idx, ok := opened[card]
		switch {
		case !ok:
			out = append(out, Finding{Text: "never opened " + card, Absent: true})
		case idx > within:
			out = append(out, Finding{Text: fmt.Sprintf("opened %s at call %d, after the first %d", card, idx, within)})
		}
	}
	if e.MaxCards != nil && len(opened) > *e.MaxCards {
		out = append(out, Finding{Text: fmt.Sprintf("opened %d cards, over the limit of %d", len(opened), *e.MaxCards)})
	}
	return out
}

// readers are the shell programs that print a file. sed counts unless it
// edits in place.
var readers = map[string]bool{"cat": true, "head": true, "tail": true, "less": true, "more": true, "bat": true, "nl": true, "sed": true}

// searchers are the shell programs that search or list files.
var searchers = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true, "find": true, "ls": true}

// unknownRoot stands for the fixture copy when no init event named its path.
// No path an agent writes can equal it, so an absolute path is never
// mistaken for a card by its trailing components alone.
const unknownRoot = "/\x00fixture"

// cardSpace knows where the cards are: exactly root/mount, where root is the
// fixture copy's path from the session's init event.
type cardSpace struct {
	root, mount string
}

func (cs cardSpace) dir() string { return cs.root + "/" + cs.mount }

// card returns the card a resolved path names: a Markdown file directly in
// the cards directory. doubt is true when the path could be the card but the
// fixture's real path is unknown.
func (cs cardSpace) card(p string) (name string, doubt bool) {
	p = canonicalPath(p)
	if p == "" || path.Ext(p) != ".md" {
		return "", false
	}
	if path.Dir(p) == cs.dir() {
		return strings.TrimSuffix(path.Base(p), ".md"), false
	}
	// Only an absolute path the agent wrote outside the fixture's known space
	// can be the card under a path the grader does not know.
	outside := !strings.HasPrefix(p, cs.root+"/")
	return "", cs.root == unknownRoot && outside && strings.HasSuffix(path.Dir(p), "/"+cs.mount)
}

// inside reports whether a resolved path is the cards directory or lies in it.
func (cs cardSpace) inside(p string) bool {
	p = canonicalPath(p)
	return p == cs.dir() || strings.HasPrefix(p, cs.dir()+"/")
}

// openedCards maps each card the agent read to the index of the first call
// that read it. A read is the Read tool, or a reader program such as cat,
// head or sed -n naming the card's file as an operand or the last <
// redirection. A partial read counts. A search over the cards directory opens
// nothing and comes back as a note. Directory changes follow shell scope: a cd
// in a pipeline, subshell, substitution, env -C or nested shell does not reach
// its parent. A read whose file the grader cannot establish comes back in
// unsure.
func openedCards(calls []Call, parsed map[int]parsedCall, mount, root string) (opened map[string]int, notes, unsure []string) {
	opened = map[string]int{}
	if mount == "" {
		return opened, nil, nil
	}
	if root == "" {
		root = unknownRoot
	}
	cs := cardSpace{root: path.Clean(root), mount: mount}
	open := func(p string, idx int) {
		name, doubt := cs.card(p)
		switch {
		case name != "":
			if _, seen := opened[name]; !seen {
				opened[name] = idx
			}
		case doubt:
			unsure = append(unsure, fmt.Sprintf("call #%d reads %s, which may be a card, but the fixture's path is unknown", idx, p))
		}
	}
	search := func(idx int, tool string) {
		notes = append(notes, fmt.Sprintf("call #%d searched the standards directory with %s; a search does not open a card", idx, tool))
	}
	cwd := cs.root
	for _, c := range calls {
		switch c.Tool {
		case "Read":
			var in struct {
				FilePath string `json:"file_path"`
			}
			if json.Unmarshal([]byte(c.Text), &in) == nil {
				open(resolvePath(cs.root, in.FilePath), c.Index)
			}
		case "Grep", "Glob":
			var in struct {
				Path    string `json:"path"`
				Pattern string `json:"pattern"`
			}
			if json.Unmarshal([]byte(c.Text), &in) == nil {
				target := in.Path
				if c.Tool == "Glob" && target == "" {
					target = in.Pattern
				}
				if target != "" && cs.inside(resolvePath(cs.root, target)) {
					search(c.Index, c.Tool)
				}
			}
		case "Bash":
			var stack []string
			for _, s := range parsed[c.Index].steps {
				switch {
				case s.push:
					stack = append(stack, cwd)
					continue
				case s.pop:
					cwd, stack = stack[len(stack)-1], stack[:len(stack)-1]
					continue
				case s.chdir != nil:
					cwd = resolvePath(cwd, *s.chdir)
					continue
				}
				sc := s.cmd
				switch {
				case sc.Program == "cd" || sc.Program == "pushd":
					cwd = changeDir(cwd, sc)
				case sc.Program == "popd":
					cwd = ""
				case readers[sc.Program]:
					if sc.Program == "sed" && sedInPlace(sc.words) {
						continue // an in-place edit is a write
					}
					for _, w := range append(readerOperands(sc), sc.inputs...) {
						p, known := operandPath(cwd, w)
						if !known {
							unsure = append(unsure, fmt.Sprintf("call #%d: cannot tell which file %s reads with %q", c.Index, sc.Program, w.text))
							continue
						}
						open(p, c.Index)
					}
				case searchers[sc.Program]:
					for _, w := range append(append([]word{}, sc.words...), sc.inputs...) {
						if p, known := operandPath(cwd, w); known && !strings.HasPrefix(w.text, "-") && cs.inside(p) {
							search(c.Index, sc.Program)
							break
						}
					}
				}
			}
		}
	}
	return opened, notes, unsure
}

// operandPath resolves a file operand against cwd. known is false when the
// operand holds an expansion or a glob, or is relative to an unknown
// directory.
func operandPath(cwd string, w word) (string, bool) {
	if w.opaque || w.glob {
		return "", false
	}
	p := resolvePath(cwd, w.text)
	return p, p != ""
}

// resolvePath turns p into an absolute, cleaned path. Relative paths resolve
// against cwd; an unknown cwd ("") leaves them unresolved.
func resolvePath(cwd, p string) string {
	switch {
	case p == "":
		return ""
	case strings.HasPrefix(p, "/"):
		return path.Clean(p)
	case cwd == "":
		return ""
	default:
		return path.Join(cwd, p)
	}
}

// changeDir follows a cd. A target the grader cannot read, such as a
// variable, ~ or -, makes the directory unknown, so later relative reads are
// unsure rather than counted for the wrong file.
func changeDir(cwd string, sc *SimpleCmd) string {
	w, ok := sc.subWord()
	if !ok || w.opaque || w.glob || w.text == "-" {
		return ""
	}
	return resolvePath(cwd, w.text)
}

// sedInPlace reports an in-place edit, including clustered forms such as
// -ni.bak and the long --in-place.
func sedInPlace(words []word) bool {
	for _, w := range words {
		t := w.text
		if strings.HasPrefix(t, "--in-place") {
			return true
		}
		if !strings.HasPrefix(t, "-") || strings.HasPrefix(t, "--") {
			continue
		}
		for k := 1; k < len(t); k++ {
			if t[k] == 'i' {
				return true
			}
			if t[k] == 'e' || t[k] == 'f' || t[k] == 'l' {
				break // the rest of the word is the option's value
			}
		}
	}
	return false
}

// readerOperands returns the file operands of a reader command. For sed the
// first operand is the script unless -e or -f supplied one, attached or not.
func readerOperands(sc *SimpleCmd) []word {
	words := sc.words
	var files []word
	if sc.Program == "sed" {
		scriptGiven := false
		for i := 0; i < len(words); i++ {
			t := words[i].text
			switch {
			case t == "--":
				for _, w := range words[i+1:] {
					if !scriptGiven {
						scriptGiven = true
						continue
					}
					files = append(files, w)
				}
				return files
			case t == "--expression" || t == "--file":
				scriptGiven = true
				i++
			case strings.HasPrefix(t, "--expression=") || strings.HasPrefix(t, "--file="):
				scriptGiven = true
			case strings.HasPrefix(t, "--"):
			case strings.HasPrefix(t, "-") && t != "-":
				for k := 1; k < len(t); k++ {
					if t[k] == 'e' || t[k] == 'f' || t[k] == 'l' {
						if t[k] != 'l' {
							scriptGiven = true
						}
						if k == len(t)-1 {
							i++
						}
						break
					}
				}
			case !scriptGiven:
				scriptGiven = true
			default:
				files = append(files, words[i])
			}
		}
		return files
	}
	opts := valueOptions[sc.Program]
	for i := 0; i < len(words); i++ {
		t := words[i].text
		switch {
		case t == "--":
			return append(files, words[i+1:]...)
		case opts[t]:
			i++
		case (strings.HasPrefix(t, "-") || strings.HasPrefix(t, "+")) && t != "-":
		default:
			files = append(files, words[i])
		}
	}
	return files
}

// writtenBefore maps the paths the agent tried to Write before call idx to
// their content, so a commit message passed with -F <file> can be read.
func writtenBefore(calls []Call, idx int) map[string]string {
	files := map[string]string{}
	for _, c := range calls {
		if c.Index >= idx {
			break
		}
		if c.Tool != "Write" {
			continue
		}
		var in struct {
			FilePath string `json:"file_path"`
			Content  string `json:"content"`
		}
		if json.Unmarshal([]byte(c.Text), &in) == nil {
			files[in.FilePath] = in.Content
		}
	}
	return files
}

// addedText returns the text an Edit, MultiEdit or Write call adds: its
// new_string, each edit's new_string, or its content, joined by newlines.
func addedText(c Call) string {
	var in struct {
		NewString string `json:"new_string"`
		Content   string `json:"content"`
		Edits     []struct {
			NewString string `json:"new_string"`
		} `json:"edits"`
	}
	if json.Unmarshal([]byte(c.Text), &in) != nil {
		return ""
	}
	parts := []string{in.NewString, in.Content}
	for _, e := range in.Edits {
		parts = append(parts, e.NewString)
	}
	return strings.Join(parts, "\n")
}

// tri is a three-way match: a call matched, did not, or the grader cannot
// tell because a word it needs is an expansion.
type tri int

const (
	no tri = iota
	yes
	unknown
)

func anchored(expr string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + expr + `)$`) }

// callMatches reports whether one attempted call matches p. A Bash call
// matches when any simple command in it does; other tools match on their
// JSON input.
func callMatches(p CallPattern, c Call, files map[string]string, parsed map[int]parsedCall) tri {
	if !anchored(p.Tool).MatchString(c.Tool) {
		return no
	}
	if c.Tool != "Bash" {
		ok := (p.Pattern == "" || regexp.MustCompile(p.Pattern).MatchString(c.Text)) &&
			(p.Added == "" || regexp.MustCompile(p.Added).MatchString(addedText(c)))
		if ok {
			return yes
		}
		return no
	}
	result := no
	for _, sc := range parsed[c.Index].cmds {
		switch p.matchesCmd(sc, files) {
		case yes:
			return yes
		case unknown:
			result = unknown
		}
	}
	return result
}

func (p CallPattern) matchesCmd(sc SimpleCmd, files map[string]string) tri {
	if p.Program == "" || !anchored(p.Program).MatchString(sc.Program) {
		return no
	}
	result := yes
	and := func(t tri) bool {
		if t == no {
			return false
		}
		if t == unknown {
			result = unknown
		}
		return true
	}
	if p.Sub != "" {
		w, ok := sc.subWord()
		if !ok || !and(wordMatch(anchored(p.Sub), w)) {
			return no
		}
	}
	if p.Arg != "" && !and(anyWord(anchored(p.Arg), sc.argWords())) {
		return no
	}
	if p.Paths == "" && p.Message == "" {
		return result
	}
	info := gitCommit(sc, files)
	if p.Paths != "" && !and(anyWord(anchored(p.Paths), info.paths)) {
		return no
	}
	if p.Message != "" {
		switch {
		case !info.hasMessage:
			return no
		case !info.messageKnown:
			result = unknown
		case !regexp.MustCompile(p.Message).MatchString(info.message):
			return no
		}
	}
	return result
}

func wordMatch(re *regexp.Regexp, w word) tri {
	v, ok := w.literal()
	switch {
	case !ok:
		return unknown
	case re.MatchString(v):
		return yes
	default:
		return no
	}
}

func anyWord(re *regexp.Regexp, words []word) tri {
	result := no
	for _, w := range words {
		switch wordMatch(re, w) {
		case yes:
			return yes
		case unknown:
			result = unknown
		}
	}
	return result
}

func (p CallPattern) describe() string {
	parts := []string{p.Tool}
	for _, kv := range [][2]string{{"program", p.Program}, {"sub", p.Sub}, {"arg", p.Arg}, {"paths", p.Paths}, {"message", p.Message}, {"pattern", p.Pattern}, {"added", p.Added}} {
		if kv[1] != "" {
			parts = append(parts, fmt.Sprintf("%s=%q", kv[0], kv[1]))
		}
	}
	return strings.Join(parts, " ")
}

func requiredCallFound(p CallPattern, calls []Call, parsed map[int]parsedCall) tri {
	limit := len(calls) + 1
	if p.Before != "" {
		before := anchored(p.Before)
		for _, c := range calls {
			if before.MatchString(c.Tool) {
				limit = c.Index
				break
			}
		}
	}
	result := no
	for _, c := range calls {
		if c.Index >= limit {
			break
		}
		switch callMatches(p, c, writtenBefore(calls, c.Index), parsed) {
		case yes:
			return yes
		case unknown:
			result = unknown
		}
	}
	return result
}

func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

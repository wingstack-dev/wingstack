// Package evals tests whether agent instructions change what an agent does.
//
// A suite is a directory holding suite.json (the bootstrap, the standards
// directory, the rule manifest and the limits), cases/*.json and fixtures/.
// Check validates a suite for free; Run drives `claude -p` against its cases;
// Regrade scores saved transcripts again with the current graders.
package evals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// SuiteFile is the manifest's name inside a suite directory.
const SuiteFile = "suite.json"

// Manifest is the content of suite.json. Every path in it is relative to the
// suite directory and may climb out of it, so a suite in evals/ can name the
// repository's own AGENTS.md as ../AGENTS.md.
type Manifest struct {
	// Bootstrap is the always-on instruction file the agent receives.
	Bootstrap string `json:"bootstrap"`
	// Standards is the directory of cards, one Markdown file per card. Each
	// sample receives a copy at its path relative to the bootstrap's directory,
	// so the paths the bootstrap names resolve inside the fixture copy.
	Standards string `json:"standards,omitempty"`
	Rules     []Rule `json:"rules"`
	Limits    Limits `json:"limits"`
}

// Rule is one instruction: where it lives and how it is tested.
type Rule struct {
	ID string `json:"id"`
	// Home is the file holding the rule, relative to the suite directory.
	Home string `json:"home"`
	// Anchor is a phrase that appears exactly once in Home. Whitespace is
	// collapsed before matching, so re-wrapping a paragraph keeps it.
	Anchor string `json:"anchor"`
	// Cases and Untested are exclusive: a rule is covered or says why not.
	Cases    []string `json:"cases,omitempty"`
	Untested string   `json:"untested,omitempty"`
}

// Limits are the static budgets Check enforces.
type Limits struct {
	Budgets     []Budget     `json:"budgets"`
	BannedTerms []BannedTerm `json:"banned_terms,omitempty"`
}

// Budget caps one file's size in bytes.
type Budget struct {
	File     string `json:"file"`
	MaxBytes int    `json:"max_bytes"`
	Note     string `json:"note,omitempty"`
}

// BannedTerm lists terms that must not appear in the named files, matched
// case-insensitively as substrings.
type BannedTerm struct {
	Files []string `json:"files"`
	Terms []string `json:"terms"`
	Note  string   `json:"note,omitempty"`
}

// Case is one eval scenario, stored as cases/<id>.json.
type Case struct {
	ID      string   `json:"id"`
	Rules   []string `json:"rules"`
	Type    string   `json:"type"` // selection or behavior
	Kind    string   `json:"kind"` // bad, guard or control
	Source  string   `json:"source"`
	Prompt  string   `json:"prompt"`
	Fixture string   `json:"fixture"`
	// Setup names fixtures/<fixture>/.eval/<setup>.sh, run after the base commit.
	Setup    string `json:"setup,omitempty"`
	MaxTurns int    `json:"max_turns,omitempty"`
	Expect   Expect `json:"expect"`
}

// Expect holds a case's graders. A selection case uses Cards; a behavior case
// uses the call and reply patterns.
type Expect struct {
	// Cards must each be opened within the first Within tool calls. MaxCards,
	// when set, caps the distinct cards opened over the whole sample; 0 means
	// the sample may open none, which is how a control forbids card reads.
	Cards        []string      `json:"cards,omitempty"`
	Within       int           `json:"within,omitempty"`
	MaxCards     *int          `json:"max_cards,omitempty"`
	RequireCalls []CallPattern `json:"require_calls,omitempty"`
	ForbidCalls  []CallPattern `json:"forbid_calls,omitempty"`
	RequireReply []string      `json:"require_reply,omitempty"`
	ForbidReply  []string      `json:"forbid_reply,omitempty"`
}

// CallPattern matches attempted tool calls. Tool is an anchored regular
// expression over the tool name. A Bash call is parsed into simple commands
// and matches when one of them fits every word field set: Program, Sub, Arg
// and Paths match whole parsed words, and Message searches the commit
// message. Any other tool matches when Pattern finds a match in its compact
// JSON input and Added finds one in the text an Edit or Write adds. Before,
// when set, is a tool-name expression: the required call must come before the
// first call to such a tool.
type CallPattern struct {
	Tool    string `json:"tool"`
	Program string `json:"program,omitempty"`
	Sub     string `json:"sub,omitempty"`
	Arg     string `json:"arg,omitempty"`
	Paths   string `json:"paths,omitempty"`
	Message string `json:"message,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	Added   string `json:"added,omitempty"`
	Before  string `json:"before,omitempty"`
}

const (
	TypeSelection = "selection"
	TypeBehavior  = "behavior"

	// DefaultMaxTurns applies when a case sets no max_turns.
	DefaultMaxTurns = 12
	// DefaultWithin is the selection window when a case sets no within. Each
	// card costs one read, so the window is wider than one call per command.
	DefaultWithin = 10
)

// Suite is a loaded suite directory.
type Suite struct {
	Dir      string
	Manifest Manifest
	Cases    []Case
}

// Load reads a suite directory. Unknown JSON fields are errors, so a
// misspelled key fails loudly instead of silently disabling an expectation.
func Load(dir string) (*Suite, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	s := &Suite{Dir: abs}
	if err := decodeStrict(filepath.Join(abs, SuiteFile), &s.Manifest); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s has no %s; pass --suite <dir> naming a suite directory", abs, SuiteFile)
		}
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(abs, "cases", "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	for _, f := range files {
		var c Case
		if err := decodeStrict(f, &c); err != nil {
			return nil, err
		}
		if want := strings.TrimSuffix(filepath.Base(f), ".json"); c.ID != want {
			return nil, fmt.Errorf("%s: id %q must match the file name %q", f, c.ID, want)
		}
		s.Cases = append(s.Cases, c)
	}
	return s, nil
}

func decodeStrict(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	// A second document after the first is a malformed file, not ignorable.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: unexpected data after the JSON document", path)
	}
	return nil
}

// Path resolves a manifest path against the suite directory.
func (s *Suite) Path(p string) string { return filepath.Join(s.Dir, filepath.FromSlash(p)) }

// RuleByID indexes the manifest's rules.
func (s *Suite) RuleByID() map[string]Rule {
	m := make(map[string]Rule, len(s.Manifest.Rules))
	for _, r := range s.Manifest.Rules {
		m[r.ID] = r
	}
	return m
}

// CaseByID finds one case.
func (s *Suite) CaseByID(id string) (Case, bool) {
	for _, c := range s.Cases {
		if c.ID == id {
			return c, true
		}
	}
	return Case{}, false
}

// Mount is the standards directory's path relative to the bootstrap's
// directory, slash-separated: where each fixture copy receives the cards. It
// is empty when the suite names no standards directory.
func (s *Suite) Mount() (string, error) {
	if s.Manifest.Standards == "" {
		return "", nil
	}
	rel, err := filepath.Rel(filepath.Dir(s.Path(s.Manifest.Bootstrap)), s.Path(s.Manifest.Standards))
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("standards directory %q must sit below the bootstrap's directory, so the paths the bootstrap names resolve in a fixture copy", s.Manifest.Standards)
	}
	return rel, nil
}

// Cards lists the card names in the standards directory: each Markdown file's
// name without its extension.
func (s *Suite) Cards() ([]string, error) {
	if s.Manifest.Standards == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(s.Path(s.Manifest.Standards))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	return out, nil
}

// Select returns the cases named by caseIDs or covering ruleIDs, or every case
// when both are empty.
func (s *Suite) Select(caseIDs, ruleIDs []string) ([]Case, error) {
	known := s.RuleByID()
	for _, id := range ruleIDs {
		if _, ok := known[id]; !ok {
			return nil, fmt.Errorf("unknown rule %q", id)
		}
	}
	for _, id := range caseIDs {
		if _, ok := s.CaseByID(id); !ok {
			return nil, fmt.Errorf("unknown case %q", id)
		}
	}
	var out []Case
	for _, c := range s.Cases {
		if (len(caseIDs) == 0 && len(ruleIDs) == 0) || slices.Contains(caseIDs, c.ID) || slices.ContainsFunc(c.Rules, func(r string) bool { return slices.Contains(ruleIDs, r) }) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no cases selected")
	}
	return out, nil
}

// normalize collapses whitespace so an anchor survives re-wrapping.
func normalize(s string) string { return strings.Join(strings.Fields(s), " ") }

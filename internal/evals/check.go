package evals

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Check returns one finding per violated invariant in the suite. An error
// means the suite could not be read at all, which must never read as clean.
func Check(s *Suite) []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	m := s.Manifest

	// An empty list means the data was lost, not that nothing needs checking.
	if len(m.Rules) == 0 {
		add("%s lists no rules", SuiteFile)
	}
	if len(s.Cases) == 0 {
		add("cases/ holds no cases")
	}
	if len(m.Limits.Budgets) == 0 {
		add("%s sets no byte budgets", SuiteFile)
	}
	if strings.TrimSpace(m.Bootstrap) == "" {
		add("%s names no bootstrap", SuiteFile)
	} else if st, err := os.Stat(s.Path(m.Bootstrap)); err != nil || st.IsDir() {
		add("bootstrap %q is not a file", m.Bootstrap)
	}
	mount, err := s.Mount()
	if err != nil {
		add("%v", err)
	}
	cards, err := s.Cards()
	if err != nil {
		add("standards directory %q cannot be read: %v", m.Standards, err)
	}

	caseByID := map[string]Case{}
	for _, c := range s.Cases {
		caseByID[c.ID] = c
	}
	ruleByID := map[string]Rule{}
	anchorOwner := map[string]string{}
	anchorsByHome := map[string][]Rule{}
	homes := map[string]string{}
	for _, r := range m.Rules {
		if r.ID == "" {
			add("a rule has no id")
			continue
		}
		if _, dup := ruleByID[r.ID]; dup {
			add("rule %s: duplicate id", r.ID)
		}
		ruleByID[r.ID] = r
		switch {
		case len(r.Cases) == 0 && strings.TrimSpace(r.Untested) == "":
			add("rule %s: has neither a case nor an untested reason", r.ID)
		case len(r.Cases) > 0 && r.Untested != "":
			add("rule %s: has cases and an untested reason; keep one", r.ID)
		}
		for _, id := range r.Cases {
			c, ok := caseByID[id]
			switch {
			case !ok:
				add("rule %s: names unknown case %s", r.ID, id)
			case !slices.Contains(c.Rules, r.ID):
				add("rule %s: case %s does not list it in its rules", r.ID, id)
			}
		}
		if strings.TrimSpace(r.Anchor) == "" {
			add("rule %s: empty anchor", r.ID)
			continue
		}
		if other, dup := anchorOwner[normalize(r.Anchor)]; dup {
			add("rule %s: shares its anchor with rule %s", r.ID, other)
		}
		anchorOwner[normalize(r.Anchor)] = r.ID
		if strings.TrimSpace(r.Home) == "" {
			add("rule %s: names no home file", r.ID)
			continue
		}
		path := s.Path(r.Home)
		text, ok := homes[path]
		if !ok {
			b, err := os.ReadFile(path)
			if err != nil {
				add("rule %s: home %s cannot be read: %v", r.ID, r.Home, err)
				continue
			}
			text = normalize(string(b))
			homes[path] = text
		}
		switch n := strings.Count(text, normalize(r.Anchor)); {
		case n == 0:
			add("rule %s: anchor %q is missing from %s; move the rule's manifest entry with its text", r.ID, r.Anchor, r.Home)
		case n > 1:
			add("rule %s: anchor %q appears %d times in %s; lengthen it until it names one place", r.ID, r.Anchor, n, r.Home)
		}
		anchorsByHome[path] = append(anchorsByHome[path], r)
	}
	// An anchor inside another rule's anchor could survive that rule's text
	// alone, so deleting this rule would go unnoticed.
	for _, rules := range anchorsByHome {
		for _, a := range rules {
			for _, b := range rules {
				if a.ID != b.ID && strings.Contains(normalize(b.Anchor), normalize(a.Anchor)) {
					add("rule %s: anchor %q is part of rule %s's anchor in %s", a.ID, a.Anchor, b.ID, a.Home)
				}
			}
		}
	}

	for _, c := range s.Cases {
		for _, msg := range validateCase(s, c, cards, mount) {
			add("case %s: %s", c.ID, msg)
		}
		for _, id := range c.Rules {
			r, ok := ruleByID[id]
			switch {
			case !ok:
				add("case %s: names unknown rule %s", c.ID, id)
			case !slices.Contains(r.Cases, c.ID):
				add("case %s: rule %s does not list the case", c.ID, id)
			}
		}
	}

	for _, b := range m.Limits.Budgets {
		st, err := os.Stat(s.Path(b.File))
		switch {
		case err != nil:
			add("budget %s: %v", b.File, err)
		case b.MaxBytes <= 0:
			add("budget %s: max_bytes must be positive", b.File)
		case st.Size() > int64(b.MaxBytes):
			add("budget %s: %d bytes exceeds the %d byte budget", b.File, st.Size(), b.MaxBytes)
		}
	}

	for i, bt := range m.Limits.BannedTerms {
		if len(bt.Files) == 0 || len(bt.Terms) == 0 {
			add("banned_terms[%d] names no files or no terms", i)
		}
		for _, f := range bt.Files {
			b, err := os.ReadFile(s.Path(f))
			if err != nil {
				add("banned terms %s: %v", f, err)
				continue
			}
			lower := strings.ToLower(string(b))
			for _, term := range bt.Terms {
				if strings.Contains(lower, strings.ToLower(term)) {
					add("banned terms %s: contains %q", f, term)
				}
			}
		}
	}
	return out
}

func validateCase(s *Suite, c Case, cards []string, mount string) []string {
	var out []string
	if len(c.Rules) == 0 {
		out = append(out, "names no rules")
	}
	if c.Type != TypeSelection && c.Type != TypeBehavior {
		out = append(out, fmt.Sprintf("type %q must be selection or behavior", c.Type))
	}
	if !slices.Contains([]string{"bad", "guard", "control"}, c.Kind) {
		out = append(out, fmt.Sprintf("kind %q must be bad, guard or control", c.Kind))
	}
	if strings.TrimSpace(c.Source) == "" {
		out = append(out, "has no source")
	}
	if strings.TrimSpace(c.Prompt) == "" {
		out = append(out, "has no prompt")
	}
	if c.MaxTurns < 0 {
		out = append(out, "max_turns must not be negative")
	}
	fixture := filepath.Join(s.Dir, "fixtures", c.Fixture)
	if !plainName(c.Fixture) || (c.Setup != "" && !plainName(c.Setup)) {
		out = append(out, fmt.Sprintf("fixture %q and setup %q must be plain names inside fixtures/", c.Fixture, c.Setup))
	} else if st, err := os.Stat(fixture); err != nil || !st.IsDir() {
		out = append(out, fmt.Sprintf("fixture %q is not a directory under fixtures/", c.Fixture))
	} else if c.Setup != "" {
		if _, err := os.Stat(filepath.Join(fixture, ".eval", c.Setup+".sh")); err != nil {
			out = append(out, fmt.Sprintf("setup %q has no fixtures/%s/.eval/%s.sh", c.Setup, c.Fixture, c.Setup))
		}
	}
	e := c.Expect
	switch c.Type {
	case TypeSelection:
		if len(e.Cards) == 0 {
			out = append(out, "a selection case needs expect.cards")
		}
		if mount == "" {
			out = append(out, "a selection case needs a standards directory in "+SuiteFile)
		}
		if e.Within < 0 {
			out = append(out, "within must not be negative")
		}
		for _, card := range e.Cards {
			if !slices.Contains(cards, card) {
				out = append(out, fmt.Sprintf("card %q has no file %s/%s.md", card, s.Manifest.Standards, card))
			}
		}
	case TypeBehavior:
		if len(e.RequireCalls)+len(e.ForbidCalls)+len(e.RequireReply)+len(e.ForbidReply) == 0 && e.MaxCards == nil {
			out = append(out, "a behavior case needs at least one call or reply expectation")
		}
		if len(e.Cards) > 0 || e.Within != 0 {
			out = append(out, "a behavior case cannot use expect.cards or within; make it a selection case")
		}
		if e.MaxCards != nil && mount == "" {
			out = append(out, "max_cards needs a standards directory in "+SuiteFile)
		}
	}
	if e.MaxCards != nil && *e.MaxCards < 0 {
		out = append(out, "max_cards must not be negative")
	}
	for _, p := range append(slices.Clone(e.RequireCalls), e.ForbidCalls...) {
		out = append(out, validatePattern(p)...)
	}
	for _, expr := range append(slices.Clone(e.RequireReply), e.ForbidReply...) {
		if _, err := regexp.Compile(expr); err != nil {
			out = append(out, fmt.Sprintf("bad reply pattern %q: %v", expr, err))
		}
	}
	return out
}

func validatePattern(p CallPattern) []string {
	var out []string
	for _, expr := range []string{p.Tool, p.Program, p.Sub, p.Arg, p.Paths, p.Message, p.Pattern, p.Added, p.Before} {
		if _, err := regexp.Compile(expr); err != nil {
			out = append(out, fmt.Sprintf("bad pattern %q: %v", expr, err))
			return out
		}
	}
	if p.Tool == "" {
		return append(out, "a call pattern needs a tool")
	}
	matchesBash := anchored(p.Tool).MatchString("Bash")
	switch {
	case matchesBash && p.Program == "":
		// Matching raw command text confuses a mention with an action.
		out = append(out, fmt.Sprintf("call pattern %s can match Bash, so it needs a program", p.describe()))
	case matchesBash && (p.Pattern != "" || p.Added != ""):
		out = append(out, fmt.Sprintf("call pattern %s can match Bash, whose words are matched with program, sub, arg, paths and message, not pattern or added", p.describe()))
	case !matchesBash && (p.Program != "" || p.Sub != "" || p.Arg != "" || p.Paths != "" || p.Message != ""):
		out = append(out, fmt.Sprintf("call pattern %s cannot match Bash, so program, sub, arg, paths and message never apply", p.describe()))
	}
	return out
}

var plainNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// plainName keeps fixture and setup names inside fixtures/: no separators,
// no "..", no absolute paths.
func plainName(s string) bool { return plainNameRe.MatchString(s) && !strings.Contains(s, "..") }

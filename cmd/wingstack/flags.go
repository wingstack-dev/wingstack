package main

import (
	"fmt"
	"strings"
)

// Output modes. Every command accepts -o/--output in any position.
const (
	modePretty = "pretty"
	modeJSON   = "json"
	modePlain  = "plain"
)

func parseMode(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case modePretty:
		return modePretty, nil
	case modeJSON:
		return modeJSON, nil
	case modePlain:
		return modePlain, nil
	}
	return "", fmt.Errorf("unknown output format %q; valid formats: pretty, json, plain", s)
}

// flagSet names a command's flags by every spelling it accepts, without
// dashes: "o" and "output" may point at the same variable.
type flagSet struct {
	strings map[string]*string
	bools   map[string]*bool
	lists   map[string]*[]string
}

// extractFlags pulls the flags out of args in any position, in -x, --x and
// --x=value forms, and returns the remaining words in order. Everything after
// a bare -- is returned untouched. An unknown flag, a missing value or an
// invalid output mode is an error. A list flag is repeatable and splits its
// value on commas.
func extractFlags(args []string, fs flagSet) (rest []string, err error) {
	sawOutput := false
scan:
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break scan
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			rest = append(rest, a)
			continue
		}
		key, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if p, ok := fs.bools[key]; ok {
			switch {
			case !hasVal:
				*p = true
			case val == "true":
				*p = true
			case val == "false":
				*p = false
			default:
				return nil, fmt.Errorf("flag %s takes true or false, got %q", a, val)
			}
			continue
		}
		sp, isString := fs.strings[key]
		lp, isList := fs.lists[key]
		if !isString && !isList {
			return nil, fmt.Errorf("unknown flag %q", a)
		}
		if !hasVal {
			if i+1 >= len(args) {
				if key == "o" || key == "output" {
					return nil, fmt.Errorf("flag %s needs a value; valid formats: pretty, json, plain", a)
				}
				return nil, fmt.Errorf("flag %s needs a value", a)
			}
			i++
			val = args[i]
		}
		if isString {
			*sp = val
			sawOutput = sawOutput || key == "o" || key == "output"
			continue
		}
		for _, part := range strings.Split(val, ",") {
			if part = strings.TrimSpace(part); part != "" {
				*lp = append(*lp, part)
			}
		}
	}
	if p, ok := fs.strings["o"]; ok && sawOutput {
		mode, err := parseMode(*p)
		if err != nil {
			return nil, err
		}
		*p = mode
	}
	return rest, nil
}

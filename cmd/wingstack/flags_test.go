package main

import (
	"strings"
	"testing"
)

func testFlags() (flagSet, *string, *string, *bool, *[]string) {
	var suite, out string
	var dry bool
	var cases []string
	return flagSet{
		strings: map[string]*string{"suite": &suite, "o": &out, "output": &out},
		bools:   map[string]*bool{"dry-run": &dry},
		lists:   map[string]*[]string{"case": &cases},
	}, &suite, &out, &dry, &cases
}

func TestExtractFlagsAcceptsAnyPositionAndBothForms(t *testing.T) {
	for _, args := range [][]string{
		{"a", "b", "--suite", "x", "-o", "json", "--dry-run", "--case", "c1,c2"},
		{"--suite", "x", "-o", "json", "--dry-run", "--case", "c1", "--case", "c2", "a", "b"},
		{"a", "--suite=x", "b", "--output=json", "--dry-run=true", "--case=c1,c2"},
		{"a", "-suite", "x", "b", "--o", "JSON", "-dry-run", "-case", "c1", "-case", "c2"},
	} {
		fs, suite, out, dry, cases := testFlags()
		rest, err := extractFlags(args, fs)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if *suite != "x" || *out != "json" || !*dry || strings.Join(*cases, ",") != "c1,c2" || strings.Join(rest, " ") != "a b" {
			t.Errorf("%v: suite=%q out=%q dry=%v cases=%v rest=%v", args, *suite, *out, *dry, *cases, rest)
		}
	}
}

func TestExtractFlagsRejectsUnknownFlagsMissingValuesAndBadModes(t *testing.T) {
	for _, args := range [][]string{
		{"--nope"},
		{"--suite"},
		{"-o"},
		{"-o", ""},
		{"--output=yaml"},
		{"--dry-run=maybe"},
	} {
		fs, _, _, _, _ := testFlags()
		if _, err := extractFlags(args, fs); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
	fs, _, _, _, _ := testFlags()
	_, err := extractFlags([]string{"-o", "yaml"}, fs)
	if err == nil || !strings.Contains(err.Error(), "pretty, json, plain") {
		t.Errorf("an invalid mode must name the valid ones, got %v", err)
	}
}

func TestExtractFlagsLeavesEverythingAfterADoubleDashAlone(t *testing.T) {
	fs, suite, out, _, _ := testFlags()
	rest, err := extractFlags([]string{"--suite", "x", "--", "--suite", "child", "-o", "yaml"}, fs)
	if err != nil {
		t.Fatal(err)
	}
	if *suite != "x" || *out != "" || strings.Join(rest, " ") != "--suite child -o yaml" {
		t.Errorf("suite=%q out=%q rest=%v", *suite, *out, rest)
	}
}

func TestExtractFlagsTakesAValueThatLooksLikeAFlag(t *testing.T) {
	fs, suite, _, _, _ := testFlags()
	if _, err := extractFlags([]string{"--suite", "--odd-name"}, fs); err != nil || *suite != "--odd-name" {
		t.Errorf("suite=%q err=%v", *suite, err)
	}
}

package ircusage

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestLookupAndSorted(t *testing.T) {
	for _, admin := range []bool{false, true} {
		if n := Names(admin); !sort.StringsAreSorted(n) {
			t.Fatalf("names not sorted: %v", n)
		}
	}
	rows, intro, ok := Lookup("!GH")
	if !ok || len(rows) != 4 || intro == "" {
		t.Fatalf("gh: %v %q %v", rows, intro, ok)
	}
	if _, _, ok := Lookup("nope"); ok {
		t.Fatal("unknown command found")
	}
}

func TestAliases(t *testing.T) {
	for short, full := range Aliases {
		rows, _, ok := Lookup(short)
		if !ok || cmdName(rows[0].Cmd) != full {
			t.Errorf("%s: no command %s", short, full)
			continue
		}
		if slices.Contains(Names(false), short) || slices.Contains(Names(true), short) {
			t.Errorf("%s hides a command", short)
		}
		if !slices.ContainsFunc(rows, func(r Row) bool { return strings.Contains(r.Desc, "Alias !"+short) }) {
			t.Errorf("%s is not mentioned in the usage of %s", short, full)
		}
	}
}

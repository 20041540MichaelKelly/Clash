package main

import (
	"reflect"
	"testing"
)

func TestExcludeSkipsNestedBranches(t *testing.T) {
	all := []string{"main", "staging", "dependabot/lodash", "dependabot/npm_and_yarn/lodash-4.17.21", "dependabot-fix", "ana/dependabot/x"}
	for _, c := range []struct {
		globs []string
		focus string
		want  []string
	}{
		{[]string{"dependabot/*"}, "", []string{"main", "staging", "dependabot-fix", "ana/dependabot/x"}},
		{[]string{"*/dependabot/*", "staging"}, "", []string{"main", "dependabot/lodash", "dependabot/npm_and_yarn/lodash-4.17.21", "dependabot-fix"}},
		{[]string{"dep*"}, "", []string{"main", "staging", "dependabot/lodash", "dependabot/npm_and_yarn/lodash-4.17.21", "ana/dependabot/x"}},
		{[]string{"dependabot/*"}, "dependabot/npm_and_yarn/lodash-4.17.21", []string{"main", "staging", "dependabot/npm_and_yarn/lodash-4.17.21", "dependabot-fix", "ana/dependabot/x"}},
	} {
		if got := filterBranches(append([]string(nil), all...), c.globs, c.focus); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q, focus %q: got %q, want %q", c.globs, c.focus, got, c.want)
		}
	}
}

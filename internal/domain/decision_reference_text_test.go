package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestReferencesInText(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	for _, tc := range []struct {
		text       string
		want, bare []string
	}{
		{"see https://github.com/Owner/Repo/issues/7 for why", []string{"task=owner/repo#7"}, nil},
		{"done in https://github.com/o/r/pull/8#discussion_r1.", []string{"pull_request=o/r#8"}, nil},
		{"fixed by https://github.com/o/r/commit/" + sha, []string{"commit=o/r@" + sha}, nil},
		{"(o/r#9), and o/r@" + sha + ".", []string{"commit=o/r@" + sha, "task=o/r#9"}, nil},
		{"o/r#9 and again o/r#9", []string{"task=o/r#9"}, nil},
		{"closes #633 and #12", nil, []string{"#12", "#633"}},
		{"https://example.org/a/b#3 and https://gitlab.com/o/r/issues/4", nil, nil},
		{"src/pkg/file#3, x/o/r#1, o/r@abc123, issue o/r#1a, colour #fff", nil, nil},
		{"https://github.com/o/r/tree/main and https://github.com/o/r/issues/new", nil, nil},
		{"**https://github.com/o/r/issues/7** and *https://github.com/o/r/pull/8*", []string{"pull_request=o/r#8", "task=o/r#7"}, nil},
		{"_https://github.com/o/r/issues/7_ or __https://github.com/o/r/pull/8__.", []string{"pull_request=o/r#8", "task=o/r#7"}, nil},
		{"(_o/r#9_), **o/r#10** and _#11_", []string{"task=o/r#10", "task=o/r#9"}, []string{"#11"}},
		{"my_o/r#1 stays a part of a longer word", nil, nil},
		{"", nil, nil},
	} {
		refs, bare := ReferencesInText(tc.text)
		var got []string
		for _, r := range refs {
			got = append(got, r.String())
		}
		if !slices.Equal(got, tc.want) || !slices.Equal(bare, tc.bare) {
			t.Errorf("%q: found %v and %v, want %v and %v", tc.text, got, bare, tc.want, tc.bare)
		}
	}
}

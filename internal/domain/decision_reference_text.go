package domain

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

var (
	// Bold and italics around a word are not part of it.
	emphasisBefore = regexp.MustCompile(`(^|[\s(\[{"'])[*_~]{1,3}`)
	emphasisAfter  = regexp.MustCompile(`[*_~]{1,3}($|[\s)\]}"'.,;:!?])`)
	addressInText  = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s<>()\[\]"'` + "`" + `]+`)
	githubAddress  = regexp.MustCompile(`^(?i:https?://(?:www\.)?github\.com)/([A-Za-z0-9-]+/[A-Za-z0-9._-]+)/(issues|pull|commit)/([0-9a-fA-F]+)(?:[/?#.,;:!]\S*)?$`)
	// A short form stands on its own: what is part of a longer path or word is
	// something else.
	shortInText = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])([A-Za-z0-9-]+/[A-Za-z0-9._-]+)(#[0-9]+|@[0-9a-fA-F]{40}(?:[0-9a-fA-F]{24})?)\b`)
	bareInText  = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./&#-])(#[1-9][0-9]*)\b`)
)

// ReferencesInText returns the work a text names in an exact form: a GitHub
// address of an issue, pull request or commit, owner/repo#number (as a task,
// since GitHub numbers both in one sequence) or owner/repo@<full commit id>.
// bare lists the numbers that name no repository; nothing is filled in for
// them. Both are sorted and hold each once. What is found is a suggestion and
// never a fact (ADR 0051, section 3).
func ReferencesInText(text string) (refs []Reference, bare []string) {
	add := func(kind ReferenceKind, raw string) {
		if r, err := NewReference(kind, raw); err == nil {
			refs = append(refs, r)
		}
	}
	plain := emphasisAfter.ReplaceAllString(emphasisBefore.ReplaceAllString(text, "$1 "), " $1")
	rest := addressInText.ReplaceAllStringFunc(plain, func(address string) string {
		if m := githubAddress.FindStringSubmatch(address); m != nil {
			switch m[2] {
			case "issues":
				add(ReferenceTask, m[1]+"#"+m[3])
			case "pull":
				add(ReferencePullRequest, m[1]+"#"+m[3])
			default:
				add(ReferenceCommit, m[1]+"@"+m[3])
			}
		}
		return " , "
	})
	for _, m := range shortInText.FindAllStringSubmatch(rest, -1) {
		kind := ReferenceTask
		if strings.HasPrefix(m[2], "@") {
			kind = ReferenceCommit
		}
		add(kind, m[1]+m[2])
	}
	for _, m := range bareInText.FindAllStringSubmatch(rest, -1) {
		bare = append(bare, m[1])
	}
	slices.SortFunc(refs, func(a, b Reference) int { return cmp.Compare(a.String(), b.String()) })
	slices.Sort(bare)
	return slices.Compact(refs), slices.Compact(bare)
}

package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
)

// github answers the paths it is given and says "Not Found" to the rest.
func github(answers map[string]string, asked *[]string) func(context.Context, string) ([]byte, error) {
	return func(_ context.Context, path string) ([]byte, error) {
		*asked = append(*asked, path)
		if a, ok := answers[path]; ok {
			return []byte(a), nil
		}
		return nil, errors.New("gh: Not Found (HTTP 404)")
	}
}

func linked(id string, kind domain.ReferenceKind, ref string) decisionread.Decision {
	var d decisionread.Decision
	d.ID, d.Statement = id, "about "+id
	d.References = []decisionread.Reference{{Kind: string(kind), Ref: ref, Origin: string(domain.ReferenceGiven)}}
	return d
}

func offered(o decisionOffers) []string {
	var out []string
	for _, offer := range o.Offers {
		out = append(out, offer.DecisionID+": "+offer.Seen)
	}
	return out
}

const (
	mergedPR  = `{"state":"closed","closed_at":"2026-12-03T10:00:00Z","pull_request":{"merged_at":"2026-12-03T10:00:00Z"}}`
	releases  = `[{"tag_name":"v3","published_at":"2026-12-20T10:00:00Z"},{"tag_name":"v2","published_at":"2026-12-10T10:00:00Z"},{"tag_name":"rel/1","published_at":"2026-12-04T10:00:00Z"},{"tag_name":"v0","published_at":"2026-11-01T10:00:00Z"},{"tag_name":"next","published_at":null,"draft":true}]`
	noCommits = `{"total_count":0,"items":[]}`
)

var (
	shaA = strings.Repeat("a", 40)
	shaB = strings.Repeat("b", 40)
)

func searchPath(sha string) string {
	return "search/commits?per_page=20&q=repo%3Ao%2Fr+%22This+reverts+commit+" + sha + "%22"
}

func TestDecisionOffer_ReleasedAndReverted(t *testing.T) {
	var asked []string
	answers := map[string]string{
		"repos/o/r/issues/3":                                  mergedPR,
		"repos/o/r/pulls/3":                                   `{"merge_commit_sha":"` + shaA + `"}`,
		"repos/o/r/releases?per_page=100":                     releases,
		"repos/o/r/compare/" + shaA + "...rel%2F1?per_page=1": `{"status":"diverged"}`,
		"repos/o/r/compare/" + shaA + "...v2?per_page=1":      `{"status":"ahead"}`,
		"repos/o/r/issues/3/timeline?per_page=100": `[{"event":"labeled"},
			{"event":"cross-referenced","source":{"issue":{"number":9,"body":"Reverts O/R#3","repository":{"full_name":"O/r"},"pull_request":{"merged_at":"2026-12-12T10:00:00Z"}}}},
			{"event":"cross-referenced","source":{"issue":{"number":10,"body":"Reverts o/r#30","repository":{"full_name":"o/r"},"pull_request":{"merged_at":"2026-12-12T10:00:00Z"}}}},
			{"event":"cross-referenced","source":{"issue":{"number":11,"body":"Reverts o/r#3","repository":{"full_name":"o/r"},"pull_request":{"merged_at":null}}}}]`,
		searchPath(shaA): noCommits,
	}
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferencePullRequest, "o/r#3")}, github(answers, &asked))
	want := []string{"dc: merged", "dc: released in v2", "dc: reverted by o/r#9"}
	if !slices.Equal(offered(got), want) || len(got.NotRead) != 0 {
		t.Fatalf("offered %v, not read %+v; want %v", offered(got), got.NotRead, want)
	}
	for _, o := range got.Offers {
		if !strings.Contains(o.Command, "<success|failure|partial>") {
			t.Errorf("a result is proposed: %s", o.Command)
		}
	}
}

func TestDecisionOffer_ACommitThatWasRevertedByCommit(t *testing.T) {
	var asked []string
	answers := map[string]string{
		"repos/o/r/commits/" + shaA:                      `{"commit":{"committer":{"date":"2026-12-15T10:00:00Z"}}}`,
		"repos/o/r/releases?per_page=100":                releases,
		"repos/o/r/compare/" + shaA + "...v3?per_page=1": `{"status":"behind"}`,
		searchPath(shaA): `{"total_count":2,"items":[
			{"sha":"` + shaB + `","commit":{"message":"Revert \"x\"\n\nThis reverts commit ` + shaA + `.","committer":{"date":"2026-12-16T10:00:00Z"}}},
			{"sha":"cccc","commit":{"message":"mentions ` + shaA + `","committer":{"date":"2026-12-16T10:00:00Z"}}}]}`,
	}
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferenceCommit, "o/r@"+shaA)}, github(answers, &asked))
	if want := []string{"dc: reverted by commit " + shaB}; !slices.Equal(offered(got), want) || len(got.NotRead) != 0 || got.WithoutLink != 0 {
		t.Fatalf("offered %v, not read %+v; want %v", offered(got), got.NotRead, want)
	}
}

// What could not be asked is named, and the rest is still offered.
func TestDecisionOffer_NamesWhatItCouldNotRead(t *testing.T) {
	var asked []string
	answers := map[string]string{
		"repos/o/r/issues/3": mergedPR,
		"repos/o/r/pulls/3":  `{"merge_commit_sha":"` + shaA + `"}`,
	}
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferencePullRequest, "o/r#3")}, github(answers, &asked))
	if !slices.Equal(offered(got), []string{"dc: merged"}) {
		t.Fatalf("offered %v", offered(got))
	}
	var reasons []string
	for _, u := range got.NotRead {
		what, _, _ := strings.Cut(u.Reason, ":")
		reasons = append(reasons, what)
	}
	if want := []string{"releases", "reverts by pull request", "reverts by commit"}; !slices.Equal(reasons, want) {
		t.Errorf("not read %+v, want %v", got.NotRead, want)
	}
}

// A repository with many releases is asked about a few, and says so.
func TestDecisionOffer_AsksAboutABoundedNumberOfReleases(t *testing.T) {
	var list []string
	answers := map[string]string{"repos/o/r/commits/" + shaA: `{"commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}`, searchPath(shaA): noCommits}
	for i := 10; i < 25; i++ {
		tag := "v" + string(rune('a'+i-10))
		list = append(list, `{"tag_name":"`+tag+`","published_at":"2026-02-`+strconv.Itoa(i)+`T00:00:00Z"}`)
		answers["repos/o/r/compare/"+shaA+"..."+tag+"?per_page=1"] = `{"status":"diverged"}`
	}
	answers["repos/o/r/releases?per_page=100"] = "[" + strings.Join(list, ",") + "]"
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferenceCommit, "o/r@"+shaA)}, github(answers, &asked))
	compares := 0
	for _, p := range asked {
		if strings.Contains(p, "/compare/") {
			compares++
		}
	}
	if compares != maxReleasesAsked || len(got.Offers) != 0 || len(got.NotRead) != 1 || !strings.Contains(got.NotRead[0].Reason, "compared with 10 of 15") {
		t.Fatalf("%d compares, offers %v, not read %+v", compares, offered(got), got.NotRead)
	}
}

// Work that did not change anything, and links nobody gave, are not looked at
// further.
func TestDecisionOffer_LooksFurtherOnlyWhereSomethingWasMerged(t *testing.T) {
	var asked []string
	suggested := linked("dc-suggested", domain.ReferenceCommit, "o/r@"+shaA)
	suggested.References[0].Origin = string(domain.ReferenceSuggested)
	got := findDecisionOffers(context.Background(),
		[]decisionread.Decision{linked("dc-issue", domain.ReferenceTask, "o/r#1"), suggested},
		github(map[string]string{"repos/o/r/issues/1": `{"state":"closed","closed_at":"2026-12-01T10:00:00Z"}`}, &asked))
	if !slices.Equal(asked, []string{"repos/o/r/issues/1"}) || got.WithoutLink != 1 {
		t.Errorf("asked %v, without link %d", asked, got.WithoutLink)
	}
}

// A pull request elsewhere can say anything about this repository's numbers.
func TestDecisionOffer_OnlyTheRepositoryItselfReverts(t *testing.T) {
	merged := `"pull_request":{"merged_at":"2026-12-12T10:00:00Z"}`
	answers := map[string]string{
		"repos/Owner/Repo/issues/3":              mergedPR,
		"repos/Owner/Repo/pulls/3":               `{"merge_commit_sha":"` + shaA + `"}`,
		"repos/Owner/Repo/releases?per_page=100": `[]`,
		"repos/Owner/Repo/issues/3/timeline?per_page=100": `[
			{"event":"cross-referenced","source":{"issue":{"number":5,"body":"Reverts Owner/Repo#3","repository":{"full_name":"stranger/fork"},` + merged + `}}},
			{"event":"cross-referenced","source":{"issue":{"number":6,"body":"Reverts Owner/Repo#3",` + merged + `}}},
			{"event":"cross-referenced","source":{"issue":{"number":7,"body":"Reverts Owner/Repo#3","repository":{"full_name":"Owner/Repo"},` + merged + `}}}]`,
		"search/commits?per_page=20&q=repo%3AOwner%2FRepo+%22This+reverts+commit+" + shaA + "%22": noCommits,
	}
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferencePullRequest, "Owner/Repo#3")}, github(answers, &asked))
	if want := []string{"dc: merged", "dc: reverted by Owner/Repo#7"}; !slices.Equal(offered(got), want) || len(got.NotRead) != 0 {
		t.Fatalf("offered %v, not read %+v; want %v", offered(got), got.NotRead, want)
	}
}

// Each comparison that failed is named, not only the last one.
func TestDecisionOffer_NamesEveryFailedComparison(t *testing.T) {
	answers := map[string]string{
		"repos/o/r/commits/" + shaA:       `{"commit":{"committer":{"date":"2026-11-15T10:00:00Z"}}}`,
		"repos/o/r/releases?per_page=100": releases,
		searchPath(shaA):                  noCommits,
	}
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferenceCommit, "o/r@"+shaA)}, github(answers, &asked))
	var named []string
	for _, u := range got.NotRead {
		for _, tag := range []string{"rel/1", "v2", "v3"} {
			if strings.Contains(u.Reason, "compare with "+tag+":") {
				named = append(named, tag)
			}
		}
	}
	if want := []string{"rel/1", "v2", "v3"}; !slices.Equal(named, want) {
		t.Errorf("not read %+v", got.NotRead)
	}
}

// Another number that starts the same way does not hide the one meant.
func TestDecisionOffer_ReadsEveryRevertsInABody(t *testing.T) {
	merged := `"repository":{"full_name":"o/r"},"pull_request":{"merged_at":"2026-12-12T10:00:00Z"}`
	answers := map[string]string{
		"repos/o/r/issues/3":                       mergedPR,
		"repos/o/r/pulls/3":                        `{"merge_commit_sha":"` + shaA + `"}`,
		"repos/o/r/releases?per_page=100":          `[]`,
		"repos/o/r/issues/3/timeline?per_page=100": `[{"event":"cross-referenced","source":{"issue":{"number":9,"body":"Reverts o/r#31\nReverts o/r#3",` + merged + `}}}]`,
		searchPath(shaA):                           noCommits,
	}
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferencePullRequest, "o/r#3")}, github(answers, &asked))
	if want := []string{"dc: merged", "dc: reverted by o/r#9"}; !slices.Equal(offered(got), want) {
		t.Fatalf("offered %v, want %v", offered(got), want)
	}
}

// "None contains it" is said only of the releases that were compared.
func TestDecisionOffer_SaysWhichReleasesWereNotCompared(t *testing.T) {
	var list []string
	answers := map[string]string{"repos/o/r/commits/" + shaA: `{"commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}`, searchPath(shaA): noCommits}
	for i := 10; i < 22; i++ {
		tag := "v" + strconv.Itoa(i)
		list = append(list, `{"tag_name":"`+tag+`","published_at":"2026-02-`+strconv.Itoa(i)+`T00:00:00Z"}`)
		if i != 12 {
			answers["repos/o/r/compare/"+shaA+"..."+tag+"?per_page=1"] = `{"status":"diverged"}`
		}
	}
	answers["repos/o/r/releases?per_page=100"] = "[" + strings.Join(list, ",") + "]"
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferenceCommit, "o/r@"+shaA)}, github(answers, &asked))
	summary := ""
	for _, u := range got.NotRead {
		if strings.Contains(u.Reason, "published since") {
			summary = u.Reason
		}
	}
	for _, want := range []string{"compared with 9 of 12", "not compared: v12, v20, v21"} {
		if !strings.Contains(summary, want) {
			t.Errorf("says %q, want %q in it", summary, want)
		}
	}
}

// A search GitHub did not finish is not an answer of "no revert".
func TestDecisionOffer_NamesAnUnfinishedSearch(t *testing.T) {
	answers := map[string]string{
		"repos/o/r/commits/" + shaA:       `{"commit":{"committer":{"date":"2026-12-15T10:00:00Z"}}}`,
		"repos/o/r/releases?per_page=100": `[]`,
		searchPath(shaA):                  `{"total_count":0,"incomplete_results":true,"items":[]}`,
	}
	var asked []string
	got := findDecisionOffers(context.Background(), []decisionread.Decision{linked("dc", domain.ReferenceCommit, "o/r@"+shaA)}, github(answers, &asked))
	if len(got.NotRead) != 1 || !strings.HasPrefix(got.NotRead[0].Reason, "reverts by commit: ") {
		t.Errorf("not read %+v", got.NotRead)
	}
}

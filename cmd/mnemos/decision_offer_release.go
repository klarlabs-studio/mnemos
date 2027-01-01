package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A release or a revert says more about a decision than finished work does, but
// still not how it turned out: they are offered like the rest.

// maxReleasesAsked bounds the questions about one commit.
const maxReleasesAsked = 10

type release struct {
	TagName     string     `json:"tag_name"`
	PublishedAt *time.Time `json:"published_at"`
	Draft       bool       `json:"draft"`
}

type releaseList struct {
	releases []release
	err      error
}

// releasesPerPage is the most GitHub returns at once; only one page is read.
const releasesPerPage = 100

type lookup struct {
	ask      githubAsk
	releases map[string]releaseList // by repository
}

// numbered looks at a task or pull request. Releases and reverts are looked for
// only when it is a merged pull request: a task does not say which change
// closed it.
func (l lookup) numbered(ctx context.Context, ref string) workState {
	work, err := readGitHubWork(ctx, l.ask, ref)
	if err != nil {
		return workState{unread: []string{err.Error()}, failed: true}
	}
	var out workState
	what, at := work.seen()
	if what == "" {
		return out
	}
	out.seen = append(out.seen, seenWork{what, at})
	if what != "merged" {
		return out
	}
	repo, number, err := splitNumber(ref)
	if err != nil {
		return out
	}
	var pull struct {
		MergeCommit string `json:"merge_commit_sha"`
	}
	merged, err := time.Parse(time.RFC3339, at)
	if err == nil {
		err = answerOf(ctx, l.ask, "repos/"+repo+"/pulls/"+number, &pull)
	}
	if err == nil && !isCommitID(pull.MergeCommit) {
		err = fmt.Errorf("GitHub names no commit for the merge")
	}
	if err != nil {
		out.unread = append(out.unread, "releases and reverts: "+err.Error())
		return out
	}
	l.released(ctx, repo, pull.MergeCommit, merged, &out)
	l.revertedByPull(ctx, repo, number, &out)
	l.revertedByCommit(ctx, repo, pull.MergeCommit, &out)
	return out
}

// commit looks at a linked commit, owner/repo@id.
func (l lookup) commit(ctx context.Context, ref string) workState {
	repo, sha, ok := strings.Cut(ref, "@")
	if _, name, _ := strings.Cut(repo, "/"); !ok || name == "." || name == ".." || !isCommitID(sha) {
		return workState{unread: []string{ref + " names no commit on GitHub"}, failed: true}
	}
	var found struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if err := answerOf(ctx, l.ask, "repos/"+repo+"/commits/"+sha, &found); err != nil {
		return workState{unread: []string{err.Error()}, failed: true}
	}
	var out workState
	l.released(ctx, repo, sha, found.Commit.Committer.Date, &out)
	l.revertedByCommit(ctx, repo, sha, &out)
	return out
}

func isCommitID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// released adds the first published release since the change that contains it.
func (l lookup) released(ctx context.Context, repo, sha string, since time.Time, out *workState) {
	list, asked := l.releases[repo]
	if !asked {
		list.err = answerOf(ctx, l.ask, fmt.Sprintf("repos/%s/releases?per_page=%d", repo, releasesPerPage), &list.releases)
		l.releases[repo] = list
	}
	if list.err != nil {
		out.unread = append(out.unread, "releases: "+list.err.Error())
		return
	}
	var later []release
	earlierSeen := false
	for _, r := range list.releases {
		switch {
		case r.Draft || r.PublishedAt == nil:
		case r.PublishedAt.Before(since):
			earlierSeen = true
		default:
			later = append(later, r)
		}
	}
	slices.SortFunc(later, func(a, b release) int { return a.PublishedAt.Compare(*b.PublishedAt) })
	// A full page that does not reach back to the change leaves releases unseen.
	if len(list.releases) == releasesPerPage && !earlierSeen {
		out.unread = append(out.unread, fmt.Sprintf("releases: only the newest %d were listed, an earlier one may contain it", releasesPerPage))
	}
	for i, r := range later {
		if i == maxReleasesAsked {
			out.unread = append(out.unread, fmt.Sprintf("releases: asked %d of %d published since the change, none of those contains it", maxReleasesAsked, len(later)))
			break
		}
		var compared struct {
			Status string `json:"status"`
		}
		if err := answerOf(ctx, l.ask, "repos/"+repo+"/compare/"+sha+"..."+url.PathEscape(r.TagName)+"?per_page=1", &compared); err != nil {
			out.unread = append(out.unread, fmt.Sprintf("releases: could not compare with %s: %v", r.TagName, err))
			continue
		}
		if compared.Status == "ahead" || compared.Status == "identical" {
			out.seen = append(out.seen, seenWork{"released in " + r.TagName, r.PublishedAt.UTC().Format(time.RFC3339)})
			break
		}
	}
}

// revertedByPull adds merged pull requests of the same repository that say they
// revert this one, as GitHub's revert button writes it. A pull request of
// another repository can say anything about this one's numbers.
func (l lookup) revertedByPull(ctx context.Context, repo, number string, out *workState) {
	var events []struct {
		Event  string `json:"event"`
		Source struct {
			Issue struct {
				Number     int    `json:"number"`
				Body       string `json:"body"`
				Repository struct {
					FullName string `json:"full_name"`
				} `json:"repository"`
				PullRequest *struct {
					MergedAt string `json:"merged_at"`
				} `json:"pull_request"`
			} `json:"issue"`
		} `json:"source"`
	}
	if err := answerOf(ctx, l.ask, "repos/"+repo+"/issues/"+number+"/timeline?per_page=100", &events); err != nil {
		out.unread = append(out.unread, "reverts by pull request: "+err.Error())
		return
	}
	want := strings.ToLower("reverts " + repo + "#" + number)
	for _, e := range events {
		by := e.Source.Issue
		if e.Event != "cross-referenced" || by.PullRequest == nil || by.PullRequest.MergedAt == "" || !strings.EqualFold(by.Repository.FullName, repo) {
			continue
		}
		_, after, said := strings.Cut(strings.ToLower(by.Body), want)
		if said && (after == "" || after[0] < '0' || after[0] > '9') {
			out.seen = append(out.seen, seenWork{fmt.Sprintf("reverted by %s#%d", repo, by.Number), by.PullRequest.MergedAt})
		}
	}
	if len(events) == 100 {
		out.unread = append(out.unread, "reverts by pull request: only the first 100 events were read")
	}
}

// revertedByCommit adds commits on the default branch that say they revert this
// one, as git writes it.
func (l lookup) revertedByCommit(ctx context.Context, repo, sha string, out *workState) {
	said := "This reverts commit " + sha
	var found struct {
		Items []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message   string `json:"message"`
				Committer struct {
					Date string `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		} `json:"items"`
	}
	q := url.Values{"q": {fmt.Sprintf("repo:%s %q", repo, said)}, "per_page": {"20"}}
	if err := answerOf(ctx, l.ask, "search/commits?"+q.Encode(), &found); err != nil {
		out.unread = append(out.unread, "reverts by commit: "+err.Error())
		return
	}
	for _, c := range found.Items {
		if strings.Contains(c.Commit.Message, said) {
			out.seen = append(out.seen, seenWork{"reverted by commit " + c.SHA, c.Commit.Committer.Date})
		}
	}
}

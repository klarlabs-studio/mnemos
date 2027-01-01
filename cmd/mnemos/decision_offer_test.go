package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGH puts a gh in front of the path that answers like GitHub and notes
// what it was asked.
func fakeGH(t *testing.T) (calls func() string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
*repos/o/r/commits/aaaa*) echo '{"commit":{"committer":{"date":"2026-12-02T10:00:00Z"}}}' ;;
*repos/o/r/pulls/3*) echo '{"merge_commit_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}' ;;
*repos/o/r/releases*) echo '[]' ;;
*repos/o/r/issues/3/timeline*) echo '[]' ;;
*search/commits*) echo '{"total_count":0,"items":[]}' ;;
*repos/o/r/issues/1*) echo '{"state":"closed","state_reason":"completed","closed_at":"2026-12-01T10:00:00Z"}' ;;
*repos/o/r/issues/2*) echo '{"state":"open","state_reason":"reopened","closed_at":null}' ;;
*repos/o/r/issues/3*) echo '{"state":"closed","closed_at":"2026-12-03T10:00:00Z","pull_request":{"merged_at":"2026-12-03T10:00:00Z"}}' ;;
*repos/o/r/issues/4*) echo '{"state":"open","state_reason":null,"closed_at":null}' ;;
*repos/o/r/issues/5*) echo '{"state":"closed","closed_at":"2026-12-05T10:00:00Z","pull_request":{"merged_at":null}}' ;;
*repos/o/r/issues/6*) echo 'not json' ;;
*) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil { //nolint:gosec // G306: the stand-in has to be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(log)
		return string(b)
	}
}

func recordFor(t *testing.T, run func(...string) (string, string, int), id string, args ...string) {
	t.Helper()
	if _, msg, code := run(append([]string{"decision", "record", "--id", id, "--statement", "about " + id}, args...)...); code != 0 {
		t.Fatal(msg)
	}
}

func TestDecisionOffer_FinishedWorkWithoutAnOutcome(t *testing.T) {
	calls := fakeGH(t)
	run := commandRunner(t)
	recordFor(t, run, "dc-closed", "--ref", "task=o/r#1")
	recordFor(t, run, "dc-reopened", "--ref", "task=o/r#2")
	recordFor(t, run, "dc-merged", "--ref", "pull_request=o/r#3")
	recordFor(t, run, "dc-open", "--ref", "task=o/r#4")
	recordFor(t, run, "dc-dropped", "--ref", "pull_request=o/r#5")
	recordFor(t, run, "dc-unlinked")
	recordFor(t, run, "dc-commit", "--ref", "commit=o/r@"+strings.Repeat("a", 40))
	recordFor(t, run, "dc-settled", "--ref", "task=o/r#1")
	recordFor(t, run, "dc-garbled", "--ref", "task=o/r#6")
	recordFor(t, run, "dc-hidden", "--ref", "task=o/secret#7")
	if _, msg, code := run("decision", "outcome", "dc-settled", "--result", "success"); code != 0 {
		t.Fatal(msg)
	}

	before, _, _ := run("decision", "list")
	out, msg, code := run("decision", "outcome", "--offer")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	var got decisionOffers
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	seen := map[string]string{}
	for _, o := range got.Offers {
		seen[o.DecisionID] = o.Seen
		if o.Command != "mnemos decision outcome "+o.DecisionID+" --result <success|failure|partial> --notes <what was seen>" {
			t.Errorf("the command must leave the result open: %s", o.Command)
		}
	}
	want := map[string]string{"dc-closed": "closed", "dc-reopened": "reopened", "dc-merged": "merged", "dc-dropped": "closed without merging"}
	if len(seen) != len(want) {
		t.Errorf("offered %v, want %v", seen, want)
	}
	for id, state := range want {
		if seen[id] != state {
			t.Errorf("%s: %q, want %q", id, seen[id], state)
		}
	}
	// What could not be read is named, never passed over.
	unread := map[string]bool{}
	for _, u := range got.NotRead {
		unread[u.Reference] = u.Reason != ""
	}
	if len(unread) != 2 || !unread["o/r#6"] || !unread["o/secret#7"] {
		t.Errorf("not read: %+v", got.NotRead)
	}
	if n := strings.Count(calls(), "issues/1"); n != 1 {
		t.Errorf("o/r#1 was asked for %d times", n)
	}
	if after, _, _ := run("decision", "list"); after != before {
		t.Error("the offer changed a decision")
	}
}

func TestDecisionOffer_SaysWhenItCannotLook(t *testing.T) {
	t.Run("nothing readable", func(t *testing.T) {
		fakeGH(t)
		run := commandRunner(t)
		recordFor(t, run, "dc-1", "--ref", "task=o/secret#7")
		if out, msg, code := run("decision", "outcome", "--offer"); code != int(ExitError) || !strings.Contains(msg, "o/secret#7") {
			t.Errorf("exit %d, %s %s; want a failure that names the task", code, out, msg)
		}
	})
	t.Run("no gh", func(t *testing.T) {
		run := commandRunner(t)
		recordFor(t, run, "dc-1", "--ref", "task=o/r#1")
		t.Setenv("PATH", t.TempDir())
		if out, msg, code := run("decision", "outcome", "--offer"); code != int(ExitError) || !strings.Contains(msg, "gh") {
			t.Errorf("exit %d, %s %s; want a failure that names gh", code, out, msg)
		}
	})
	t.Run("nothing linked", func(t *testing.T) {
		calls := fakeGH(t)
		run := commandRunner(t)
		recordFor(t, run, "dc-1")
		out, msg, code := run("decision", "outcome", "--offer")
		if code != 0 || !strings.Contains(out, `"without_link": 1`) || calls() != "" {
			t.Errorf("exit %d, %s %s, calls %q; want the count of decisions without a link and no call", code, out, msg, calls())
		}
	})
	t.Run("with an id", func(t *testing.T) {
		if _, msg, code := commandRunner(t)("decision", "outcome", "--offer", "dc-1"); code != int(ExitUsage) {
			t.Errorf("exit %d, %s; want a usage error", code, msg)
		}
	})
}

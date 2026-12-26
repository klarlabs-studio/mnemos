package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	quickstartProcess = regexp.MustCompile(`(?m)^mnemos process --text "([^"]+)"$`)
	quickstartQuery   = regexp.MustCompile(`(?m)^mnemos query "([^"]+)"$`)
)

// runCommandEnv makes the test program run as the mnemos command.
const runCommandEnv = "MNEMOS_TEST_RUN_COMMAND"

// quickstartNotes stands in for the user's own meeting-notes.md.
const quickstartNotes = `# Billing sync

We decided to use Postgres for billing.
Priya owns the invoice export.
The migration starts on Monday.
`

// A new user's first commands are the documented ones, so each documented
// question has to get an answer (#634): the first one used to say "not enough
// evidence" about the text the step before it had just stored.
func TestDocumentedQuickstartGetsAnswers(t *testing.T) {
	// The test program holds the whole command; TestMain hands over to it.
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{"README.md", "docs-site/docs/quickstart.md"} {
		t.Run(doc, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(doc)))
			if err != nil {
				t.Fatal(err)
			}
			text := strings.ReplaceAll(string(raw), "\\\n", "")
			process := quickstartProcess.FindStringSubmatch(text)
			queries := quickstartQuery.FindAllStringSubmatch(text, -1)
			if process == nil || len(queries) == 0 {
				t.Fatalf("found no quickstart commands (process %v, %d queries); update this test with the text", process != nil, len(queries))
			}
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "meeting-notes.md"), []byte(quickstartNotes), 0o600); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) []byte {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				cmd := exec.CommandContext(ctx, bin, args...)
				cmd.Dir = home
				// Nothing of the developer's: not the brain, not the settings,
				// not a local model.
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
					"MNEMOS_DB_URL=sqlite://" + filepath.Join(home, "brain.db"), "MNEMOS_LLM_PROVIDER=none",
					runCommandEnv + "=1",
				}
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("mnemos %v: %v\n%s", args, err, stderr.String())
				}
				return out
			}
			run("process", "--text", process[1])
			run("process", "meeting-notes.md")
			for _, q := range queries {
				var got struct {
					Answerability string `json:"answerability"`
				}
				if err := json.Unmarshal(run("query", q[1]), &got); err != nil {
					t.Fatal(err)
				}
				if got.Answerability != "supported" {
					t.Errorf("the documented question %q gets no answer (%s)", q[1], got.Answerability)
				}
			}
		})
	}
}

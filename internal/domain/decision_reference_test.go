package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseReference(t *testing.T) {
	sha := strings.Repeat("0a1B", 10)
	for raw, want := range map[string]string{
		"task=klarlabs-studio/mnemos#633":         "task=klarlabs-studio/mnemos#633",
		"pull_request = Klarlabs-Studio/Mnemos#7": "pull_request=klarlabs-studio/mnemos#7",
		"commit=Owner/Repo@" + sha:                "commit=owner/repo@" + strings.ToLower(sha),
		"commit=o/r@" + strings.Repeat("a", 64):   "commit=o/r@" + strings.Repeat("a", 64),
		"adr=Owner/Repo.x:docs/adr/0051-Größe.md": "adr=owner/repo.x:docs/adr/0051-Größe.md",
		"adr=o/r:docs/a=b:c.md":                   "adr=o/r:docs/a=b:c.md",
		"adr=o/.github:a.md":                      "adr=o/.github:a.md",
	} {
		got, err := ParseReference(" " + raw + " ")
		if err != nil || got.String() != want {
			t.Errorf("%q = %q, %v; want %q", raw, got, err, want)
			continue
		}
		if again, err := ParseReference(got.String()); err != nil || again != got {
			t.Errorf("%q does not read back as itself: %q, %v", got, again, err)
		}
	}
}

// What is short or unclear is refused with the exact form. Nothing is guessed.
func TestParseReference_RefusesWhatIsNotExact(t *testing.T) {
	const number, commit, file = "owner/repo#number", "owner/repo@<full commit id>", "owner/repo:path/to/file.md"
	for raw, says := range map[string]string{
		"#633": "<kind>=<reference>", "owner/repo#633": "<kind>=<reference>", "": "<kind>=<reference>",
		"issue=o/r#1": "the kinds are", "=o/r#1": "the kinds are", "Task=o/r#1": "the kinds are",
		"task=#633": number, "task=repo#633": number, "task=o/r#0": number, "task=o/r#01": number, "task=o/r#-1": number,
		"task=o/r#12a": number, "task=o/r": number, "task=o/r#1#2": number, "task=a/b/c#1": number, "task=-o/r#1": number,
		"task=o--x/r#1": number, "task=o/..#1": number, "task=o/r #1": number, "pull_request=o/r!1": number,
		"task=https://github.com/o/r/issues/1":  number,
		"task=o/r#" + strings.Repeat("9", 19):   number,
		"commit=o/r@abc1234":                    commit,
		"commit=o/r@" + strings.Repeat("g", 40): commit,
		"commit=o/r@" + strings.Repeat("a", 41): commit,
		"adr=o/r:":                              file, "adr=o/r:/etc/passwd": file, "adr=o/r:../secret.md": file, "adr=o/r:docs/../../x.md": file,
		"adr=o/r:docs//x.md": file, "adr=o/r:./x.md": file, "adr=o/r:docs/": file, `adr=o/r:docs\x.md`: file, "adr=o/r: x.md": file, "adr=o/r:.": file,
		"adr=o/r:a\nb.md": file, "adr=o/r:a\u202eb.md": file, "adr=o/r:a\xff.md": file, "adr=o/r:a\u00a0b.md": file,
		"adr=o/r:" + strings.Repeat("x", 512): "512 characters",
	} {
		got, err := ParseReference(raw)
		if !errors.Is(err, ErrInvalidReference) || got != (Reference{}) {
			t.Errorf("%q was accepted as %q, %v", raw, got, err)
			continue
		}
		if !strings.Contains(err.Error(), says) {
			t.Errorf("%q: %q does not name %q", raw, err, says)
		}
		if strings.ContainsFunc(err.Error(), BreaksLine) || len(err.Error()) > 400 {
			t.Errorf("%q: the message itself is not one readable line: %q", raw, err)
		}
	}
}

func FuzzNewReference(f *testing.F) {
	for _, seed := range []string{"o/r#1", "o/r@" + strings.Repeat("a", 40), "o/r:docs/x.md", "../..:x", "o/r:\x00"} {
		f.Add("task", seed)
		f.Add("adr", seed)
		f.Add("commit", seed)
	}
	f.Fuzz(func(t *testing.T, kind, raw string) {
		got, err := NewReference(ReferenceKind(kind), raw)
		if err != nil {
			return
		}
		again, err := ParseReference(got.String())
		if err != nil || again != got {
			t.Errorf("%q does not read back as itself: %q, %v", got, again, err)
		}
		if strings.ContainsFunc(got.Ref, BreaksLine) || strings.Contains(got.Ref, "..") && strings.HasPrefix(got.Ref[strings.IndexAny(got.Ref, ":#@")+1:], "..") {
			t.Errorf("%q was accepted", got.Ref)
		}
	})
}

func TestFindReference(t *testing.T) {
	for raw, want := range map[string]string{
		"Owner/Repo#7":        "task=owner/repo#7 pull_request=owner/repo#7",
		"task=o/r#7":          "task=o/r#7",
		"adr=o/r:docs/a=b.md": "adr=o/r:docs/a=b.md",
		"pull_request=o/r#7":  "pull_request=o/r#7",
	} {
		got, err := FindReference(" " + raw + " ")
		var kinds []string
		for _, r := range got {
			kinds = append(kinds, r.String())
		}
		if err != nil || strings.Join(kinds, " ") != want {
			t.Errorf("%q searches %v, %v; want %s", raw, kinds, err, want)
		}
	}
	for _, raw := range []string{"#7", "7", "", "o/r", "o/r:docs/x.md", "issue=o/r#7"} {
		if got, err := FindReference(raw); !errors.Is(err, ErrInvalidReference) {
			t.Errorf("%q searches %v, %v", raw, got, err)
		}
	}
}

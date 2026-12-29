package vault

import (
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// What is code is decided the way Markdown decides it, also inside lists and
// quotes.
func TestCodeAsMarkdownSeesIt(t *testing.T) {
	for body, want := range map[string][]string{
		// A block opened on the line of a list item.
		"- ```sh\n  ls [[no]]\n  ```\n\nSee [[x]]\n": {"x"},
		// An indented marker inside a block does not end it.
		"```\n    ```\n[[no]]\n```\n[[yes]]\n": {"yes"},
		// A block in a nested list, indented four and more.
		"- a\n  - b\n\n    ```\n    [[no]]\n    ```\n\n    [[yes]]\n": {"yes"},
		"> ```\n> [[no]]\n> ```\n\n[[yes]]\n":                         {"yes"},
		// An indented block is code.
		"text\n\n    [[no]]\n\n[[yes]]\n": {"yes"},
		// Neither is the line that opens a block.
		"``` [[no]]\nx\n```\n": nil,
		// A span that runs over two lines.
		"a `code\n[[no]]` b [[yes]]\n": {"yes"},
	} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

func TestPositionsSurviveFrontMatterCRLFAndCode(t *testing.T) {
	body := "\ufeff---\r\nid: a\r\n---\r\n- ```\r\n  [[no]]\r\n  ```\r\n\r\né `x` [[y]]\r\n"
	links := ParseNote([]byte(body)).Links
	if len(links) != 1 {
		t.Fatalf("links = %+v", links)
	}
	l := links[0]
	if l.Line != 8 || l.Column != 7 || body[l.Offset:l.Offset+len(l.Raw)] != "[[y]]" {
		t.Errorf("line %d column %d offset %d", l.Line, l.Column, l.Offset)
	}
}

// A note is bounded in size, and no shape within that bound may stall the run.
func TestDeepNestingIsReadInTime(t *testing.T) {
	const size = parseSize
	for name, unit := range map[string]string{
		"quotes": "> ", "lists": "- ", "brackets": "[", "parens": "[a](", "stars": "*a ", "backticks": "` `` ",
		"openers": "[[a", "html": "<a>", "definitions": "[r]: x\n", "quote lines": ">",
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(strings.Repeat(unit, size/len(unit)) + "\n\n[[end]]\n")
			start := time.Now()
			got := targets(ParseNote(body))
			if d := time.Since(start); d > parseLimit {
				t.Errorf("took %v", d)
			}
			if len(got) == 0 || got[len(got)-1] != "end" {
				t.Errorf("the link after it is lost: %d links", len(got))
			}
		})
	}
}

// Parsing is bounded: a larger note is left out and said so.
func TestALargeNoteIsLeftOut(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "big.md", strings.Repeat("a", MaxNoteSize+1))
	write(t, dir, "big.pdf", strings.Repeat("a", MaxNoteSize+1))
	write(t, dir, "ok.md", strings.Repeat("a", MaxNoteSize))
	got, err := Scan(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(paths(got.Files), []string{"big.pdf", "ok.md"}) || reasons(got.Skipped) != "big.md=too_large" {
		t.Errorf("%v %v", paths(got.Files), got.Skipped)
	}
}

// The YAML library's own decoding compares every pair of keys.
func TestAHeaderOfRepeatedKeysCostsLittle(t *testing.T) {
	for name, keys := range map[string]string{
		"within the bound": strings.Repeat("a:\n", 5_000),
		"beyond it":        strings.Repeat("a:\n", 300_000),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		n := ParseNote([]byte("---\nid: x\n" + keys + "---\n[[y]]\n"))
		runtime.ReadMemStats(&after)
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 100 {
			t.Errorf("%s: %d MiB allocated", name, used)
		}
		if !n.BadProperties || n.ID != "" || len(n.Links) != 1 {
			t.Errorf("%s: bad=%v id=%q links=%d", name, n.BadProperties, n.ID, len(n.Links))
		}
	}
	for _, header := range []string{"id: a\nid: b\n", "- a list\n"} {
		if n := ParseNote([]byte("---\n" + header + "---\n")); !n.BadProperties || n.ID != "" {
			t.Errorf("%q: %+v", header, n)
		}
	}
	if n := ParseNote([]byte("---\n# only a comment\n---\n")); n.BadProperties {
		t.Error("an empty header is not a bad one")
	}
}

// A label never reaches from one block into the next.
func TestNoLinkAcrossBlocks(t *testing.T) {
	for _, body := range []string{
		"[label\n# Title](note.md)\n",
		"# [Title\nrest](note.md)\n",
		"- [one\n- two](note.md)\n",
		"text [open\n> quoted](note.md)\n",
		"[open\n***\nclose](note.md)\n",
	} {
		if got := targets(ParseNote([]byte(body))); len(got) != 0 {
			t.Errorf("%q: invented %v", body, got)
		}
	}
	// Wrapped inside one block it is a link.
	for _, body := range []string{"> [a long\n> label](a.md)\n", "- [a long\n  label](a.md)\n"} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, []string{"a.md"}) {
			t.Errorf("%q: %v", body, got)
		}
	}
}

func TestLinksInCommentsAreNotLinks(t *testing.T) {
	body := "<!-- [[no]] -->\na <!-- [no](n.md)\n[[no2]] --> [[yes]] <!--> [[yes2]]\n`<!--` [[yes3]]\n<!--\n\n[[no3]]\n-->\n[[yes4]] <!-- never closed [[yes5]]\n"
	want := []string{"yes", "yes2", "yes3", "yes4", "yes5"}
	if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestLinksInTagAttributesAreNotLinks(t *testing.T) {
	body := "<span title=\"[[no]]\">[[yes]]</span> <a href='[x](no.md)' data-x=1 data-y=[[no2]] data-z = [n](no3.md)>[a](yes.md)</a>\n" +
		"[angle](<a b.md>) <!--> [[yes2]] <!-- c --> [[yes3]] a < b \"[[yes4]]\"\n"
	want := []string{"yes", "yes.md", "a b.md", "yes2", "yes3", "yes4"}
	if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestNothingInsideAnAddressIsALink(t *testing.T) {
	body := "<https://e.com/[[no]]> https://e.com/?q=[[no2]] <mailto:a@[[no3]]> [[yes]] https://e.com [[yes2]] [angle](<a b.md>) [web](https://e.com/x)\n"
	want := []string{"yes", "yes2", "a b.md"}
	if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// What may stand next to a link, so that hiding addresses hides no link.
func TestTheNeighboursOfALink(t *testing.T) {
	for body, want := range map[string][]string{
		"[web](https://example.com)[local](note.md)":   {"note.md"},
		"[web](https://example.com) [local](note.md)":  {"note.md"},
		"[web](https://e.com/a_(b))[local](note.md)":   {"note.md"},
		"[web](<https://example.com>)[local](note.md)": {"note.md"},
		"<https://example.com>[local](note.md)":        {"note.md"},
		"(https://example.com)[[note]]":                {"note"},
		"![pic](p.png)[local](note.md)":                {"p.png", "note.md"},
		"![pic](https://e.com/p.png)[local](note.md)":  {"note.md"},
		"[![pic](https://e.com/p.png)](note.md)":       {"note.md"},
		"[local](note.md)text":                         {"note.md"},
		"text[local](note.md), https://example.com.":   {"note.md"},
		"[a](x.md)[b](y.md)":                           {"x.md", "y.md"},
		"[[x]][[y]]":                                   {"x", "y"},
		"[local](note.md) starts and [b](y.md) ends":   {"note.md", "y.md"},
		"https://example.com [local](note.md)":         {"note.md"},
		"[see https://example.com](note.md)":           {"note.md"},
		"https://e.com/a](q=[[no]]) [[yes]]":           {"yes"},
		"https://e.com/a(b?q=[[no]]&x=1 [[yes]]":       {"yes"},
		"https://example.com/search(q=[[no]]) [[yes]]": {"yes"},
		"https://e.com/a(b(c[[no]])) [local](note.md)": {"note.md"},
		"(see https://e.com/x(1))[local](note.md)":     {"note.md"},
		"[local](note.md)\n[b](y.md)\n":                {"note.md", "y.md"},
	} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

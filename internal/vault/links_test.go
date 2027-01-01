package vault

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestParseNoteLinks(t *testing.T) {
	body := "---\nid: n-1\ntype: Person\ntitle: Ada\nrelated: \"[[not a body link]]\"\n---\n" +
		"See [[Bo]] and [[dir/Cy#Work|my Cy]].\n" +
		"![[pic.png]] [text](../x%20y.md#h \"t\") <b>\n" +
		"é [z](<a b.md>) [web](https://example.com/a.md) [mail](mailto:a@b) [self](#top) [p](//host/x)\n" +
		"`[[code]]` ``a ` [[code]] ``\n" +
		"```\n[[fenced]]\n```\n" +
		"~~~\n[also](fenced.md)\n~~~\n" +
		"[[#heading only]] [[]]\n"
	n := ParseNote([]byte(body))
	if n.ID != "n-1" || n.Type != "Person" || n.Title != "Ada" {
		t.Errorf("properties = %q %q %q", n.ID, n.Type, n.Title)
	}
	var got []string
	for _, l := range n.Links {
		got = append(got, fmt.Sprintf("%d:%d %s|%s|%s wiki=%v embed=%v", l.Line, l.Column, l.Target, l.Anchor, l.Label, l.Wiki, l.Embed))
		if body[l.Offset:l.Offset+len(l.Raw)] != l.Raw {
			t.Errorf("offset %d does not hold %q", l.Offset, l.Raw)
		}
	}
	want := []string{
		"7:5 Bo|| wiki=true embed=false",
		"7:16 dir/Cy|Work|my Cy wiki=true embed=false",
		"8:1 pic.png|| wiki=true embed=true",
		"8:14 ../x y.md|h|text wiki=false embed=false",
		"9:3 a b.md||z wiki=false embed=false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("links:\n%s", strings.Join(got, "\n"))
	}
}

func TestParseNoteWithoutFrontMatter(t *testing.T) {
	for body, title := range map[string]string{
		"# A heading\ntext":            "A heading",
		"text\n":                       "",
		"---\nnot: [closed\n---\n# B":  "B",
		"---\nno end\n# C":             "C",
		"---\nid: 12\ntitle: [a]\n---": "",
	} {
		if n := ParseNote([]byte(body)); n.Title != title {
			t.Errorf("%q: title %q, want %q", body, n.Title, title)
		}
	}
	if n := ParseNote([]byte("---\nid: 12\n---\n")); n.ID != "12" {
		t.Errorf("a numeric id is an id: %q", n.ID)
	}
}

func TestResolve(t *testing.T) {
	idx := NewTargets([]string{"a/Ada.md", "b/Ada.md", "a/Bo.md", "Cy.md", "a/Cy.md", "img/pic.png", "a/note.v2.md"})
	for _, c := range []struct {
		from, target string
		wiki         bool
		want         string
	}{
		{"a/x.md", "Bo", true, "explicit a/Bo.md"},
		{"x.md", "a/Bo", true, "explicit a/Bo.md"},
		{"x.md", "a/Bo.md", true, "explicit a/Bo.md"},
		{"x.md", "Cy", true, "explicit Cy.md"},               // an exact path wins over names
		{"x.md", "Ada", true, "ambiguous a/Ada.md,b/Ada.md"}, // never one of the two
		{"a/x.md", "Ada", true, "ambiguous a/Ada.md,b/Ada.md"},
		{"x.md", "pic.png", true, "explicit img/pic.png"},
		{"x.md", "note.v2", true, "explicit a/note.v2.md"},
		{"x.md", "bo", true, "explicit a/Bo.md"},
		{"x.md", "Nobody", true, "unresolved"},
		{"a/x.md", "Bo.md", false, "explicit a/Bo.md"},
		{"a/x.md", "Cy.md", false, "explicit a/Cy.md"}, // Markdown is relative to its note
		{"a/x.md", "../Cy.md", false, "explicit Cy.md"},
		{"a/x.md", "/Cy.md", false, "explicit Cy.md"},
		{"a/x.md", "../../Cy.md", false, "unresolved"},
		{"x.md", "gone/Bo.md", false, "unresolved"},
	} {
		r := idx.Resolve(c.from, Link{Target: c.target, Wiki: c.wiki})
		got := string(r.Status)
		if r.Path != "" {
			got += " " + r.Path
		}
		if len(r.Candidates) > 0 {
			got += " " + strings.Join(r.Candidates, ",")
		}
		if got != c.want {
			t.Errorf("%s -> %q (wiki %v) = %s, want %s", c.from, c.target, c.wiki, got, c.want)
		}
	}
}

func TestResolveWikiWithoutCase(t *testing.T) {
	idx := NewTargets([]string{
		"fern.md", "plants/Fern.md", "pond/Newt.md", "woods/newt.md",
		"plants/Moos.md", "plants/moos.md", "plants/straße.md", "img/map.png",
	})
	for _, tt := range []struct {
		target string
		wiki   bool
		want   Resolution
	}{
		{"Fern", true, Resolution{Status: Explicit, Path: "plants/Fern.md"}},
		{"FERN", true, Resolution{Status: Ambiguous, Candidates: []string{"fern.md", "plants/Fern.md"}}},
		{"/FERN", true, Resolution{Status: Explicit, Path: "fern.md", CaseInsensitive: true}},
		{"NEWT", true, Resolution{Status: Ambiguous, Candidates: []string{"pond/Newt.md", "woods/newt.md"}}},
		{"plants/MOOS", true, Resolution{Status: Ambiguous, Candidates: []string{"plants/Moos.md", "plants/moos.md"}}},
		{"plants/Moos", true, Resolution{Status: Explicit, Path: "plants/Moos.md"}},
		{"PLANTS/fern.MD", true, Resolution{Status: Explicit, Path: "plants/Fern.md", CaseInsensitive: true}},
		{"STRASSE", true, Resolution{Status: Explicit, Path: "plants/straße.md", CaseInsensitive: true}},
		{"PLANTS/fern.MD", false, Resolution{Status: Unresolved}},
		{"MAP.PNG", true, Resolution{Status: Unresolved}},
		{"../FERN", true, Resolution{Status: Unresolved}},
	} {
		got := idx.Resolve("index.md", Link{Target: tt.target, Wiki: tt.wiki})
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q (wiki %v) = %+v, want %+v", tt.target, tt.wiki, got, tt.want)
		}
	}
}

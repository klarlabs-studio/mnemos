package vault

import (
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// Link is one link as written in a note.
type Link struct {
	Line   int    `json:"line"`
	Column int    `json:"column"` // in characters, from 1
	Offset int    `json:"offset"` // in bytes, from the start of the file
	Raw    string `json:"raw"`
	Target string `json:"target"`
	Anchor string `json:"anchor,omitempty"`
	Label  string `json:"label,omitempty"`
	Wiki   bool   `json:"wiki"`
	Embed  bool   `json:"embed,omitempty"`
}

// Note is what a note says about itself: the explicit ID, type and title of its
// front matter, and its links.
type Note struct {
	ID, Type, Title string
	Links           []Link
	BadProperties   bool // front matter that could not be read
}

var (
	wikiLink = regexp.MustCompile(`!?\[\[[^\[\]]*\]\]`)
	mdLink   = regexp.MustCompile(`!?\[((?:[^\[\]]|!?\[(?:[^\[\]]|\[[^\[\]]*\])*\](?:\([^()]*\))?)*)\]\((<[^<>]*>|(?:[^()\s]|\([^()\s]*\))*)(?:\s+(?:"[^"]*"|'[^']*'|\([^()]*\)))?\)`)
	scheme   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	codeSpan = regexp.MustCompile("``(?:[^`]|`[^`])*``|`[^`]*`")
)

// ParseNote reads a note's properties and links. Links inside code are text.
func ParseNote(body []byte) Note {
	var n Note
	text := string(body)
	offset, line := 0, 0
	if rest, marked := strings.CutPrefix(text, "\ufeff"); marked {
		offset, text = len(text)-len(rest), rest
	}
	if front, rest, ok := frontMatter(text); ok {
		var p map[string]yaml.Node
		if yaml.Unmarshal([]byte(front), &p) == nil {
			n.ID, n.Type, n.Title = scalar(p["id"]), scalar(p["type"]), scalar(p["title"])
		} else {
			n.BadProperties = true
		}
		head := text[:len(text)-len(rest)]
		offset += len(head)
		line = strings.Count(head, "\n")
		text = rest
	}
	fence := ""
	for _, l := range strings.SplitAfter(text, "\n") {
		line++
		start := offset
		offset += len(l)
		mark := strings.TrimLeft(l, " ")
		if fence != "" {
			// Only the same character, at least as long, and nothing after it.
			if rest, ok := strings.CutPrefix(mark, fence); ok && strings.TrimSpace(strings.TrimLeft(rest, fence[:1])) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(mark, "```") || strings.HasPrefix(mark, "~~~") {
			after := strings.TrimLeft(mark, mark[:1])
			// Backticks further on make it code within the line, not a block.
			if mark[0] != '`' || !strings.Contains(after, "`") {
				fence = mark[:len(mark)-len(after)]
				continue
			}
		}
		if n.Title == "" && strings.HasPrefix(l, "# ") {
			n.Title = strings.TrimSpace(l[2:])
		}
		n.Links = append(n.Links, lineLinks(l, line, start)...)
	}
	return n
}

// frontMatter splits a leading block between two "---" lines from the rest.
func frontMatter(text string) (front, rest string, ok bool) {
	first, after, found := strings.Cut(text, "\n")
	if !found || strings.TrimRight(first, "\r") != "---" {
		return "", text, false
	}
	for i := 0; i < len(after); {
		end := strings.IndexByte(after[i:], '\n')
		next := len(after)
		if end >= 0 {
			next = i + end + 1
		}
		if strings.TrimRight(after[i:next], "\r\n") == "---" {
			return after[:i], after[next:], true
		}
		i = next
	}
	return "", text, false
}

// scalar is a property as it is written, so that a date stays the text it is.
func scalar(n yaml.Node) string {
	if n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func lineLinks(l string, line, start int) []Link {
	// Blank out code spans, keeping positions.
	plain := codeSpan.ReplaceAllStringFunc(l, func(s string) string { return strings.Repeat(" ", len(s)) })
	var out []Link
	add := func(at int, link Link) {
		link.Line, link.Column, link.Offset = line, utf8.RuneCountInString(l[:at])+1, start+at
		out = append(out, link)
	}
	for _, m := range wikiLink.FindAllStringIndex(plain, -1) {
		raw := l[m[0]:m[1]]
		inner := strings.TrimSuffix(strings.SplitN(raw, "[[", 2)[1], "]]")
		target, label, _ := strings.Cut(inner, "|")
		target, anchor, _ := strings.Cut(strings.TrimSuffix(target, `\`), "#") // "\|" in a table
		if target = strings.TrimSpace(target); target == "" {
			continue // a heading of the same note, or nothing
		}
		add(m[0], Link{Raw: raw, Target: norm.NFC.String(target), Anchor: anchor, Label: label, Wiki: true, Embed: raw[0] == '!'})
	}
	var markdown func(from, to int)
	markdown = func(from, to int) {
		for _, m := range mdLink.FindAllStringSubmatchIndex(plain[from:to], -1) {
			at, raw := from+m[0], l[from+m[0]:from+m[1]]
			markdown(from+m[2], from+m[3]) // a linked picture is two links
			dest := strings.Trim(l[from+m[4]:from+m[5]], "<>")
			if scheme.MatchString(dest) || strings.HasPrefix(dest, "//") {
				continue
			}
			target, anchor, _ := strings.Cut(dest, "#")
			if decoded, err := url.PathUnescape(target); err == nil {
				target = decoded
			}
			if target == "" {
				continue
			}
			add(at, Link{Raw: raw, Target: norm.NFC.String(target), Anchor: anchor, Label: l[from+m[2] : from+m[3]], Embed: raw[0] == '!'})
		}
	}
	markdown(0, len(plain))
	sort.Slice(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	return out
}

// Status says how many files a link names.
type Status string

// Explicit links name one file, unresolved ones none, ambiguous ones several.
const (
	Explicit   Status = "explicit"
	Unresolved Status = "unresolved"
	Ambiguous  Status = "ambiguous"
)

// Resolution is where a link leads. An ambiguous link leads nowhere: its
// candidates are listed and none is chosen.
type Resolution struct {
	Status     Status   `json:"status"`
	Path       string   `json:"path,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
}

// Targets are the files links can name.
type Targets struct {
	paths map[string]bool
	notes map[string][]string // a note's path without its ending
	names map[string][]string // file name, and a note's name without its ending
}

// NewTargets indexes the vault's paths.
func NewTargets(paths []string) Targets {
	t := Targets{paths: map[string]bool{}, notes: map[string][]string{}, names: map[string][]string{}}
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	for _, p := range sorted {
		t.paths[p] = true
		if short, ok := noteName(p); ok {
			t.notes[short] = append(t.notes[short], p)
		}
		name := path.Base(p)
		t.names[name] = append(t.names[name], p)
		if short, ok := noteName(name); ok {
			t.names[short] = append(t.names[short], p)
		}
	}
	return t
}

func noteName(name string) (string, bool) {
	switch ext := path.Ext(name); strings.ToLower(ext) {
	case ".md", ".markdown":
		return strings.TrimSuffix(name, ext), true
	}
	return "", false
}

// Resolve finds what a link in the note at from names: first an exact path,
// then a unique file name.
func (t Targets) Resolve(from string, l Link) Resolution {
	target, rooted := strings.CutPrefix(l.Target, "/")
	exact := path.Clean(target)
	if !l.Wiki && !rooted {
		exact = path.Join(path.Dir(from), target)
	}
	if exact == ".." || strings.HasPrefix(exact, "../") {
		return Resolution{Status: Unresolved}
	}
	if t.paths[exact] {
		return Resolution{Status: Explicit, Path: exact}
	}
	if found := t.notes[exact]; len(found) > 0 {
		return among(found)
	}
	if rooted || strings.Contains(target, "/") {
		return Resolution{Status: Unresolved}
	}
	return among(t.names[target])
}

// among is one file, none, or several of which none is chosen.
func among(found []string) Resolution {
	switch len(found) {
	case 0:
		return Resolution{Status: Unresolved}
	case 1:
		return Resolution{Status: Explicit, Path: found[0]}
	default:
		return Resolution{Status: Ambiguous, Candidates: found}
	}
}

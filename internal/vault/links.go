package vault

import (
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
	"github.com/yuin/goldmark/v2/util"
	"golang.org/x/text/cases"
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
	mdLink   = regexp.MustCompile(`!?\[((?:[^\[\]]|!?\[(?:[^\[\]]|\[[^\[\]]*\])*\](?:\([^()]*\))?)*)\]\((<[^<>]*>|(?:\\[^\s]|[^()\\\s]|\((?:[^()\s]|\((?:[^()\s]|\([^()\s]*\))*\))*\))*)(?:\s+(?:"[^"]*"|'[^']*'|\([^()]*\)))?\)`)
	escape   = regexp.MustCompile(`\\([!-/:-@\[-\x60{-~])`) // a backslash before punctuation
	htmlTag  = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9-]*(?:\s+[A-Za-z_:][A-Za-z0-9_.:-]*(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>\x60]+))?)*\s*/?>`)
	attrVal  = regexp.MustCompile(`=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>\x60]+)`)
	autolink = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9+.-]+:[^\s<>]*>`)
	inText   = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]+://`)
	scheme   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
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
		p, ok := properties(front)
		n.ID, n.Type, n.Title, n.BadProperties = strings.Clone(scalar(p["id"])), strings.Clone(scalar(p["type"])), strings.Clone(scalar(p["title"])), !ok
		head := text[:len(text)-len(rest)]
		offset += len(head)
		line = strings.Count(head, "\n")
		text = rest
	}
	// Markdown decides what is code; links are looked for in the rest.
	plain, heading, blocks := withoutCode(text)
	plain = withoutAutolinks(withoutAttributes(withoutComments(plain)))
	if n.Title == "" {
		n.Title = heading
	}
	// Block by block: a link's label may wrap onto the next line, and never
	// reaches over an empty one or into the next block.
	start, first := 0, line+1
	flush := func(end int) {
		if end > start {
			n.Links = append(n.Links, blockLinks(text[start:end], plain[start:end], first, offset+start)...)
		}
	}
	for at := 0; at < len(text); {
		end := len(text)
		if nl := strings.IndexByte(text[at:], '\n'); nl >= 0 {
			end = at + nl + 1
		}
		line++
		switch {
		case strings.TrimSpace(text[at:end]) == "":
			flush(at)
			start, first = end, line+1
		case blocks[at] && at > start:
			flush(at)
			start, first = at, line
		}
		at = end
	}
	flush(len(text))
	return n
}

// codeParser is goldmark's Markdown parser with its block parsers and the
// inline parsers that bear on what is code. Links are found by our own
// patterns. Without link reference definitions: their time grows with the
// square of the note.
var codeParser = parser.New(
	parser.WithDefaultParsers(false),
	parser.WithBlockParsers(
		util.Prioritized(parser.NewSetextHeadingParser(), 100),
		util.Prioritized(parser.NewThematicBreakParser(), 200),
		util.Prioritized(parser.NewListParser(), 300),
		util.Prioritized(parser.NewListItemParser(), 400),
		util.Prioritized(parser.NewCodeBlockParser(), 500),
		util.Prioritized(parser.NewATXHeadingParser(), 600),
		util.Prioritized(parser.NewFencedCodeBlockParser(), 700),
		util.Prioritized(parser.NewBlockquoteParser(), 800),
		util.Prioritized(parser.NewHTMLBlockParser(), 900),
		util.Prioritized(parser.NewParagraphParser(), 1000),
	),
	parser.WithInlineParsers(
		util.Prioritized(parser.NewCodeSpanParser(), 100),
		util.Prioritized(parser.NewAutoLinkParser(), 300),
		util.Prioritized(parser.NewRawHTMLParser(), 400),
	),
)

// withoutCode returns text with its code blocks and code spans blanked, so
// that positions stay, the first first-level heading, and where lines begin
// that start a block or follow a heading or a break.
func withoutCode(body string) (plain, heading string, blocks map[int]bool) {
	source := []byte(body)
	out := []byte(body)
	blank := func(from, to int) {
		for i := from; i < to && i < len(out); i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = ' '
			}
		}
	}
	blocks = map[int]bool{}
	begin := func(at int) {
		if at >= 0 && at <= len(body) {
			blocks[strings.LastIndexByte(body[:at], '\n')+1] = true
		}
	}
	nextLine := func(at int) int {
		if nl := strings.IndexByte(body[at:], '\n'); nl >= 0 {
			return at + nl + 1
		}
		return len(body)
	}
	// Walk does not fail: the visitor returns no error.
	_ = ast.Walk(codeParser.Parse(source), func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if block, ok := node.(ast.BlockNode); ok {
			// A heading is one line or two: what follows starts anew, as does
			// the block after a thematic break.
			if lines := block.Source(); len(lines) > 0 {
				begin(lines[0].Start)
				if _, ok := node.(*ast.Heading); ok {
					begin(nextLine(lines[len(lines)-1].Start))
				}
			}
			if _, ok := node.(*ast.ThematicBreak); ok && block.Pos() >= 0 {
				begin(block.Pos())
				begin(nextLine(block.Pos()))
			}
		}
		switch t := node.(type) {
		case *ast.CodeBlock:
			// The rest of the opening line belongs to a fenced block.
			if info := t.Info.Index(); !t.Info.IsOwned() {
				blank(info.Start, info.Stop)
			}
			for _, line := range t.Value.Segments() {
				blank(line.Start, line.Stop)
			}
		case *ast.CodeSpan:
			for _, part := range t.Value.Indices() {
				blank(part.Start, part.Stop)
			}
		case *ast.Heading:
			if lines := t.Source(); heading == "" && t.Level == 1 && len(lines) > 0 {
				heading = strings.TrimSpace(string(lines[0].Bytes(source)))
			}
		}
		return ast.WalkContinue, nil
	})
	return string(out), heading, blocks
}

// withoutAttributes blanks the values of attributes in HTML tags, keeping positions.
// The tags themselves stay: "<a b.md>" may be a link's destination.
func withoutAttributes(plain string) string {
	if !strings.Contains(plain, "<") {
		return plain
	}
	out := []byte(plain)
	for _, tag := range htmlTag.FindAllStringIndex(plain, -1) {
		for _, value := range attrVal.FindAllStringIndex(plain[tag[0]:tag[1]], -1) {
			for i := tag[0] + value[0]; i < tag[0]+value[1]; i++ {
				if out[i] != '\n' && out[i] != '\r' {
					out[i] = ' '
				}
			}
		}
	}
	return string(out)
}

// withoutAutolinks blanks addresses in angle brackets, keeping positions:
// brackets in one are part of it.
func withoutAutolinks(plain string) string {
	if !strings.Contains(plain, "<") {
		return plain
	}
	return autolink.ReplaceAllStringFunc(plain, func(found string) string {
		return strings.Repeat(" ", len(found))
	})
}

// bareAddresses are the spans of addresses written as they are. One ends at a
// space or at a parenthesis it did not open. Markdown does not make them
// links, so they bar only a "[[" that starts inside one.
func bareAddresses(plain string) [][2]int {
	var out [][2]int
	if !strings.Contains(plain, "://") {
		return nil
	}
	for _, m := range inText.FindAllStringIndex(plain, -1) {
		if len(out) > 0 && m[0] < out[len(out)-1][1] {
			continue
		}
		end, depth := m[1], 0
		for ; end < len(plain) && depth >= 0; end++ {
			switch plain[end] {
			case ' ', '\t', '\r', '\n', '<', '>':
				depth = -2
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		if depth < 0 {
			end-- // what ended it is not part of it
		}
		out = append(out, [2]int{m[0], end})
	}
	return out
}

// withoutComments blanks HTML comments that are closed, keeping positions.
// Code is already blank, so a marker in code opens none.
func withoutComments(plain string) string {
	if !strings.Contains(plain, "<!--") {
		return plain
	}
	out := []byte(plain)
	for at := 0; ; {
		open := strings.Index(plain[at:], "<!--")
		if open < 0 {
			break
		}
		open += at
		end := strings.Index(plain[open+2:], "-->")
		if end < 0 {
			break
		}
		at = open + 2 + end + 3
		for i := open; i < at; i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = ' '
			}
		}
	}
	return string(out)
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

// maxHeader bounds the front matter that is read.
const maxHeader = 64 << 10

// properties reads front matter without the library's decoding into a map,
// which compares every pair of keys and keeps an error for each repeat.
func properties(front string) (map[string]yaml.Node, bool) {
	var doc yaml.Node
	if len(front) > maxHeader || yaml.Unmarshal([]byte(front), &doc) != nil {
		return nil, false
	}
	if len(doc.Content) == 0 {
		return nil, true // nothing but comments
	}
	m := doc.Content[0]
	if m.Kind != yaml.MappingNode {
		return nil, m.Tag == "!!null"
	}
	out := make(map[string]yaml.Node, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		key := m.Content[i].Value
		if _, twice := out[key]; twice {
			return nil, false
		}
		out[key] = *m.Content[i+1]
	}
	return out, true
}

// scalar is a property as it is written, so that a date stays the text it is.
func scalar(n yaml.Node) string {
	if n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func blockLinks(l, plain string, line, start int) []Link {
	var out []Link
	add := func(at int, link Link) {
		link.Offset = start + at
		// Copies: a slice would keep the whole note in memory.
		link.Raw, link.Target = strings.Clone(link.Raw), strings.Clone(link.Target)
		link.Anchor, link.Label = strings.Clone(link.Anchor), strings.Clone(link.Label)
		out = append(out, link)
	}
	// A bracket after an odd number of backslashes is text.
	escaped := func(at int) bool {
		n := 0
		for at > n && l[at-n-1] == '\\' {
			n++
		}
		return n%2 == 1
	}
	addresses, next := bareAddresses(plain), 0
	for _, m := range wikiLink.FindAllStringIndex(plain, -1) {
		for next < len(addresses) && addresses[next][1] <= m[0] {
			next++
		}
		if next < len(addresses) && addresses[next][0] < m[0] {
			continue // brackets of an address
		}
		if escaped(m[0]) {
			if l[m[0]] != '!' {
				continue
			}
			m[0]++ // "\![[x]]" is "!" and a link
		}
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
			if escaped(at) {
				if raw[0] != '!' {
					continue
				}
				at, raw = at+1, raw[1:]
			}
			dest := strings.Trim(l[from+m[4]:from+m[5]], "<>")
			if scheme.MatchString(dest) || strings.HasPrefix(dest, "//") {
				continue
			}
			target, anchor, _ := strings.Cut(dest, "#")
			target = escape.ReplaceAllString(target, "$1")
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
	// Lines and columns in one pass over the block, however many links it holds.
	counted, column := 0, 1
	for i := range out {
		at := out[i].Offset - start
		passed := l[counted:at]
		if nl := strings.LastIndexByte(passed, '\n'); nl >= 0 {
			line += strings.Count(passed, "\n")
			passed, column = passed[nl+1:], 1
		}
		column += utf8.RuneCountInString(passed)
		counted, out[i].Line, out[i].Column = at, line, column
	}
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
	Status          Status   `json:"status"`
	Path            string   `json:"path,omitempty"`
	Candidates      []string `json:"candidates,omitempty"`
	More            int      `json:"more_candidates,omitempty"` // beyond those listed
	CaseInsensitive bool     `json:"case_insensitive,omitempty"`
}

// Targets are the files links can name.
type Targets struct {
	paths       map[string]bool
	notes       map[string][]string // a note's path without its ending
	names       map[string][]string // file name, and a note's name without its ending
	foldedPaths map[string][]string // note paths with and without their endings
	foldedNames map[string][]string // note names with and without their endings
}

// NewTargets indexes the vault's paths.
func NewTargets(paths []string) Targets {
	t := Targets{
		paths:       map[string]bool{},
		notes:       map[string][]string{},
		names:       map[string][]string{},
		foldedPaths: map[string][]string{},
		foldedNames: map[string][]string{},
	}
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	for _, p := range sorted {
		t.paths[p] = true
		if short, ok := noteName(p); ok {
			t.notes[short] = append(t.notes[short], p)
			for _, spelling := range []string{p, short} {
				key := foldTarget(spelling)
				t.foldedPaths[key] = append(t.foldedPaths[key], p)
			}
		}
		name := path.Base(p)
		t.names[name] = append(t.names[name], p)
		if short, ok := noteName(name); ok {
			t.names[short] = append(t.names[short], p)
			for _, spelling := range []string{name, short} {
				key := foldTarget(spelling)
				t.foldedNames[key] = append(t.foldedNames[key], p)
			}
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

// foldTarget is s without its case. A Caser must not be shared between
// goroutines, so each call makes its own.
func foldTarget(s string) string {
	return norm.NFC.String(cases.Fold().String(s))
}

// Resolve finds what a link in the note at from names: first an exact path,
// then an exact file name. A wiki link with no exact match can name a note
// without matching its case.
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
	qualified := rooted || strings.Contains(target, "/")
	if !qualified {
		if found := t.names[target]; len(found) > 0 {
			return among(found)
		}
	}
	if !l.Wiki {
		return Resolution{Status: Unresolved}
	}
	var found []string
	if qualified {
		found = t.foldedPaths[foldTarget(exact)]
	} else {
		found = t.foldedNames[foldTarget(target)]
	}
	res := among(found)
	res.CaseInsensitive = res.Status == Explicit
	return res
}

// among is one file, none, or several of which none is chosen.
func among(found []string) Resolution {
	switch len(found) {
	case 0:
		return Resolution{Status: Unresolved}
	case 1:
		return Resolution{Status: Explicit, Path: found[0]}
	default:
		r := Resolution{Status: Ambiguous, Candidates: found}
		if len(found) > maxCandidates {
			r.Candidates, r.More = found[:maxCandidates], len(found)-maxCandidates
		}
		return r
	}
}

// maxCandidates bounds what one ambiguous link lists: a note can repeat it
// thousands of times.
const maxCandidates = 10

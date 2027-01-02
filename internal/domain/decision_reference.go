package domain

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ReferenceKind says what a decision's reference names (ADR 0051).
type ReferenceKind string

const (
	// ReferenceTask is an issue: owner/repo#number.
	ReferenceTask ReferenceKind = "task"
	// ReferencePullRequest is a pull request: owner/repo#number.
	ReferencePullRequest ReferenceKind = "pull_request"
	// ReferenceCommit is a commit: owner/repo@<full commit id>.
	ReferenceCommit ReferenceKind = "commit"
	// ReferenceADR is a decision record in a repository: owner/repo:path.
	ReferenceADR ReferenceKind = "adr"
)

// referenceForms are the exact forms, shown whenever one is refused.
var referenceForms = map[ReferenceKind]string{
	ReferenceTask:        "owner/repo#number",
	ReferencePullRequest: "owner/repo#number",
	ReferenceCommit:      "owner/repo@<full commit id>",
	ReferenceADR:         "owner/repo:path/to/file.md",
}

// ReferenceOrigin says how a reference came to its decision.
type ReferenceOrigin string

const (
	// ReferenceGiven was named by whoever recorded or linked the decision.
	ReferenceGiven ReferenceOrigin = "given"
	// ReferenceSuggested was found in the text and not confirmed.
	ReferenceSuggested ReferenceOrigin = "suggested"
)

// MaxDecisionReferences is how many references a decision holds, given and
// suggested together.
const MaxDecisionReferences = 32

// maxReferenceLength is in characters.
const maxReferenceLength = 512

// ErrInvalidReference marks a reference whose form is not exact.
var ErrInvalidReference = errors.New("invalid reference")

// Reference names the work a decision belongs to. It is data: nothing opens,
// fetches or runs it, and it adds nothing to anyone's trust.
type Reference struct {
	Kind ReferenceKind
	Ref  string
}

// String returns the form ParseReference reads.
func (r Reference) String() string { return string(r.Kind) + "=" + r.Ref }

// DecisionReference is a reference as a decision carries it, with who put it
// there and when.
type DecisionReference struct {
	Reference
	Origin ReferenceOrigin
	By     WrittenBy
	At     time.Time
}

var (
	// GitHub's rules: an owner has letters, digits and single hyphens inside; a
	// repository also has dots and underscores.
	repositoryForm = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){0,38}/[a-z0-9._-]{1,100}$`)
	numberForm     = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	commitForm     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// ParseReference reads "kind=ref", such as task=owner/repo#633. A short or
// unclear form is an error that names the exact one; nothing is filled in.
func ParseReference(raw string) (Reference, error) {
	kind, ref, found := strings.Cut(strings.TrimSpace(raw), "=")
	if !found {
		return Reference{}, fmt.Errorf("%w %q: write <kind>=<reference>, for example task=owner/repo#123; the kinds are task, pull_request, commit and adr", ErrInvalidReference, clip(raw))
	}
	return NewReference(ReferenceKind(strings.TrimSpace(kind)), ref)
}

// NewReference returns the stored form of ref: owner, repository and commit id
// in lower case, because GitHub ignores their case.
func NewReference(kind ReferenceKind, ref string) (Reference, error) {
	form, known := referenceForms[kind]
	if !known {
		return Reference{}, fmt.Errorf("%w: unknown kind %q; the kinds are task, pull_request, commit and adr", ErrInvalidReference, clip(string(kind)))
	}
	ref = strings.TrimSpace(ref)
	refused := fmt.Errorf("%w %q: a %s has the form %s", ErrInvalidReference, clip(ref), kind, form)
	if utf8.RuneCountInString(ref) > maxReferenceLength {
		return Reference{}, fmt.Errorf("%w: it has more than %d characters", ErrInvalidReference, maxReferenceLength)
	}
	if !utf8.ValidString(ref) || strings.ContainsFunc(ref, func(r rune) bool { return BreaksLine(r) || !unicode.IsPrint(r) }) {
		return Reference{}, refused
	}
	separator := map[ReferenceKind]string{ReferenceTask: "#", ReferencePullRequest: "#", ReferenceCommit: "@", ReferenceADR: ":"}[kind]
	repository, rest, found := strings.Cut(ref, separator)
	repository = strings.ToLower(repository)
	if name := repository[strings.Index(repository, "/")+1:]; !found || !repositoryForm.MatchString(repository) || name == "." || name == ".." {
		return Reference{}, refused
	}
	switch kind {
	case ReferenceTask, ReferencePullRequest:
		if !numberForm.MatchString(rest) {
			return Reference{}, refused
		}
	case ReferenceCommit:
		if rest = strings.ToLower(rest); !commitForm.MatchString(rest) {
			return Reference{}, refused
		}
	case ReferenceADR:
		// One spelling for one file: no absolute path, no "..", no "a//b".
		if rest == "" || rest == "." || strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "..") ||
			strings.Contains(rest, `\`) || path.Clean(rest) != rest || rest != strings.TrimSpace(rest) {
			return Reference{}, refused
		}
	}
	return Reference{Kind: kind, Ref: repository + separator + rest}, nil
}

// clip keeps an error about an overlong or strange value readable.
func clip(s string) string {
	const most = 80
	s = strings.Map(func(r rune) rune {
		if BreaksLine(r) {
			return '�'
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	if utf8.RuneCountInString(s) > most {
		return string([]rune(s)[:most]) + "…"
	}
	return s
}

// ReferenceChange is what a line in a reference's history says.
type ReferenceChange string

const (
	// ReferenceWasGiven is a reference named by whoever recorded or linked it.
	ReferenceWasGiven ReferenceChange = "given"
	// ReferenceWasSuggested is a reference found in the text.
	ReferenceWasSuggested ReferenceChange = "suggested"
	// ReferenceWasAccepted is a suggestion somebody confirmed.
	ReferenceWasAccepted ReferenceChange = "accepted"
	// ReferenceWasRemoved is a link taken away. It stays readable here.
	ReferenceWasRemoved ReferenceChange = "removed"
)

// DecisionReferenceChange is one change to a decision's references.
type DecisionReferenceChange struct {
	Reference
	Change ReferenceChange
	By     WrittenBy
	At     time.Time
}

// ErrTooManyReferences is returned when a decision would hold more references
// than it may.
var ErrTooManyReferences = fmt.Errorf("a decision holds at most %d references", MaxDecisionReferences)

// ErrReferenceNotFound is returned when a reference to remove is not there.
var ErrReferenceNotFound = errors.New("reference not found")

// AddReferences returns what adding refs to a decision that has stored changes:
// the references to save, each new or accepted, and the lines for the history.
// A reference that is already there changes nothing, so its first author stays,
// and a suggestion never replaces a given one.
func AddReferences(stored []DecisionReference, refs []Reference, origin ReferenceOrigin, by WrittenBy, at time.Time) ([]DecisionReference, []DecisionReferenceChange, error) {
	has := make(map[Reference]ReferenceOrigin, len(stored)+len(refs))
	// A list is "oldest first" by these times alone, so each one saved is later
	// than every one before it, also where the clock has not moved since. Stores
	// keep microseconds.
	by, at = by.OrUnknown(), at.UTC().Truncate(time.Microsecond)
	for _, s := range stored {
		has[s.Reference] = s.Origin
		if !at.After(s.At) {
			at = s.At.Add(time.Microsecond)
		}
	}
	var save []DecisionReference
	var history []DecisionReferenceChange
	for _, r := range refs {
		exact, err := NewReference(r.Kind, r.Ref)
		if err != nil {
			return nil, nil, err
		}
		was, there := has[exact]
		change := ReferenceWasGiven
		switch {
		case !there && origin == ReferenceSuggested:
			change = ReferenceWasSuggested
		case there && was == ReferenceSuggested && origin == ReferenceGiven:
			change = ReferenceWasAccepted
		case there:
			continue
		}
		has[exact] = origin
		save = append(save, DecisionReference{Reference: exact, Origin: origin, By: by, At: at})
		history = append(history, DecisionReferenceChange{Reference: exact, Change: change, By: by, At: at})
		at = at.Add(time.Microsecond)
	}
	if len(has) > MaxDecisionReferences {
		return nil, nil, fmt.Errorf("%w, this would make %d", ErrTooManyReferences, len(has))
	}
	return save, history, nil
}

// FindReference returns the kinds a search for raw looks at, with the exact form
// of the reference. raw is "kind=ref", or "owner/repo#number" for a task or a
// pull request: GitHub numbers both in one sequence, and who searches may not
// know which it is.
func FindReference(raw string) ([]Reference, error) {
	if strings.Contains(raw, "=") && !strings.Contains(strings.SplitN(raw, "=", 2)[0], "/") {
		r, err := ParseReference(raw)
		if err != nil {
			return nil, err
		}
		return []Reference{r}, nil
	}
	task, err := NewReference(ReferenceTask, raw)
	if err != nil {
		return nil, fmt.Errorf("%w %q: search for owner/repo#number, or for <kind>=<reference>", ErrInvalidReference, clip(raw))
	}
	return []Reference{task, {Kind: ReferencePullRequest, Ref: task.Ref}}, nil
}

// IsReferenceInputError reports whether err is about what the caller gave: an
// unclear form, one reference too many, or one that is not there.
func IsReferenceInputError(err error) bool {
	return errors.Is(err, ErrInvalidReference) || errors.Is(err, ErrTooManyReferences) || errors.Is(err, ErrReferenceNotFound)
}

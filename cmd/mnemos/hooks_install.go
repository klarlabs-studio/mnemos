package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Claude Code settings.json hook installation. We merge Mnemos hook entries
// into the target settings file idempotently, preserving every other key, and
// back up the original before writing.

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

type hookMatcher struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// hookSpec describes one hook we install: the event it binds to, an optional
// matcher, the `mnemos hook <name>` sub-command it runs, and the wall-clock
// timeout Claude Code should allow it.
type hookSpec struct {
	Event   string // e.g. "UserPromptSubmit"
	Matcher string // optional; "" fires on all
	Sub     string // "recall" | "brief" | "capture"
	Timeout int    // seconds; must exceed the hook's own internal budget
}

// Hook timeouts, in seconds. Claude Code applies a 60s default when a hook
// omits one, which is *below* what `hook capture` budgets itself
// (defaultCaptureBudget, plus a 20s float-back) — so an unset timeout meant
// Claude Code SIGKILLed capture mid-pipeline and the session's knowledge was
// lost ("Hook cancelled"). Each
// value sits above the corresponding hook's internal context budget so the
// hook's own graceful, fail-open timeout is what actually governs; Claude
// Code's kill is only a last-resort backstop.
const (
	recallHookTimeout = 15 // hookRecall budgets 12s
	briefHookTimeout  = 25 // hookBrief budgets 10s + 8s doc sync-back
	// captureHookTimeout is the DEFAULT SessionEnd hook timeout: the default
	// capture budget (240s) plus the 20s float-back and a little slack. It is
	// the floor, not the value — captureHookTimeoutFor() raises it to track a
	// configured MNEMOS_CAPTURE_TIMEOUT.
	captureHookTimeout = 300
	// captureHookHeadroom is what the hook needs beyond the extraction budget
	// itself: the 20s opt-in float-back plus slack for process startup.
	captureHookHeadroom = 60 * time.Second
	// Stop/PreCompact only fork a detached worker and exit, so this bounds a
	// spawn rather than extraction. It fires after every assistant response,
	// so it must never be something the user can feel.
	incrementalHookTimeout = 5
)

// captureHookTimeoutFor returns the Claude Code hook timeout to install for
// SessionEnd capture, sized to the budget capture will actually use.
//
// This has to track the configuration rather than be a constant. The docs tell
// users raising MNEMOS_CAPTURE_TIMEOUT (capture.timeout) for a slow local model
// to re-run `mnemos init` so the hook timeout widens to match — but the timeout
// was hardcoded at 300s, so re-running init changed nothing and Claude Code
// still SIGKILLed capture at 300s, mid-pipeline, losing the whole session. That
// is the exact "Hook cancelled" regression this file was written to fix,
// reachable again through configuration.
func captureHookTimeoutFor(budget time.Duration) int {
	needed := int((budget + captureHookHeadroom).Seconds())
	if needed < captureHookTimeout {
		return captureHookTimeout
	}
	return needed
}

// hookSpecsFor returns the hook specs for the selected behaviors.
// behaviors is a set of "recall" | "brief" | "capture".
func hookSpecsFor(behaviors map[string]bool) []hookSpec {
	var specs []hookSpec
	if behaviors["recall"] {
		specs = append(specs, hookSpec{Event: "UserPromptSubmit", Sub: "recall", Timeout: recallHookTimeout})
	}
	if behaviors["brief"] {
		specs = append(specs, hookSpec{Event: "SessionStart", Matcher: "startup|resume|clear|compact", Sub: "brief", Timeout: briefHookTimeout})
	}
	if behaviors["capture"] {
		// The strategy decides how much capture machinery gets installed.
		// `off` installs none; `end` installs only the SessionEnd capture (the
		// original behavior, and the right one for a fast hosted model, where
		// per-turn capture would mean an API call per turn); `incremental`
		// adds Stop and PreCompact, which a slow local model needs because it
		// cannot extract a whole transcript in one request.
		switch captureStrategy() {
		case captureOff:
			// no capture hooks
		case captureIncremental:
			specs = append(specs,
				hookSpec{Event: "SessionEnd", Sub: "capture", Timeout: captureHookTimeoutFor(captureBudget())},
				// Both only spawn a detached worker and return, so their
				// timeout covers a fork, not extraction.
				hookSpec{Event: "Stop", Sub: "capture-incremental", Timeout: incrementalHookTimeout},
				hookSpec{Event: "PreCompact", Sub: "capture-incremental", Timeout: incrementalHookTimeout},
			)
		default: // captureAtEnd
			specs = append(specs, hookSpec{Event: "SessionEnd", Sub: "capture", Timeout: captureHookTimeoutFor(captureBudget())})
		}
	}
	return specs
}

// shellWord matches one word as shQuote writes it: quoted, or free of every
// character it would have quoted. An operator therefore ends the word, so a
// longer command line never passes for ours.
const shellWord = `(?:'[^']*'|\\'|[^ \t\n'"\\$\x60&|;<>()*?\[\]#~])+`

// ourCommand is the only form init has ever written (buildHookCommand).
var ourCommand = regexp.MustCompile(`^\s*(` + shellWord + `) hook ` +
	`(recall|brief|capture|capture-incremental|stop|pre-compact|prompt-submitted|session-start|session-end)` +
	`(?: --db ` + shellWord + `)?\s*$`)

// isMnemosHookCommand reports whether a settings command string is one we own,
// so re-running init replaces our entries instead of duplicating them. It has to
// run mnemos (or bin, the binary doing the install) and nothing else: another
// program's "hook brief", or our command inside a longer line, is not ours.
func isMnemosHookCommand(cmd, bin string) bool {
	m := ourCommand.FindStringSubmatch(cmd)
	if m == nil {
		return false
	}
	program := strings.ReplaceAll(strings.ReplaceAll(m[1], `'\''`, "\x00"), "'", "")
	program = strings.ReplaceAll(program, "\x00", "'")
	name := program[strings.LastIndexAny(program, `/\`)+1:]
	return program == bin || strings.TrimSuffix(name, ".exe") == "mnemos"
}

// buildHookCommand renders the shell command a hook runs. When inlineDSN is
// set (local SQLite/in-memory), it pins the brain via --db so the hook targets
// the same knowledge base regardless of the directory Claude Code launches it
// from. For credentialed DSNs it omits --db and lets the hook discover the DSN
// from the 0600 config file, keeping the secret out of settings.json.
func buildHookCommand(bin, dsn, sub string, inlineDSN bool) string {
	if inlineDSN {
		return fmt.Sprintf("%s hook %s --db %s", shQuote(bin), sub, shQuote(dsn))
	}
	return fmt.Sprintf("%s hook %s", shQuote(bin), sub)
}

// hooksInstalled says what installHooks did.
type hooksInstalled struct {
	Changed  bool     // the settings file was written
	Backup   string   // copy of the file as it was before this run; "" if none
	Notes    []string // what was changed, and what of the user's was kept
	Warnings []string // what needs the user's hand, also when nothing changed
}

// installHooks brings the Mnemos entries in settingsPath to the given specs.
// An entry that is there is updated where it stands: only the command and the
// values an earlier init wrote are changed, so a timeout, condition or message
// the user gave it stays. Everything that is not ours stays as written. A run
// that changes nothing writes nothing; one that does leaves a backup of the
// file as it was. inlineDSN pins the DSN into the hook command for
// credential-free backends; otherwise hooks discover it from the config file.
func installHooks(settingsPath, bin, dsn string, specs []hookSpec, inlineDSN bool) (result hooksInstalled, err error) {
	was, err := os.ReadFile(settingsPath) //nolint:gosec // operator's settings path
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	top, err := parseSettings(settingsPath, was)
	if err != nil {
		return result, err
	}

	hooks, err := readHooks(top["hooks"])
	if err != nil {
		return result, fmt.Errorf("read \"hooks\" in %s: %w; nothing was changed (fix it and re-run)", settingsPath, err)
	}
	m := &hookMerge{bin: bin, dsn: dsn, inlineDSN: inlineDSN, specs: specs, have: map[int]map[string]bool{}}
	events := make([]string, 0, len(hooks))
	for event := range hooks {
		events = append(events, event)
	}
	sort.Strings(events) // so that what is said comes in one order
	for _, event := range events {
		groups := hooks[event]
		kept := make([]json.RawMessage, 0, len(groups))
		for _, group := range groups {
			rest, err := m.group(event, group)
			if err != nil {
				return result, err
			}
			if rest != nil {
				kept = append(kept, rest)
			}
		}
		if len(kept) == 0 && len(groups) > 0 {
			delete(hooks, event)
			continue
		}
		hooks[event] = kept
	}
	for _, moved := range m.moved {
		group, err := encodeJSON(struct {
			Matcher string            `json:"matcher,omitempty"`
			Hooks   []json.RawMessage `json:"hooks"`
		}{moved.spec.Matcher, []json.RawMessage{moved.entry}})
		if err != nil {
			return result, err
		}
		hooks[moved.spec.Event] = append(hooks[moved.spec.Event], group)
	}
	for i, spec := range specs {
		if m.have[i] != nil {
			continue
		}
		group, err := encodeJSON(hookMatcher{
			Matcher: spec.Matcher,
			Hooks: []hookCommand{{
				Type:    "command",
				Command: buildHookCommand(bin, dsn, spec.Sub, inlineDSN),
				Timeout: spec.Timeout,
			}},
		})
		if err != nil {
			return result, err
		}
		hooks[spec.Event] = append(hooks[spec.Event], group)
		m.changed = true
		m.note("%s hook: added", spec.Sub)
	}
	// A warning is about the file as it is, so it holds with or without a write.
	result.Warnings = m.warnings
	if !m.changed {
		result.Notes = m.notes
		return result, nil
	}

	encoded, err := encodeJSON(hooks)
	if err != nil {
		return result, err
	}
	top["hooks"] = encoded

	if result.Backup, err = backupAndWrite(settingsPath, was, top); err != nil {
		return result, err
	}
	// Said only now: nothing has changed until the file is written.
	result.Changed, result.Notes = true, m.notes
	return result, nil
}

// hookMerge carries one run over the groups of a settings file.
type hookMerge struct {
	bin, dsn  string
	inlineDSN bool
	specs     []hookSpec
	have      map[int]map[string]bool // by spec: the user's additions of the entries kept
	moved     []movedEntry            // entries that need a group of their own
	changed   bool
	notes     []string
	warnings  []string
}

// movedEntry is one of ours taken out of a group it shared.
type movedEntry struct {
	spec  hookSpec
	entry json.RawMessage
}

func (m *hookMerge) note(format string, args ...any) {
	m.notes = append(m.notes, fmt.Sprintf(format, args...))
}

// subNames are the sub-commands older installs used for today's.
var subNames = map[string]string{
	"prompt-submitted": "recall",
	"session-start":    "brief",
	"session-end":      "capture",
	"stop":             "capture-incremental",
	"pre-compact":      "capture-incremental",
}

// ownTimeouts and ownMatchers are what init has written before. Anything else
// on one of our entries was chosen by the user.
var (
	ownTimeouts = map[string]int{
		"recall": recallHookTimeout, "brief": briefHookTimeout,
		"capture": captureHookTimeout, "capture-incremental": incrementalHookTimeout,
	}
	ownMatchers = map[string][]string{"brief": {"startup|resume"}}
)

// ours returns the sub-command of an entry that is one of ours.
func (m *hookMerge) ours(raw json.RawMessage) (sub string, ok bool) {
	f := exactFields(raw)
	var kind, command string
	// We never write args, so a hook that has them is not ours, and only a
	// command hook runs its command.
	_, args := f["args"]
	if args || json.Unmarshal(f["type"], &kind) != nil || kind != "command" ||
		json.Unmarshal(f["command"], &command) != nil || !isMnemosHookCommand(command, m.bin) {
		return "", false
	}
	sub = ourCommand.FindStringSubmatch(command)[2]
	if today, old := subNames[sub]; old {
		sub = today
	}
	return sub, true
}

// group returns the group as it should be, nil when nothing of it is left. A
// group without our hooks, or of a shape we do not know, stays byte for byte.
func (m *hookMerge) group(event string, group json.RawMessage) (json.RawMessage, error) {
	members, ok := objectMembers(group)
	if !ok {
		return group, nil
	}
	at := lastMember(members, "hooks")
	var all []json.RawMessage
	if at < 0 || json.Unmarshal(members[at].value, &all) != nil {
		return group, nil
	}
	var kept []json.RawMessage
	var mine []int // specs of our entries that stay here
	foreign := slices.ContainsFunc(all, func(raw json.RawMessage) bool { _, ours := m.ours(raw); return !ours })
	changed := false
	for _, raw := range all {
		sub, ok := m.ours(raw)
		if !ok {
			kept = append(kept, raw)
			continue
		}
		i := slices.IndexFunc(m.specs, func(s hookSpec) bool { return s.Event == event && s.Sub == sub })
		if i < 0 {
			changed = true
			m.note("%s hook on %s: removed", sub, printable(event))
			continue
		}
		entry, additions, updated, notes, warnings, err := m.entry(raw, m.specs[i])
		if err != nil {
			return nil, err
		}
		// Entries are one and the same only if they also fire on the same
		// occasions.
		key := matcherOf(members, m.specs[i]) + "\x00" + additions
		if m.have[i] == nil {
			m.have[i] = map[string]bool{}
		} else if m.have[i][key] {
			changed = true
			m.note("%s hook: removed a second entry", sub)
			continue
		}
		m.have[i][key] = true
		m.notes = append(m.notes, notes...)
		m.warnings = append(m.warnings, warnings...)
		changed = changed || updated
		// The matcher of a shared group is not ours to change.
		if foreign && outdated(members, m.specs[i]) {
			changed = true
			m.moved = append(m.moved, movedEntry{m.specs[i], entry})
			m.note("%s hook: moved to its own group, so that it fires on %s", sub, m.specs[i].Matcher)
			continue
		}
		kept, mine = append(kept, entry), append(mine, i)
	}
	// The matcher is ours to set only where the group holds nothing but ours.
	if !foreign && len(mine) > 0 {
		moved, err := m.matcher(&members, m.specs[mine[0]])
		if err != nil {
			return nil, err
		}
		if moved {
			changed = true
			at = lastMember(members, "hooks")
		}
	}
	if !changed {
		return group, nil
	}
	m.changed = true
	if len(kept) == 0 {
		return nil, nil
	}
	value, err := encodeJSON(kept)
	if err != nil {
		return nil, err
	}
	members[at].value = value
	return joinMembers(members)
}

// entry brings one of our entries up to the spec. additions is what the user
// put on it, to tell a plain duplicate from an entry of its own.
func (m *hookMerge) entry(raw json.RawMessage, spec hookSpec) (out json.RawMessage, additions string, updated bool, notes, warnings []string, err error) {
	fields, ok := objectMembers(raw)
	if !ok {
		return raw, "", false, nil, nil, nil
	}
	say := func(format string, args ...any) {
		notes = append(notes, spec.Sub+" hook: "+fmt.Sprintf(format, args...))
	}
	set := func(key string, v any) error {
		value, err := encodeJSON(v)
		if err != nil {
			return err
		}
		updated = true
		// A repeated key counts with its last value, so that one is changed.
		if last := lastMember(fields, key); last >= 0 {
			fields[last].value = value
		} else {
			fields = append(fields, member{key, value})
		}
		return nil
	}
	exact := exactFields(raw)
	var command string
	if json.Unmarshal(exact["command"], &command) != nil {
		return raw, "", false, nil, nil, nil
	}
	given := exact["timeout"]
	var timeout float64
	missing := len(given) == 0 || string(given) == "null"
	number := !missing && json.Unmarshal(given, &timeout) == nil
	if want := buildHookCommand(m.bin, m.dsn, spec.Sub, m.inlineDSN); command != want {
		if err := set("command", want); err != nil {
			return nil, "", false, nil, nil, err
		}
		say("command updated")
	}
	var theirs, names []string
	own := float64(ownTimeouts[spec.Sub])
	switch {
	case missing || (number && timeout == own):
		if missing || timeout != float64(spec.Timeout) {
			if err := set("timeout", spec.Timeout); err != nil {
				return nil, "", false, nil, nil, err
			}
			say("timeout set to %ds", spec.Timeout)
		}
	case !number:
		say("kept your timeout, which is not a number")
		theirs = append(theirs, "timeout="+string(given))
	case timeout != float64(spec.Timeout):
		say("kept your timeout of %gs (mnemos would set %ds)", timeout, spec.Timeout)
		theirs = append(theirs, fmt.Sprintf("timeout=%g", timeout))
	}
	// A number does not say who wrote it, so it stays; a capture it cuts off
	// would be lost without a word.
	if spec.Sub == "capture" && number && timeout != own && timeout < float64(spec.Timeout) {
		warnings = append(warnings, fmt.Sprintf("%s hook: your timeout of %gs is shorter than the %ds the capture budget needs, so capture may be cut off mid-run; removing \"timeout\" from that hook and running init again sets the right one", spec.Sub, timeout, spec.Timeout))
	}
	for at, f := range fields {
		// A repeated key counts once, with its last value.
		if f.key != "type" && f.key != "command" && f.key != "timeout" && lastMember(fields, f.key) == at {
			names = append(names, printable(f.key))
			theirs = append(theirs, f.key+"="+string(f.value))
		}
	}
	if len(names) > 0 {
		say("kept your %s", strings.Join(names, ", "))
	}
	sort.Strings(theirs)
	if !updated {
		return raw, strings.Join(theirs, "\n"), false, notes, warnings, nil
	}
	out, err = joinMembers(fields)
	return out, strings.Join(theirs, "\n"), true, notes, warnings, err
}

// lastMember is the field that counts where a key is repeated, -1 if none.
func lastMember(members []member, key string) int {
	for i := len(members) - 1; i >= 0; i-- {
		if members[i].key == key {
			return i
		}
	}
	return -1
}

// groupMatcher is a group's matcher; one that is not a string is returned as
// written.
func groupMatcher(members []member) string {
	at := lastMember(members, "matcher")
	have := ""
	if at >= 0 && json.Unmarshal(members[at].value, &have) != nil {
		return "\x00" + string(members[at].value) // never equal to a string
	}
	return have
}

// outdated says whether the group's matcher is one an earlier init wrote.
func outdated(members []member, spec hookSpec) bool {
	return slices.Contains(ownMatchers[spec.Sub], groupMatcher(members))
}

// exactFields are an object's fields by their exact names, the last of a
// repeated one counting, as Claude Code reads them. Decoding into a struct
// would also take "Command" for "command".
func exactFields(raw json.RawMessage) map[string]json.RawMessage {
	fields := map[string]json.RawMessage{}
	members, ok := objectMembers(raw)
	if !ok {
		return fields
	}
	for _, f := range members {
		fields[f.key] = f.value
	}
	return fields
}

// matcherOf is a group's matcher, with an outdated one read as today's: its
// entry is brought to that.
func matcherOf(members []member, spec hookSpec) string {
	if outdated(members, spec) {
		return spec.Matcher
	}
	return groupMatcher(members)
}

// matcher replaces a matcher an earlier init wrote with today's, and keeps one
// the user chose.
func (m *hookMerge) matcher(members *[]member, spec hookSpec) (changed bool, err error) {
	at := lastMember(*members, "matcher")
	have := ""
	if at >= 0 && json.Unmarshal((*members)[at].value, &have) != nil {
		return false, nil
	}
	switch {
	case have == spec.Matcher:
		return false, nil
	case !slices.Contains(ownMatchers[spec.Sub], have):
		m.note("%s hook: kept your matcher %q", spec.Sub, have)
		return false, nil
	}
	value, err := encodeJSON(spec.Matcher)
	if err != nil {
		return false, err
	}
	(*members)[at].value = value
	m.note("%s hook: matcher %q is now %q", spec.Sub, have, spec.Matcher)
	return true, nil
}

// member is one field of a JSON object, kept in the order it was written.
type member struct {
	key   string
	value json.RawMessage
}

// objectMembers splits a JSON object into its fields. ok is false for anything
// that is not one.
func objectMembers(raw json.RawMessage) (members []member, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		t, err := dec.Token()
		key, isKey := t.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		members = append(members, member{key, value})
	}
	return members, true
}

func joinMembers(members []member) (json.RawMessage, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := encodeJSON(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// readHooks reads the "hooks" setting: an object of events, each a list of
// groups. A missing or null setting is empty; any other shape is an error,
// because writing over it would lose what it says.
func readHooks(raw json.RawMessage) (map[string][]json.RawMessage, error) {
	hooks := map[string][]json.RawMessage{}
	if len(raw) == 0 || string(raw) == "null" {
		return hooks, nil
	}
	if err := json.Unmarshal(raw, &hooks); err != nil {
		return nil, err
	}
	return hooks, nil
}

// encodeJSON is json.Marshal without HTML escaping, so that "&&" in another
// program's command is written back as it was.
func encodeJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// readSettings loads a settings.json into an order-agnostic top-level map,
// returning an empty map when the file is absent.
func readSettings(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path) //nolint:gosec // operator's settings path
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return parseSettings(path, data)
}

// parseSettings reads the content of a settings file; none is an empty one.
func parseSettings(path string, data []byte) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(data))) == 0 {
		return top, nil
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("parse %s: %w (fix or move it aside and re-run)", path, err)
	}
	return top, nil
}

// backupAndWrite saves was, the content the new settings were made from, and
// writes them, unless the file no longer holds it. was is nil for no file.
func backupAndWrite(path string, was []byte, top map[string]json.RawMessage) (backup string, err error) {
	now, err := os.ReadFile(path) //nolint:gosec // operator's settings path
	switch {
	case errors.Is(err, os.ErrNotExist) && was == nil:
		return "", writeSettings(path, top)
	case err != nil:
		return "", err
	case was == nil || !bytes.Equal(now, was):
		return "", fmt.Errorf("%s was changed while init was running; nothing was written (run it again)", path)
	}
	if backup, err = backupNew(path, was); err != nil {
		return "", err
	}
	// Looked at again: saving the backup takes a moment.
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, was) { //nolint:gosec // operator's settings path
		return backup, fmt.Errorf("%s was changed while init was running; nothing was written (run it again)", path)
	}
	return backup, writeSettings(path, top)
}

// writeSettings writes the top-level map back as pretty JSON, creating parent
// directories as needed.
func writeSettings(path string, top map[string]json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(top); err != nil {
		return err
	}
	return replaceFile(path, out.Bytes())
}

// replaceFile writes data beside path and renames it over, so that path holds
// either the old content or the new. A link keeps pointing where it did, and an
// existing file keeps its mode.
func replaceFile(path string, data []byte) (err error) {
	mode := os.FileMode(0o600)
	switch target, linkErr := filepath.EvalSymlinks(path); {
	case linkErr == nil:
		info, err := os.Stat(target)
		if err != nil {
			return err
		}
		path, mode = target, info.Mode().Perm()
	case !errors.Is(linkErr, os.ErrNotExist):
		return linkErr
	default:
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%s links to a file that does not exist", path)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// backupNew writes data to a backup of path no earlier run has written: the first is
// path.bak-mnemos, later ones are numbered. The name is claimed and filled in
// one step, so neither a second run nor a link put there is written over.
func backupNew(path string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return "", err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	if _, err := tmp.Write(data); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	backup := path + ".bak-mnemos"
	for n := 2; ; n++ {
		err := os.Link(tmp.Name(), backup)
		if err != nil && !errors.Is(err, os.ErrExist) {
			err = createNew(backup, data) // a file system without hard links
		}
		if !errors.Is(err, os.ErrExist) {
			return backup, err
		}
		backup = fmt.Sprintf("%s.bak-mnemos.%d", path, n)
	}
}

// createNew writes a file that must not exist yet, and leaves none half written.
func createNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a name beside the operator's settings
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
	}
	return err
}

// backupFile copies path to path.bak-mnemos (overwriting a prior backup).
func backupFile(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // operator's settings path
	if err != nil {
		return "", err
	}
	backup := path + ".bak-mnemos"
	if err := replaceFile(backup, data); err != nil {
		return "", err
	}
	return backup, nil
}

// shQuote single-quotes a string for safe embedding in a POSIX shell command
// string (the form Claude Code executes hook commands as).
func shQuote(s string) string {
	if s == "" {
		return "''"
	}
	// Only quote when necessary to keep common paths readable.
	if !strings.ContainsAny(s, " \t\n'\"\\$`&|;<>()*?[]#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// printable writes a name from a settings file so that it cannot forge a line
// or steer the terminal.
func printable(s string) string {
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

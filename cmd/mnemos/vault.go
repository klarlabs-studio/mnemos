package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/vault"
)

const vaultUsage = "vault add <dir> [--name <n>] | list | inspect <dir> | index [name] | links <file> [--backlinks] | check [name] | move <old> <new> | include <file> [--remove] | remove <name>"

// probesModel reports whether a command may look for a local model before it
// runs. The vault commands read files and nothing else.
func probesModel(args []string) bool {
	return len(args) == 0 || args[0] != "vault"
}

func handleVault(args []string, f Flags) {
	if err := runVault(args, f, os.Stdout); err != nil {
		exitWithMnemosError(f.Verbose, NewUserError("%s", clean(err.Error())))
	}
}

type vaultArgs struct {
	name, vault string
	backlinks   bool
	remove      bool
	rest        []string
}

func parseVaultArgs(args []string) (vaultArgs, error) {
	var a vaultArgs
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		// An unset shell variable must not mean "the only vault".
		case arg == "" || (strings.HasPrefix(arg, "--") && i+1 < len(args) && args[i+1] == ""):
			return a, errors.New("an argument is empty; use: " + vaultUsage)
		case (arg == "--vault" && a.vault != "") || (arg == "--name" && a.name != ""):
			return a, fmt.Errorf("the flag %s is given twice; use: %s", arg, vaultUsage)
		case (arg == "--name" || arg == "--vault") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-"):
			i++
			if arg == "--name" {
				a.name = args[i]
			} else {
				a.vault = args[i]
			}
		case arg == "--backlinks":
			a.backlinks = true
		case arg == "--remove":
			a.remove = true
		case strings.HasPrefix(arg, "-"):
			return a, fmt.Errorf("unknown or incomplete flag %q; use: %s", arg, vaultUsage)
		default:
			a.rest = append(a.rest, arg)
		}
	}
	return a, nil
}

// runVault runs one vault command and writes its result: text for a terminal,
// JSON otherwise.
func runVault(args []string, f Flags, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("use: " + vaultUsage)
	}
	sub := args[0]
	a, err := parseVaultArgs(args[1:])
	if err != nil {
		return err
	}
	// A flag a command would ignore is refused: it was meant for something.
	switch {
	case a.vault != "" && len(a.rest) > 0 && (sub == "index" || sub == "check"):
		return fmt.Errorf("name the vault once: vault %s <name> or --vault <name>, not both", sub)
	case a.name != "" && sub != "add":
		return errors.New("the --name flag belongs to vault add; to choose a vault use --vault")
	case a.vault != "" && (sub == "add" || sub == "list" || sub == "inspect" || sub == "remove"):
		return fmt.Errorf("vault %s takes no --vault flag", sub)
	case a.backlinks && sub != "links":
		return errors.New("the --backlinks flag belongs to vault links")
	case a.remove && sub != "include":
		return errors.New("the --remove flag belongs to vault include")
	}
	// A dry run writes nothing, so the commands that write refuse it.
	switch sub {
	case "add", "index", "move", "include", "remove":
		if f.DryRun {
			return fmt.Errorf("vault %s has no --dry-run; 'vault inspect <dir>' shows what would be indexed", sub)
		}
	}
	if config.DataHome() == "" {
		exitWithMnemosError(false, NewUserError("no home folder and no data folder to keep vaults in: set HOME or XDG_DATA_HOME"))
	}
	store := vault.Open(filepath.Join(filepath.Dir(globalDBPath()), "vaults"))
	store.DryRun = f.DryRun
	show := func(v any, text func(p func(string, ...any))) error {
		if !f.Human {
			return json.NewEncoder(out).Encode(v)
		}
		// Names and link text come from files: nothing of theirs may steer
		// the terminal.
		var failed error
		text(func(format string, values ...any) {
			for i, value := range values {
				if s, ok := value.(string); ok {
					values[i] = clean(s)
				}
			}
			if _, err := fmt.Fprintf(out, format+"\n", values...); err != nil && failed == nil {
				failed = err
			}
		})
		return failed
	}
	want := func(n int) error {
		if len(a.rest) != n {
			return errors.New("use: " + vaultUsage)
		}
		return nil
	}
	// The vault a command works on: named last, by --vault, or the only one.
	chosen := func() (vault.Vault, error) {
		ref := a.vault
		if len(a.rest) == 1 && (sub == "index" || sub == "check") {
			ref = a.rest[0]
		}
		return store.Find(ref)
	}

	switch sub {
	case "add":
		if err := want(1); err != nil {
			return err
		}
		v, err := store.Add(a.rest[0], a.name)
		if err != nil {
			return err
		}
		return show(v, func(p func(string, ...any)) {
			p("added vault %s: %s", v.Name, v.Root)
			p("next: mnemos vault index %s", v.Name)
		})
	case "list":
		if err := want(0); err != nil {
			return err
		}
		list, err := store.List()
		if err != nil {
			return err
		}
		return show(map[string]any{"vaults": list}, func(p func(string, ...any)) {
			for _, v := range list {
				p("%s  %s", v.Name, v.Root)
				for _, in := range v.Include {
					p("  let in by name: %s", in)
				}
			}
		})
	case "inspect":
		if err := want(1); err != nil {
			return err
		}
		root, err := vault.CheckRoot(a.rest[0])
		if err != nil {
			return err
		}
		// A registered folder is shown as it would be indexed.
		var include []string
		var warning string
		list, err := store.List()
		if err != nil {
			warning = "the list of vaults cannot be read, so notes let in by name are not counted: " + err.Error()
		}
		// The same folder under another spelling is the same vault, as for add.
		here, err := os.Stat(root)
		if err != nil {
			return err
		}
		for _, v := range list {
			// A root that index would refuse lends its list to nothing.
			if at, err := vault.CheckRoot(v.Root); err != nil || at != v.Root {
				continue
			}
			if there, err := os.Stat(v.Root); err == nil && os.SameFile(here, there) {
				include = v.Include
			}
		}
		got, err := vault.Scan(root, vault.Options{Resolved: true, Include: include})
		if err != nil {
			return err
		}
		files := make([]string, 0, len(got.Files))
		for _, file := range got.Files {
			files = append(files, file.Path)
		}
		result := map[string]any{"root": root, "files": files, "skipped": got.Skipped}
		if warning != "" {
			result["warning"] = warning
		}
		return show(result, func(p func(string, ...any)) {
			if warning != "" {
				p("%s", warning)
			}
			p("%s: %d to index, %d skipped; nothing written", root, len(files), len(got.Skipped))
			for _, file := range files {
				p("  %s", file)
			}
			printSkips(p, got.Skipped)
		})
	case "index":
		if len(a.rest) > 1 {
			return errors.New("use: " + vaultUsage)
		}
		v, err := chosen()
		if err != nil {
			return err
		}
		r, err := store.Index(v, vault.Options{})
		if err != nil {
			return err
		}
		return show(map[string]any{"vault": v.Name, "report": r, "sources": r.Sources}, func(p func(string, ...any)) {
			p("%s: %d added, %d changed, %d removed, %d unchanged, %d skipped",
				v.Name, len(r.Added), len(r.Changed), len(r.Removed), r.Unchanged, len(r.Skipped))
			printSkips(p, r.Skipped)
			printReportProblems(p, r)
		})
	case "links":
		if err := want(1); err != nil {
			return err
		}
		v, err := chosen()
		if err != nil {
			return err
		}
		list, err := store.Links(v, a.rest[0], a.backlinks)
		if err != nil {
			return err
		}
		return show(map[string]any{"links": list}, func(p func(string, ...any)) {
			for _, e := range list {
				printEdge(p, e)
			}
		})
	case "check":
		if len(a.rest) > 1 {
			return errors.New("use: " + vaultUsage)
		}
		v, err := chosen()
		if err != nil {
			return err
		}
		got, err := store.Check(v)
		if err != nil {
			return err
		}
		return show(got, func(p func(string, ...any)) {
			p("%d unresolved, %d ambiguous links", len(got.Unresolved), len(got.Ambiguous))
			for _, e := range append(got.Unresolved, got.Ambiguous...) {
				printEdge(p, e)
			}
			printSkips(p, got.Report.Skipped)
			printReportProblems(p, got.Report)
		})
	case "move":
		if len(a.rest) == 0 || len(a.rest)%2 != 0 {
			return errors.New("use: vault move <old> <new> [<old> <new> ...]")
		}
		v, err := chosen()
		if err != nil {
			return err
		}
		var pairs [][2]string
		for i := 0; i < len(a.rest); i += 2 {
			pairs = append(pairs, [2]string{a.rest[i], a.rest[i+1]})
		}
		already, err := store.Move(v, pairs)
		if err != nil {
			return err
		}
		known := map[[2]string]bool{}
		for _, pair := range already {
			known[pair] = true
		}
		var moved [][2]string
		for _, pair := range pairs {
			if !known[pair] {
				moved = append(moved, pair)
			}
		}
		return show(map[string]any{"moved": moved, "already_followed": already}, func(p func(string, ...any)) {
			for _, pair := range moved {
				p("recorded %s -> %s; run: mnemos vault index %s", pair[0], pair[1], v.Name)
			}
			for _, pair := range already {
				p("nothing to record for %s -> %s: an index run already followed the file", pair[0], pair[1])
			}
		})
	case "include":
		if err := want(1); err != nil {
			return err
		}
		v, err := chosen()
		if err != nil {
			return err
		}
		set := store.Include
		if a.remove {
			set = store.Exclude
		}
		if v, err = set(v, a.rest[0]); err != nil {
			return err
		}
		return show(map[string]any{"vault": v.Name, "include": v.Include}, func(p func(string, ...any)) {
			if a.remove {
				p("%s is left out again; run: mnemos vault index %s", a.rest[0], v.Name)
				return
			}
			p("%s is let in despite its name; run: mnemos vault index %s", a.rest[0], v.Name)
		})
	case "remove":
		if err := want(1); err != nil {
			return err
		}
		v, err := store.Find(a.rest[0])
		if err != nil {
			return err
		}
		if err := store.Remove(v); err != nil {
			return err
		}
		return show(map[string]any{"removed": v.Name}, func(p func(string, ...any)) {
			p("removed the index of %s; the files in %s are untouched", v.Name, v.Root)
		})
	default:
		return fmt.Errorf("unknown vault subcommand %q; use: %s", sub, vaultUsage)
	}
}

func printSkips(p func(string, ...any), skipped []vault.Skip) {
	for _, s := range skipped {
		p("  skipped %s (%s)", s.Path, string(s.Reason))
	}
}

func printEdge(p func(string, ...any), e vault.Edge) {
	to := e.Path
	if len(e.Candidates) > 0 {
		to = strings.Join(e.Candidates, ", ")
		if e.More > 0 {
			to += fmt.Sprintf(" and %d more", e.More)
		}
	}
	if e.CaseInsensitive {
		to += " (matched without case)"
	}
	p("%s:%d  %s  %s %s", e.Source, e.Line, e.Target, string(e.Status), to)
}

func printReportProblems(p func(string, ...any), r vault.Report) {
	ids := make([]string, 0, len(r.DuplicateIDs))
	for id := range r.DuplicateIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p("  the id %s is in several files, so it counts for none: %s", id, strings.Join(r.DuplicateIDs[id], ", "))
	}
	for _, p2 := range r.BadProperties {
		p("  the front matter of %s cannot be read", p2)
	}
	for _, clash := range r.CaseClashes {
		p("  paths differ only in case: %s", strings.Join(clash, ", "))
	}
}

// clean writes control and formatting characters as escapes.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x100 && unicode.IsControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

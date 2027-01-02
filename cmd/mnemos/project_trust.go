package main

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/store"
)

// codeLength is how much of the digest a person types.
const codeLength = 16

// sayHeld prints one line when a project's file set something that is not used.
func sayHeld(args []string) {
	report := config.Loaded()
	if len(args) > 0 && (args[0] == "doctor" || (args[0] == "trust" && aboutProjectSettings(args[1:]))) {
		return
	}
	for _, p := range report.Problems {
		fmt.Fprintln(os.Stderr, "mnemos: "+config.Visible(p))
	}
	if line := heldLine(report); line != "" {
		fmt.Fprintln(os.Stderr, "mnemos: "+line)
	}
}

// heldLine names what is held back and, where data would have moved, where it
// goes instead. It prints no value of the project's file.
func heldLine(report config.Report) string {
	if len(report.Held) == 0 && len(report.Withheld) == 0 {
		return ""
	}
	var keys []string
	moved := false
	var refused []string
	for _, h := range report.Held {
		if h.Refused != "" {
			refused = append(refused, h.Key+" ("+h.Env+")")
		} else {
			keys = append(keys, h.Key)
		}
		moved = moved || h.Env == "MNEMOS_URL" || h.Env == "MNEMOS_DB_URL"
	}
	var parts []string
	if len(keys) > 0 {
		parts = append(parts, fmt.Sprintf("%s in %s is not used until you confirm it (run `mnemos trust` there)", strings.Join(keys, ", "), config.Visible(report.Path)))
	}
	if len(refused) > 0 {
		parts = append(parts, strings.Join(refused, ", ")+" is refused, not being a plain address: set the variable yourself, or write it in your own config")
	}
	if moved {
		parts = append(parts, "data goes to "+destination()+" instead")
	}
	if len(report.Withheld) > 0 {
		parts = append(parts, strings.Join(report.Withheld, ", ")+" is not sent: it belongs to another address or provider than the one in use")
	}
	return strings.Join(parts, "; ")
}

// destination is where what is stored goes in this run.
func destination() string {
	if u := os.Getenv("MNEMOS_URL"); u != "" {
		return "your own brain at " + config.Visible(store.RedactDSN(u))
	}
	return "your own database " + config.Visible(store.RedactDSN(resolveDSN()))
}

// aboutProjectSettings reports whether `mnemos trust` was given what confirms a
// project's settings: nothing, a code or --revoke. The rest asks which test to
// trust.
func aboutProjectSettings(args []string) bool {
	return len(args) == 0 || (len(args) == 1 && (args[0] == "--revoke" || isCode(args[0])))
}

func isCode(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil && len(s) == codeLength
}

// handleProjectTrust answers `mnemos trust [<code>|--revoke]`.
func handleProjectTrust(args []string) {
	report := config.Loaded()
	if len(args) == 1 && args[0] == "--revoke" {
		revokeTrust(report)
		return
	}
	if !report.Project || len(report.Gated) == 0 {
		fmt.Println("Nothing to confirm: no project file here sets anything that waits for you.")
		return
	}
	code := report.Digest[:codeLength]
	if len(args) == 0 {
		showGated(report, code)
		return
	}
	if why := noPerson(); why != "" {
		exitWithMnemosError(false, NewUserError("not confirmed, because %s; run it yourself in a terminal", why))
		return
	}
	if args[0] != code {
		exitWithMnemosError(false, NewUserError("that code does not match what %s says now; run `mnemos trust` and read it again", config.Visible(report.Path)))
		return
	}
	if err := config.ConfirmSettings(report.Folder, report.Digest); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "confirm"))
		return
	}
	fmt.Println("Confirmed for " + config.Visible(report.Folder) + ".")
}

// showGated prints what confirming would allow. It changes nothing.
func showGated(report config.Report, code string) {
	fmt.Println("Project: " + config.Visible(report.Folder))
	fmt.Println("File:    " + config.Visible(report.Path))
	fmt.Println()
	for _, g := range report.Gated {
		state := "in use"
		if slices.ContainsFunc(report.Held, func(h config.Held) bool { return h.Env == g.Env && h.Refused == "" }) {
			state = "not used"
		}
		switch {
		case g.Refused != "":
			fmt.Printf("  %s  [refused: %s; never used]\n", g.Key, g.Refused)
			continue
		case g.Address:
			fmt.Printf("  %s  [%s]\n", g.Key, state)
			printAddress(os.Stdout, "      ", g.Value)
			if file, ok := config.DatabaseFile(g.Value); ok && g.Env == "MNEMOS_DB_URL" {
				printLeads(os.Stdout, file, report.Folder)
			}
		case g.Secret:
			fmt.Printf("  %s = (a secret of this project)  [%s]\n", g.Key, state)
		case g.Path:
			fmt.Printf("  %s = %s  [%s]\n", g.Key, config.Visible(g.Value), state)
			printLeads(os.Stdout, g.Value, report.Folder)
		default:
			fmt.Printf("  %s = %s  [%s]\n", g.Key, config.Visible(g.Value), state)
		}
		fmt.Printf("      %s\n", g.Allows)
	}
	fmt.Println()
	fmt.Println("Your own tokens and keys are not sent to an address this file names, nor to a cloud provider it names that you have not named yourself.")
	if slices.ContainsFunc(report.Held, func(h config.Held) bool { return h.Refused == "" }) {
		fmt.Println("To allow exactly this, run: mnemos trust " + code)
	}
}

// revokeTrust takes back what was confirmed here: for the folder of the
// mnemos.yaml and for the project a registry was connected in, which may be one
// below it.
func revokeTrust(report config.Report) {
	var folders []string
	if report.Folder != "" {
		folders = append(folders, report.Folder)
	}
	if _, root, ok := findProjectDB(); ok && !slices.Contains(folders, config.RealPath(root)) {
		folders = append(folders, root)
	}
	if len(folders) == 0 {
		exitWithMnemosError(false, NewUserError("no project here"))
		return
	}
	for _, folder := range folders {
		if err := config.Revoke(folder); err != nil {
			exitWithMnemosError(false, NewSystemError(err, "revoke"))
			return
		}
		fmt.Println("Nothing is confirmed for " + config.Visible(folder) + " any more.")
	}
}

// servingOpen says why no server starts: a setting that keeps it closed waits
// for the person.
func servingOpen() error {
	report := config.Loaded()
	opened := report.Opened()
	if len(opened) == 0 {
		return nil
	}
	return NewUserError("the server does not start: %s in %s is not confirmed, and without it the server would be more open than the file asks. Run `mnemos trust` there, or give the value yourself by variable",
		strings.Join(opened, ", "), config.Visible(report.Path))
}

// printLeads says where a path of the project leads, and where that is outside
// the project, that it was not looked at and what a yes then covers.
func printLeads(w io.Writer, path, folder string) {
	leads, within := config.Leads(path, folder)
	switch {
	case leads == "":
		_, _ = fmt.Fprintln(w, "      its links go in a circle")
	case within:
		_, _ = fmt.Fprintf(w, "      leads to: %s\n", config.Visible(leads))
	default:
		_, _ = fmt.Fprintf(w, "      leads to: %s\n      outside the project, so not looked at: a yes covers the path as written\n", config.Visible(leads))
	}
}

// printAddress writes the parts of an address, the host first, each as the
// parser that connects reads it. It never writes the address as the project did.
func printAddress(w io.Writer, indent, address string) {
	parts, err := config.ReadAddress(address)
	if err != nil {
		_, _ = fmt.Fprintf(w, "%srefused: %s\n", indent, err)
		return
	}
	for _, part := range parts {
		_, _ = fmt.Fprintf(w, "%s%-7s %s\n", indent, part.Name+":", config.Visible(part.Value))
	}
}

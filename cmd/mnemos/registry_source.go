package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/domain"
)

// The registry address and its token come from the same place. A place is the
// person (a flag, a variable, their own config) or a project (its
// .mnemos/mnemos.yaml or .mnemos/config.json). A project's address gets no
// request until the person has confirmed it for that project, and never a token
// the person holds.

const (
	envRegistryURL   = "MNEMOS_REGISTRY_URL"
	envRegistryToken = "MNEMOS_REGISTRY_TOKEN"
)

// source says where a value came from.
type source int

const (
	fromNowhere source = iota
	fromFlag
	fromVariable
	fromOwnConfig
	fromProjectYAML
	fromProjectJSON
)

func (s source) ofProject() bool { return s == fromProjectYAML || s == fromProjectJSON }

// setting returns a variable and where its value came from.
func setting(key string) (string, source) {
	v := strings.TrimSpace(os.Getenv(key))
	report := config.Loaded()
	switch {
	case v == "":
		return "", fromNowhere
	case slices.Contains(report.Own, key):
		return v, fromOwnConfig
	case !slices.Contains(report.Applied, key):
		return v, fromVariable
	case report.Project:
		return v, fromProjectYAML
	default:
		return v, fromOwnConfig
	}
}

// registryAddress is the form addresses are compared and stored in.
func registryAddress(raw string) string { return strings.TrimRight(strings.TrimSpace(raw), "/") }

// registryFor resolves the registry for a push or a pull and says on stderr
// what was left out. It reports false after refusing.
func registryFor(flagURL, flagToken string) (address, token string, ok bool) {
	got, err := chooseRegistry(flagURL, flagToken)
	if err != nil {
		exitWithMnemosError(false, NewUserError("%s", err.Error()))
		return "", "", false
	}
	for _, note := range got.notes {
		fmt.Fprintln(os.Stderr, "note: "+note)
	}
	return got.address, got.token, true
}

type registryChoice struct {
	address, token string
	notes          []string
}

// resolveRegistry is chooseRegistry without the notes.
func resolveRegistry(flagURL, flagToken string) (string, string, error) {
	got, err := chooseRegistry(flagURL, flagToken)
	if err != nil {
		return "", "", err
	}
	return got.address, got.token, nil
}

// chooseRegistry chooses the address (flag, variable or loaded config, then the
// project's connection) and then a token from the same place.
func chooseRegistry(flagURL, flagToken string) (registryChoice, error) {
	var out registryChoice
	connected, connectedErr := loadProjectConfig()
	address, from := registryAddress(flagURL), fromFlag
	if address == "" {
		address, from = setting(envRegistryURL)
		address = registryAddress(address)
	}
	if address == "" && connectedErr == nil {
		address, from = registryAddress(connected.Registry.URL), fromProjectJSON
	}
	if address == "" {
		for _, held := range config.Loaded().Held {
			if held.Env == envRegistryURL {
				return out, unconfirmedAddress(registryAddress(held.Value))
			}
		}
		return out, errors.New("no registry URL configured — set MNEMOS_REGISTRY_URL, pass --url, or run 'mnemos registry connect <url>'")
	}
	parsed, err := url.Parse(address)
	if err != nil {
		return out, fmt.Errorf("invalid registry URL %q: %w", address, err)
	}
	out.address = address

	// swapped is a token in the project's connection that is not the one the
	// person confirmed with it.
	swapped := false
	if from.ofProject() {
		root := projectOf(from)
		list, err := config.ReadTrust()
		if err != nil {
			return out, err
		}
		if _, err := config.ReadAddress(address); err != nil {
			return out, refusedAddress(err)
		}
		// A yaml address that was applied is confirmed, by the file or by
		// connect.
		if from != fromProjectYAML && !list.HasAddress(root, address) {
			return out, unconfirmedAddress(parsed.String())
		}
		saved := connected.Registry.Token
		swapped = connectedErr == nil && saved != "" && registryAddress(connected.Registry.URL) == address &&
			!list.HasToken(root, address, saved)
	}
	if swapped {
		connected.Registry.Token = ""
	}
	out.token, out.notes = tokenFor(address, from, flagToken, connected, connectedErr == nil)
	if swapped && out.token == "" && flagToken == "" {
		out.notes = append(out.notes, "the token in this project's config.json is not one you confirmed and was not sent; connect again with --token")
	}
	return out, nil
}

// tokenFor returns the token that belongs to an address from the given place,
// and what was left out. [config.MaySend] decides; this only says where the
// tokens are held.
func tokenFor(address string, from source, flagToken string, connected registryConfig, hasConnection bool) (string, []string) {
	owner := config.Person
	if from.ofProject() {
		owner = config.Project
	}
	secrets := append([]config.Secret{{Value: flagToken, Owner: config.Typed}},
		config.Secrets(envRegistryToken, envRegistryURL)...)
	if hasConnection {
		secrets = append(secrets, config.Secret{Value: connected.Registry.Token, Owner: config.Project, Beside: connected.Registry.URL})
	}
	chosen, withheld := config.Choose(address, owner, secrets...)

	var notes []string
	say := func(note string) {
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	for _, s := range withheld {
		switch {
		case s.Owner == config.Person && owner == config.Project:
			say(fmt.Sprintf("your token (%s or registry.token) was not sent: the address comes from this project. Save one for it with `mnemos registry connect` and --token, giving the address yourself, or set %s to the address",
				envRegistryToken, envRegistryURL))
		case chosen.Value != "":
		case s.Owner == config.Person:
			say("registry.token in your config was not sent: it belongs to the address in that file")
		case owner == config.Person && s.Value == config.Loaded().Confirmed(envRegistryToken):
			say("the token in this project's mnemos.yaml was not sent: the address is yours, not the project's")
		}
	}
	return chosen.Value, notes
}

// projectOf is the folder of the project an address came with.
func projectOf(from source) string {
	if from == fromProjectYAML {
		return config.Loaded().Folder
	}
	_, root, _ := findProjectDB()
	return root
}

// confirmConnected notes that the person connected this project to address.
// Without a person it saves the address and confirms nothing.
func confirmConnected(address, token string) {
	if why := noPerson(); why != "" {
		fmt.Println("address: saved, but not confirmed, because " + why + ". Nothing is sent there until you run this yourself.")
		return
	}
	_, root, _ := findProjectDB()
	projects := []string{root}
	// The same address in this project's mnemos.yaml is confirmed with it.
	if report := config.Loaded(); report.Project {
		for _, g := range report.Gated {
			if g.Env == envRegistryURL && registryAddress(g.Value) == address {
				projects = append(projects, report.Folder)
			}
		}
	}
	for _, p := range projects {
		if err := config.ConfirmAddress(p, address, token); err != nil {
			exitWithMnemosError(false, NewSystemError(err, "confirm the registry address"))
			return
		}
	}
	fmt.Println("address: confirmed for this project")
}

// noPerson says why this run cannot confirm anything, or nothing when a person
// sits at it.
func noPerson() string {
	if attribution.FromCLI("", os.Getenv).Kind == domain.WriterAgent {
		return "an agent ran this command"
	}
	if !atTerminal() {
		return "there is no terminal on standard input"
	}
	return ""
}

// atTerminal reports whether somebody sits at this run's standard input.
var atTerminal = stdinIsInteractive

// unconfirmedAddress says that nothing was sent to an address the project named.
// The address stands on a line of its own and in no command: it is the
// project's text, and what is copied into a shell runs.
func unconfirmedAddress(address string) error {
	if _, err := config.ReadAddress(address); err != nil {
		return refusedAddress(err)
	}
	var shown strings.Builder
	printAddress(&shown, "  ", address)
	return fmt.Errorf("the registry address comes from the project and you have not confirmed it; nothing was sent. It leads to:\n%sIf it is yours, run `mnemos registry connect` yourself, with that address", shown.String())
}

func refusedAddress(why error) error {
	return fmt.Errorf("the registry address comes from the project and is refused, because %w; nothing was sent; set MNEMOS_REGISTRY_URL yourself, or write it in your own config", why)
}

// plainRegistryAddress reports whether a registry can be reached at address as
// a connection file keeps it.
func plainRegistryAddress(address string) bool {
	parts, err := config.ReadAddress(address)
	return err == nil && slices.ContainsFunc(parts, func(p config.AddressPart) bool {
		return p.Name == "scheme" && (p.Value == "http" || p.Value == "https")
	})
}

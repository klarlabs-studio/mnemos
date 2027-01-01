package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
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
	trustedFile      = "trusted-registries.json"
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

// configSource is the file this run filled variables from.
var configSource struct {
	path    string
	project bool
	applied []string
}

func rememberConfigSource(explicit, path string, applied []string) {
	configSource.path, configSource.applied = path, applied
	configSource.project = config.IsProjectFile(explicit, path)
}

// setting returns a variable and where its value came from.
func setting(key string) (string, source) {
	v := strings.TrimSpace(os.Getenv(key))
	switch {
	case v == "":
		return "", fromNowhere
	case !slices.Contains(configSource.applied, key):
		return v, fromVariable
	case configSource.project:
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
		return out, errors.New("no registry URL configured — set MNEMOS_REGISTRY_URL, pass --url, or run 'mnemos registry connect <url>'")
	}
	parsed, err := url.Parse(address)
	if err != nil {
		return out, fmt.Errorf("invalid registry URL %q: %w", address, err)
	}
	out.address = address

	if from.ofProject() {
		root := projectOf(from)
		confirmed, err := isConfirmed(root, address)
		if err != nil {
			return out, err
		}
		if !confirmed {
			return out, fmt.Errorf("the registry address %s comes from the project in %s and you have not confirmed it; nothing was sent. If it is yours, run this yourself: mnemos registry connect %s",
				parsed.Redacted(), root, parsed.Redacted())
		}
	}
	out.token, out.notes = tokenFor(address, from, flagToken, connected, connectedErr == nil)
	return out, nil
}

// tokenFor returns the token that belongs to an address from the given place,
// and what was left out.
func tokenFor(address string, from source, flagToken string, connected registryConfig, hasConnection bool) (string, []string) {
	if flagToken != "" {
		return flagToken, nil
	}
	held, heldFrom := setting(envRegistryToken)
	if !from.ofProject() {
		switch heldFrom {
		case fromVariable:
			return held, nil
		case fromOwnConfig:
			if named, src := setting(envRegistryURL); src == fromOwnConfig && registryAddress(named) != address {
				return "", []string{"registry.token in your config was not sent: it belongs to the address in that file"}
			}
			return held, nil
		case fromProjectYAML:
			return "", []string{"the token in this project's mnemos.yaml was not sent: the address is yours, not the project's"}
		}
		return "", nil
	}

	var token string
	switch {
	case from == fromProjectYAML && heldFrom == fromProjectYAML:
		token = held
	case hasConnection && registryAddress(connected.Registry.URL) == address:
		token = connected.Registry.Token
	}
	if heldFrom == fromVariable || heldFrom == fromOwnConfig {
		return token, []string{fmt.Sprintf("your token (%s or registry.token) was not sent: the address comes from this project. Save one for it with 'mnemos registry connect %s --token <token>', or set %s to the address yourself",
			envRegistryToken, address, envRegistryURL)}
	}
	return token, nil
}

// projectOf is the folder of the project an address came with.
func projectOf(from source) string {
	if from == fromProjectYAML {
		return filepath.Dir(filepath.Dir(configSource.path))
	}
	_, root, _ := findProjectDB()
	return root
}

// confirmation is one address the person has confirmed for one project. The
// list lives in the person's config folder, never in a project.
type confirmation struct {
	Project string `json:"project"`
	URL     string `json:"url"`
}

func confirmationsPath() string { return filepath.Join(filepath.Dir(config.UserFile()), trustedFile) }

func readConfirmations() ([]confirmation, error) {
	raw, err := os.ReadFile(confirmationsPath()) //nolint:gosec // G304: a file mnemos writes in the user's config folder
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []confirmation
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("read %s: %w", confirmationsPath(), err)
	}
	return out, nil
}

// realFolder gives one name to a folder reached through links.
func realFolder(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}

func isConfirmed(project, address string) (bool, error) {
	all, err := readConfirmations()
	return slices.Contains(all, confirmation{Project: realFolder(project), URL: address}), err
}

func recordConfirmation(projects []string, address string) error {
	all, err := readConfirmations()
	if err != nil {
		return err
	}
	for _, p := range projects {
		if c := (confirmation{Project: realFolder(p), URL: address}); !slices.Contains(all, c) {
			all = append(all, c)
		}
	}
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(confirmationsPath()), 0o700); err != nil {
		return err
	}
	return os.WriteFile(confirmationsPath(), raw, 0o600)
}

// confirmConnected notes that the person connected this project to address. An
// agent's connect saves the address and confirms nothing.
func confirmConnected(address string) {
	if attribution.FromCLI("", os.Getenv).Kind == domain.WriterAgent {
		fmt.Println("address: not confirmed, because an agent ran this command. Nothing is sent there until you run it yourself.")
		return
	}
	_, root, _ := findProjectDB()
	projects := []string{root}
	if named, from := setting(envRegistryURL); from == fromProjectYAML && registryAddress(named) == address {
		projects = append(projects, projectOf(from))
	}
	if err := recordConfirmation(projects, address); err != nil {
		exitWithMnemosError(false, NewSystemError(err, "confirm the registry address"))
		return
	}
	fmt.Println("address: confirmed for this project")
}

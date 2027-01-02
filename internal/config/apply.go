package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Held is a value a project's file set that is not used, because the person has
// not confirmed it.
type Held struct {
	// Key is its name in the file, Env the variable it would set.
	Key, Env, Value, Allows string
	Secret                  bool
}

// Report says what one run took from its config file, and what it held back.
type Report struct {
	// Path is the file that was loaded, empty without one.
	Path string
	// Project is true for a file that came with the folder; Folder is that
	// folder.
	Project bool
	Folder  string
	// Applied are the variables set from Path, Own those set from the person's
	// own file although a project's had taken its place.
	Applied, Own []string
	// Gated is every value of a project's file that needs confirmation, and
	// Digest what confirming them would cover. Held are the ones not used.
	Gated, Held []Held
	Digest      string
	// Secrets the person holds that were taken out of this run, because the
	// address they would go to was named by the project.
	Withheld []string
	// Explicit is the file given with --config, as an absolute path.
	Explicit string
	// Problems could not be read; nothing was confirmed or taken because of them.
	Problems []string

	values map[string]string
	// confirmed is what of a project's file may be used; named is the file the
	// person named or keeps, when that is the one loaded.
	confirmed, named map[string]string
	noKeyToLend      bool
}

var loaded Report

// Confirmed is what a project's file holds for env and may be used.
func (r Report) Confirmed(env string) string {
	if !r.Project {
		return ""
	}
	return r.confirmed[env]
}

// Loaded is the report of this process's last [Apply].
func Loaded() Report { return loaded }

// Apply discovers a config file and sets the variables it may set. The values
// of a project's file that wait for the person are set only once confirmed, and
// the person's own file then gives those it has.
func Apply(explicit string) (Report, error) {
	loaded = Report{}
	startEnv = os.Environ()
	if explicit != "" {
		if abs, err := filepath.Abs(explicit); err == nil {
			loaded.Explicit = abs
		}
	}
	path, found := Discover(explicit)
	if !found {
		return loaded, nil
	}
	if _, err := os.Stat(path); err != nil {
		if explicit != "" || os.Getenv(EnvConfigPath) != "" {
			loaded.Path = path
			return loaded, fmtNotFound(path)
		}
		return loaded, nil
	}
	cfg, err := Load(path)
	if err != nil {
		loaded.Path = path
		return loaded, err
	}
	loaded.Path = path
	values := cfg.EnvOverrides()
	if !IsProjectFile(explicit, path) {
		loaded.named = values
		if loaded.Applied, err = Hydrate(cfg); err != nil {
			return loaded, err
		}
		loaded.keepSecretsHome()
		return loaded, nil
	}

	loaded.Project = true
	loaded.Folder = projectFolder(path)
	loaded.values = maps.Clone(values)
	gated := map[string]string{}
	for env, value := range values {
		if waits(env, value, loaded.Folder) {
			gated[env] = value
		}
	}
	loaded.Digest = Digest(loaded.Folder, gated)
	list, err := ReadTrust()
	if err != nil {
		loaded.Problems = append(loaded.Problems, err.Error())
	}
	confirmed := list.HasSettings(loaded.Folder, loaded.Digest)

	for _, g := range gates {
		value, ok := gated[g.env]
		if !ok {
			continue
		}
		setting := Held{Key: g.yaml, Env: g.env, Value: value, Allows: g.allows, Secret: g.secret}
		loaded.Gated = append(loaded.Gated, setting)
		// `registry connect` confirms the address somebody typed, nothing else.
		connected := g.env == "MNEMOS_REGISTRY_URL" && list.HasAddress(loaded.Folder, strings.TrimRight(strings.TrimSpace(value), "/"))
		if !confirmed && !connected {
			loaded.Held = append(loaded.Held, setting)
			delete(values, g.env)
		}
	}
	loaded.confirmed = values
	for _, env := range slices.Sorted(maps.Keys(values)) {
		if _, present := os.LookupEnv(env); present {
			continue
		}
		if err := os.Setenv(env, values[env]); err != nil {
			return loaded, err
		}
		loaded.Applied = append(loaded.Applied, env)
	}
	loaded.applyOwn()
	loaded.keepSecretsHome()
	return loaded, nil
}

// projectFolder is the folder a project's .mnemos/mnemos.yaml belongs to.
func projectFolder(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return RealPath(filepath.Dir(filepath.Dir(abs)))
}

// ownValues reads the person's own file.
func (r *Report) ownValues() map[string]string {
	for _, path := range UserFiles() {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		cfg, err := Load(path)
		if err != nil {
			r.Problems = append(r.Problems, err.Error())
			return nil
		}
		return cfg.EnvOverrides()
	}
	return nil
}

// applyOwn sets the held-back kind of setting from the person's own file, which
// the project's file took the place of.
func (r *Report) applyOwn() {
	own := r.ownValues()
	for _, g := range gates {
		value := own[g.env]
		if _, present := os.LookupEnv(g.env); present || value == "" {
			continue
		}
		if err := os.Setenv(g.env, value); err == nil {
			r.Own = append(r.Own, g.env)
		}
	}
}

// addressOwner says whose the address is that env holds: the project's when its
// file set it.
func (r *Report) addressOwner(env string) Owner {
	if r.Project && slices.Contains(r.Applied, env) {
		return Project
	}
	return Person
}

// providerOfProject reports whether a project's file named the cloud provider in
// env and the person names it in none of theirsIn. A provider decides where a
// key goes as much as an address does.
func (r *Report) providerOfProject(env string, own map[string]string, theirsIn ...string) bool {
	name := os.Getenv(env)
	if r.addressOwner(env) != Project || !offMachine(name, "") {
		return false
	}
	return !slices.ContainsFunc(theirsIn, func(e string) bool {
		value := own[e]
		if r.addressOwner(e) != Project && os.Getenv(e) != "" {
			value = os.Getenv(e)
		}
		return strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(name))
	})
}

// keepSecretsHome gives each address the secret that may go to it, by [MaySend],
// and takes away the ones that may not.
func (r *Report) keepSecretsHome() {
	own := r.ownFile()
	// Embedding uses the model's provider and address where it has none.
	embedProvider, embedAddress := "MNEMOS_EMBED_PROVIDER", "MNEMOS_EMBED_BASE_URL"
	if os.Getenv(embedProvider) == "" {
		embedProvider = "MNEMOS_LLM_PROVIDER"
	}
	if os.Getenv(embedAddress) == "" {
		embedAddress = "MNEMOS_LLM_BASE_URL"
	}
	embedOwner := r.addressOwner(embedAddress)
	if r.providerOfProject(embedProvider, own, "MNEMOS_EMBED_PROVIDER", "MNEMOS_LLM_PROVIDER") {
		embedOwner = Project
	}
	llmOwner := r.addressOwner("MNEMOS_LLM_BASE_URL")
	if r.providerOfProject("MNEMOS_LLM_PROVIDER", own, "MNEMOS_LLM_PROVIDER") {
		llmOwner = Project
	}

	type pair struct {
		addressEnv, secretEnv string
		owner                 Owner
	}
	for _, p := range []pair{
		{"MNEMOS_URL", "MNEMOS_TOKEN", r.addressOwner("MNEMOS_URL")},
		{"MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_API_KEY", llmOwner},
		{embedAddress, "MNEMOS_EMBED_API_KEY", embedOwner},
	} {
		address := os.Getenv(p.addressEnv)
		held := r.secrets(p.secretEnv, p.addressEnv, own)
		chosen, withheld := Choose(address, p.owner, held...)
		r.put(p.secretEnv, chosen)
		if chosen.Value == "" && slices.ContainsFunc(withheld, func(s Secret) bool { return s.Owner == Person }) {
			r.Withheld = append(r.Withheld, p.secretEnv)
		}
	}
	// The model key embeds only where it may go. It is the person's own
	// convenience, so what it was written beside does not count.
	keyOwner := r.addressOwner("MNEMOS_LLM_API_KEY")
	r.noKeyToLend = (embedOwner == Project) != (keyOwner == Project)
}

// put leaves env holding chosen, and nothing where nothing was chosen.
func (r *Report) put(env string, chosen Secret) {
	if chosen.Value != "" && chosen.Value == os.Getenv(env) && chosen.Owner == Person {
		return // it is there already
	}
	r.Applied = slices.DeleteFunc(r.Applied, func(e string) bool { return e == env })
	r.Own = slices.DeleteFunc(r.Own, func(e string) bool { return e == env })
	if chosen.Value == "" {
		_ = os.Unsetenv(env)
		return
	}
	if os.Setenv(env, chosen.Value) != nil {
		return
	}
	if chosen.Owner == Project || !r.Project {
		r.Applied = append(r.Applied, env)
	} else {
		r.Own = append(r.Own, env)
	}
}

// LLMKeyMayEmbed reports whether the embedding client may fall back to the LLM
// key.
func LLMKeyMayEmbed() bool { return !loaded.noKeyToLend }

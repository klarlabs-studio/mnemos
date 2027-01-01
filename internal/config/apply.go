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
	// Problems could not be read; nothing was confirmed or taken because of them.
	Problems []string
}

var loaded Report

// Loaded is the report of this process's last [Apply].
func Loaded() Report { return loaded }

// addressSecrets pairs each address with the secret sent to it.
var addressSecrets = []struct{ address, secret string }{
	{"MNEMOS_URL", "MNEMOS_TOKEN"},
	{"MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_API_KEY"},
	{"MNEMOS_EMBED_BASE_URL", "MNEMOS_EMBED_API_KEY"},
}

// Apply discovers a config file and sets the variables it may set. The values
// of a project's file that wait for the person are set only once confirmed, and
// the person's own file then gives those it has.
func Apply(explicit string) (Report, error) {
	loaded = Report{}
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
		loaded.Applied, err = Hydrate(cfg)
		return loaded, err
	}

	loaded.Project = true
	if abs, err := filepath.Abs(path); err == nil {
		loaded.Folder = RealPath(filepath.Dir(filepath.Dir(abs)))
	}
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

// keepSecretsHome makes sure a secret goes only to an address from the same
// place: the person's never to one the project named, and the project's never
// to the person's.
func (r *Report) keepSecretsHome() {
	byProject := func(env string) bool { return slices.Contains(r.Applied, env) }
	for _, p := range addressSecrets {
		address := p.address
		// Embedding uses the LLM's address when it has none of its own.
		if p.address == "MNEMOS_EMBED_BASE_URL" && os.Getenv(address) == "" {
			address = "MNEMOS_LLM_BASE_URL"
		}
		if os.Getenv(p.secret) == "" {
			continue
		}
		switch {
		case byProject(address) && !byProject(p.secret):
			_ = os.Unsetenv(p.secret)
			r.Own = slices.DeleteFunc(r.Own, func(e string) bool { return e == p.secret })
			r.Withheld = append(r.Withheld, p.secret)
		case !byProject(address) && os.Getenv(address) != "" && byProject(p.secret):
			_ = os.Unsetenv(p.secret)
			r.Applied = slices.DeleteFunc(r.Applied, func(e string) bool { return e == p.secret })
			// The person's own takes its place again.
			if value := r.ownValues()[p.secret]; value != "" && os.Setenv(p.secret, value) == nil {
				r.Own = append(r.Own, p.secret)
			}
		}
	}
}

// LLMKeyMayEmbed reports whether the embedding client may fall back to the LLM
// key: not when the project named the embedding address and the key is the
// person's.
func LLMKeyMayEmbed() bool {
	return !slices.Contains(loaded.Applied, "MNEMOS_EMBED_BASE_URL") || slices.Contains(loaded.Applied, "MNEMOS_LLM_API_KEY")
}

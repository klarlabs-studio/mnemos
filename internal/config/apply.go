package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/llm"
)

// Held is a value a project's file set that is not used, because the person has
// not confirmed it.
type Held struct {
	// Key is its name in the file, Env the variable it would set.
	Key, Env, Value, Allows string
	Secret                  bool

	// Refused says why an address is never used, confirmed or not.
	Refused string
	Address bool
	Path    bool

	opens bool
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
	// Secrets taken out of this run, because they may not go to the address in
	// use.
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

// Opened names the held-back settings without which a server would be more open
// than the project's file asks, and which nothing of the person's supplies.
func (r Report) Opened() []string {
	var out []string
	for _, h := range r.Held {
		if h.opens && os.Getenv(h.Env) == "" {
			out = append(out, h.Key+" ("+h.Env+")")
		}
	}
	return out
}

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
	fromFolder(values, loaded.Folder)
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
		setting := Held{Key: g.yaml, Env: g.env, Value: value, Allows: g.allows, Secret: g.secret, Address: g.address, Path: g.path, opens: g.held == opens}
		if g.address {
			if _, err := ReadAddress(value); err != nil {
				setting.Refused = fmt.Sprintf("%v; set %s yourself, or write it in your own config", err, g.env)
			}
		}
		loaded.Gated = append(loaded.Gated, setting)
		// `registry connect` confirms the address somebody typed, nothing else.
		connected := g.env == "MNEMOS_REGISTRY_URL" && list.HasAddress(loaded.Folder, strings.TrimRight(strings.TrimSpace(value), "/"))
		if setting.Refused != "" || (!confirmed && !connected) {
			loaded.Held = append(loaded.Held, setting)
			delete(values, g.env)
		}
	}
	// What the person confirmed, before a block gives way to their own.
	loaded.confirmed = maps.Clone(values)
	own := loaded.ownValues()
	held := map[string]bool{}
	for _, h := range loaded.Held {
		held[h.Env] = true
	}
	fromOwn := loaded.chooseBlocks(gated, values)
	for _, env := range slices.Sorted(maps.Keys(values)) {
		if _, present := os.LookupEnv(env); present {
			continue
		}
		if err := os.Setenv(env, values[env]); err != nil {
			return loaded, err
		}
		loaded.Applied = append(loaded.Applied, env)
	}
	loaded.applyOwn(own, fromOwn, held)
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
			// Asked more than once in a run, said once.
			if !slices.Contains(r.Problems, err.Error()) {
				r.Problems = append(r.Problems, err.Error())
			}
			return nil
		}
		return cfg.EnvOverrides()
	}
	return nil
}

// blockOf names the block a variable belongs to, empty for one that stands
// alone. A block is used from one file: a provider's address means nothing
// beside another file's model and time limit.
func blockOf(env string) string {
	switch {
	case env == "MNEMOS_URL" || env == "MNEMOS_TOKEN":
		return "server"
	case strings.HasPrefix(env, "MNEMOS_REGISTRY_"):
		return "registry"
	case strings.HasPrefix(env, "MNEMOS_EMBED_"):
		return "embed"
	case strings.HasPrefix(env, "MNEMOS_LLM_") || strings.HasPrefix(env, "MNEMOS_EXTRACT_") || env == "MNEMOS_NARRATION_MODEL":
		return "llm"
	}
	return ""
}

// blockNames are the values that say where a block's work goes.
var blockNames = map[string][]string{
	"server":   {"MNEMOS_URL"},
	"registry": {"MNEMOS_REGISTRY_URL"},
	"embed":    {"MNEMOS_EMBED_BASE_URL", "MNEMOS_EMBED_PROVIDER"},
	"llm":      {"MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_PROVIDER"},
}

// chooseBlocks says which blocks come from the person's own file: those where
// the project's says where the work goes and that is held back, or holds a value
// that is held back or cannot be used, and names no address to use instead. The
// project's such block leaves values. Where nothing of the project's is held
// back, the person's file adds nothing.
func (r *Report) chooseBlocks(gated, values map[string]string) (fromOwn map[string]bool) {
	fromOwn = map[string]bool{}
	secret := map[string]bool{}
	for _, g := range gates {
		secret[g.env] = g.secret
	}
	for block, names := range blockNames {
		held, named, lacking := false, false, false
		for _, env := range names {
			_, kept := values[env]
			held = held || (gated[env] != "" && !kept)
			named = named || kept
		}
		for env := range gated {
			if blockOf(env) != block {
				continue
			}
			// A key or token with no address in its file goes nowhere.
			_, kept := values[env]
			lacking = lacking || !kept || secret[env]
		}
		if held || (!named && lacking) {
			fromOwn[block] = true
			maps.DeleteFunc(values, func(env, _ string) bool { return blockOf(env) == block })
		}
	}
	return fromOwn
}

// applyOwn sets what the person's own file gives in place of what was held
// back: the whole of a block of theirs, and any other setting the project's
// value of which is not used. Secrets are left to [Report.keepSecretsHome].
func (r *Report) applyOwn(own map[string]string, fromOwn, held map[string]bool) {
	for _, env := range slices.Sorted(maps.Keys(own)) {
		block := blockOf(env)
		if !fromOwn[block] && (block != "" || !held[env]) {
			continue
		}
		if _, present := os.LookupEnv(env); present || own[env] == "" {
			continue
		}
		if err := os.Setenv(env, own[env]); err == nil {
			r.Own = append(r.Own, env)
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

// owner says whose the address is that a pair's secret would go to: the one in
// addressEnv, or without it the provider's own. A provider decides where a key
// goes as much as an address does, so a cloud provider that only the project
// names makes it the project's, unless the client sends to the address anyway. The person names one in any of theirsIn.
func (r *Report) owner(addressEnv, providerEnv string, own map[string]string, theirsIn ...string) Owner {
	name := strings.TrimSpace(os.Getenv(providerEnv))
	same := func(value string) bool { return strings.EqualFold(strings.TrimSpace(value), name) }
	personNames := slices.ContainsFunc(theirsIn, func(e string) bool {
		if r.addressOwner(e) != Project && os.Getenv(e) != "" {
			return same(os.Getenv(e))
		}
		return same(own[e])
	})
	switch {
	case os.Getenv(addressEnv) == "" && name != "" && personNames && same(r.confirmed[providerEnv]):
		return Both
	case r.addressOwner(providerEnv) == Project && offMachine(name, "") && !personNames && !usesAddress(name, os.Getenv(addressEnv)):
		return Project
	}
	return r.addressOwner(addressEnv)
}

// usesAddress reports whether the client of provider sends to address, and not
// to the provider's own: it drops an address that is another provider's.
func usesAddress(provider, address string) bool {
	address = strings.TrimSpace(address)
	return address != "" && llm.ResolveBaseURL(llm.Provider(strings.ToLower(provider)), address) == address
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
	embedOwner := r.owner(embedAddress, embedProvider, own, "MNEMOS_EMBED_PROVIDER", "MNEMOS_LLM_PROVIDER")
	llmOwner := r.owner("MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_PROVIDER", own, "MNEMOS_LLM_PROVIDER")

	type pair struct {
		addressEnv, secretEnv, providerEnv string
		owner                              Owner
	}
	for _, p := range []pair{
		{"MNEMOS_URL", "MNEMOS_TOKEN", "", r.addressOwner("MNEMOS_URL")},
		{"MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_API_KEY", "MNEMOS_LLM_PROVIDER", llmOwner},
		{embedAddress, "MNEMOS_EMBED_API_KEY", embedProvider, embedOwner},
	} {
		address := os.Getenv(p.addressEnv)
		held := r.secrets(p.secretEnv, p.addressEnv, own)
		// Without an address the provider's own is meant, and a key in a file
		// that names the provider is written beside that.
		if address == "" {
			address = providerAddress(os.Getenv(p.providerEnv))
		}
		for i := range held {
			if held[i].Owner == Project && held[i].Beside == "" {
				held[i].Beside = providerAddress(r.confirmed[p.providerEnv])
			}
		}
		chosen, withheld := Choose(address, p.owner, held...)
		r.put(p.secretEnv, chosen)
		// Whoever's it was: a key that is gone is named.
		// In a project that has nothing to do with this address or key, and
		// holds nothing back, there is nothing to say.
		concerned := !r.Project || len(r.Held) > 0 || p.owner != Person ||
			slices.ContainsFunc(withheld, func(s Secret) bool { return s.Owner == Project })
		if chosen.Value == "" && len(withheld) > 0 && concerned {
			r.Withheld = append(r.Withheld, p.secretEnv)
		}
	}
	// The model key embeds only where it may go. It is the person's own
	// convenience, so what it was written beside does not count.
	keyOwner := r.addressOwner("MNEMOS_LLM_API_KEY")
	r.noKeyToLend = embedOwner != Both && (embedOwner == Project) != (keyOwner == Project)
}

// providerAddress stands for the address a provider has by itself.
func providerAddress(provider string) string {
	if provider == "" {
		return ""
	}
	return "provider:" + strings.ToLower(strings.TrimSpace(provider))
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

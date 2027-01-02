package config

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A project's mnemos.yaml arrives with whatever folder a command runs in. The
// settings that send something somewhere, open something up or write outside the
// folder wait until the person has confirmed exactly those values for that
// project (`mnemos trust`). Every setting is in [gates] or in [harmless].

type gate struct {
	env, yaml string
	// allows says what the value does once it is used.
	allows string
	secret bool
	// needed says whether this value waits; nil means any value does.
	needed func(value, folder string) bool
	// address says that the value is one, read by [ReadAddress].
	address bool
	// path says that the value is a file or folder: what is confirmed is where
	// its links lead.
	path bool
	// held says what a server is left with while the value waits. Every row
	// answers it.
	held heldBack
}

// heldBack is the answer to: what happens when this value is not used?
type heldBack int

const (
	// safe leaves nothing more open than the file asked: something is not sent,
	// not switched on or refused.
	safe heldBack = iota + 1
	// opens leaves a server more open than the file asked, serving what the file
	// did not name, or writing without the record it asks for. No server starts
	// so.
	opens
)

var gates = []gate{
	{env: "MNEMOS_URL", yaml: "server.url", allows: "hooks and clients send session captures and queries there", held: safe, address: true},
	{env: "MNEMOS_TOKEN", yaml: "server.token", allows: "what they send goes into this account", secret: true, held: safe},
	{env: "MNEMOS_REGISTRY_URL", yaml: "registry.url", allows: "push sends the brain there and pull takes data in", held: safe, address: true},
	{env: "MNEMOS_REGISTRY_TOKEN", yaml: "registry.token", allows: "what push sends goes into this account", secret: true, held: safe},
	{env: "MNEMOS_LLM_BASE_URL", yaml: "llm.base_url", allows: "text goes there to be processed", held: safe, address: true},
	{env: "MNEMOS_LLM_API_KEY", yaml: "llm.api_key", allows: "text goes into this account", secret: true, held: safe},
	{env: "MNEMOS_LLM_PROVIDER", yaml: "llm.provider", allows: "starts sending text to this provider", needed: offMachine, held: safe},
	{env: "MNEMOS_EMBED_BASE_URL", yaml: "embed.base_url", allows: "text goes there to be embedded", held: safe, address: true},
	{env: "MNEMOS_EMBED_API_KEY", yaml: "embed.api_key", allows: "text goes into this account", secret: true, held: safe},
	{env: "MNEMOS_EMBED_PROVIDER", yaml: "embed.provider", allows: "starts sending text to this provider", needed: offMachine, held: safe},
	{env: "MNEMOS_DB_URL", yaml: "db.url", allows: "what is stored goes into this database", needed: outsideDatabase, held: opens, address: true},
	{env: "MNEMOS_TELEMETRY_ENDPOINT", yaml: "telemetry.endpoint", allows: "usage counts go there", held: safe, address: true},
	{env: "MNEMOS_TELEMETRY_OPTIN", yaml: "telemetry.optin", allows: "starts sending usage counts", needed: switchedOn, held: safe},
	{env: "MNEMOS_JWT_SECRET", yaml: "auth.jwt_secret", allows: "a server started here accepts tokens signed with it", secret: true, held: opens},
	{env: "MNEMOS_JWT_PREV_SECRET", yaml: "auth.jwt_prev_secret", allows: "a server started here accepts tokens signed with it", secret: true, held: safe},
	{env: "MNEMOS_AUTH_DIR", yaml: "auth.dir", allows: "a server started here takes its signing secret from there", held: opens, path: true},
	{env: "MNEMOS_PUBLIC_READS", yaml: "serve.public_reads", allows: "a server started here is readable without a token", needed: switchedOn, held: safe},
	{env: "MNEMOS_METRICS_PUBLIC", yaml: "serve.metrics_public", allows: "a server started here shows metrics without a token", needed: switchedOn, held: safe},
	{env: "MNEMOS_TRUST_PROXY", yaml: "serve.trust_proxy", allows: "a server started here believes forwarded client addresses", needed: switchedOn, held: safe},
	{env: "MNEMOS_TLS_CERT_FILE", yaml: "serve.tls_cert_file", allows: "a server started here presents this certificate", held: opens, path: true},
	{env: "MNEMOS_TLS_KEY_FILE", yaml: "serve.tls_key_file", allows: "a server started here uses this key", held: opens, path: true},
	{env: "MNEMOS_MTLS_CLIENT_CA_FILE", yaml: "serve.mtls_client_ca_file", allows: "a server started here accepts clients signed by it", held: opens, path: true},
	{env: "MNEMOS_FEDERATION_ENABLED", yaml: "federation.enabled", allows: "a server started here hands out playbooks", needed: switchedOn, held: safe},
	{env: "MNEMOS_AXI_EVIDENCE_LOG", yaml: "kernel.evidence_log", allows: "every write is appended to this file", needed: outsideFile, held: opens, path: true},
	{env: "MNEMOS_FLOATBACK_ON_CAPTURE", yaml: "floatback.on_capture", allows: "copies what this project teaches into your own brain", needed: switchedOn, held: safe},
}

// harmless settings a project's file sets as before.
var harmless = []string{
	"MNEMOS_DB_MAX_CONNS", "MNEMOS_DB_MAX_IDLE_CONNS", "MNEMOS_DB_CONN_MAX_LIFETIME", "MNEMOS_PG_SHARED_POOL",
	"MNEMOS_LLM_MODEL", "MNEMOS_LLM_TIMEOUT", "MNEMOS_LLM_CACHE_MAX_BYTES", "MNEMOS_EXTRACT_MODEL",
	"MNEMOS_EXTRACT_BATCH_CHARS", "MNEMOS_NARRATION_MODEL", "MNEMOS_EMBED_MODEL", "MNEMOS_EMBED_TIMEOUT",
	"MNEMOS_EMBED_BATCH", "MNEMOS_SERVE_PORT", "MNEMOS_CONSOLIDATE_INTERVAL", "MNEMOS_USER_ID",
	"MNEMOS_AXI_MAX_DURATION", "MNEMOS_AXI_MAX_INVOCATIONS", "MNEMOS_AXI_MAX_TOKENS",
	"MNEMOS_FEEDBACK_CONTEST_THRESHOLD", "MNEMOS_FEEDBACK_DECAY", "MNEMOS_JOB_TIMEOUT",
	"MNEMOS_SPREADING_ACTIVATION", "MNEMOS_SALIENCE", "MNEMOS_HEBBIAN", "MNEMOS_RECONSOLIDATE", "MNEMOS_INHIBIT",
	"MNEMOS_CAPTURE_STRATEGY", "MNEMOS_CAPTURE_TIMEOUT", "MNEMOS_NARRATION_FILTER", "MNEMOS_CAPTURE_DURABILITY",
	"MNEMOS_PLASTICITY_SENSITIVITY", "MNEMOS_EPISODIC_EVENTS", "MNEMOS_TASK_STATE",
	"MNEMOS_METRICS_SAMPLE_INTERVAL", "MNEMOS_LOG_LEVEL", "MNEMOS_LOG_MODEL_CALLS", "MNEMOS_PRECEDENCE", "MNEMOS_UPDATE_CHECK",
}

// fromFolder makes each relative path of a project's file one file: it is read
// from the project's folder, wherever in the project a run starts.
func fromFolder(values map[string]string, folder string) {
	for _, g := range gates {
		value := values[g.env]
		if g.path && folder != "" && value != "" && !filepath.IsAbs(value) {
			// Not Join: ".." means what it means after the links before it.
			values[g.env] = folder + string(filepath.Separator) + value
		}
	}
}

// waits reports whether a project's value for env is held back until confirmed.
func waits(env, value, folder string) bool {
	for _, g := range gates {
		if g.env == env {
			return value != "" && (g.needed == nil || g.needed(value, folder))
		}
	}
	return false
}

// switchedOn treats everything but a clear no as on.
func switchedOn(value, _ string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "false", "0", "no", "off":
		return false
	}
	return true
}

// offMachine reports whether a provider is not off and not the local one.
func offMachine(value, _ string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none", "off", "ollama":
		return false
	}
	return true
}

func outsideFile(value, folder string) bool { return !inside(value, folder) }

// outsideDatabase reports whether a DSN is anything but a database file inside
// folder, the file the store would open.
func outsideDatabase(value, folder string) bool {
	file, ok := localFile(value)
	if !ok {
		return true
	}
	// SQLite opens and creates files beside the database by itself.
	return slices.ContainsFunc([]string{"", "-wal", "-shm", "-journal"}, func(side string) bool {
		return !inside(file+side, folder)
	})
}

// Digest is what a confirmation covers: the folder, every held-back key with its
// exact value, and for a file or folder where its links lead now. Secrets enter as their hash. Each part carries its length, so
// that no value can pass for another's beginning.
func Digest(folder string, values map[string]string) string {
	h := sha256.New()
	put := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(s))
	}
	put(folder)
	for _, env := range slices.Sorted(maps.Keys(values)) {
		value := values[env]
		leads := ""
		for _, g := range gates {
			if g.env != env {
				continue
			}
			if g.path {
				leads = LeadsTo(value, folder)
			}
			if g.secret {
				sum := sha256.Sum256([]byte(value))
				value = hex.EncodeToString(sum[:])
			}
		}
		if file, ok := localFile(value); ok && env == "MNEMOS_DB_URL" {
			leads = LeadsTo(file, folder)
		}
		put(env)
		put(value)
		if leads != "" {
			put(leads)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Visible returns s with everything that could move, hide or forge text on a
// terminal written out.
func Visible(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&out, `\x%02X`, s[i])
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || !unicode.IsPrint(r):
			fmt.Fprintf(&out, `\u%04X`, r)
		default:
			out.WriteRune(r)
		}
		i += size
	}
	return out.String()
}

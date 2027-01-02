package mnemos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/felixgeelhaar/chronos/embed"
	fileconfig "go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/embedding"
	"go.klarlabs.de/mnemos/internal/kernel"
	"go.klarlabs.de/mnemos/internal/llm"
	"go.klarlabs.de/mnemos/internal/pipeline"
	"go.klarlabs.de/mnemos/internal/query"
	"go.klarlabs.de/mnemos/internal/relate"
	"go.klarlabs.de/mnemos/internal/store"
)

// New constructs a [Memory] from the supplied options. When no mode
// option is supplied, [WithPassiveMode] is assumed; when no storage
// option is supplied, the DSN is resolved from MNEMOS_DB_URL > a
// project-local .mnemos/mnemos.db (walked up from the working directory
// like .git) > the XDG default ~/.local/share/mnemos/mnemos.db.
//
// The caller is responsible for blank-importing the storage providers
// it needs. The simplest pattern:
//
//	import _ "go.klarlabs.de/mnemos/sqlite"
//
// will let the default DSN resolve. For Postgres, MySQL, libSQL, or
// in-memory storage, blank-import the corresponding sub-package.
//
// Returned [Memory] holds an open storage handle; the caller MUST call
// [Memory.Close] when finished.
//
// The returned Memory is safe for concurrent use by multiple goroutines:
// concurrent Remember / RememberClaim / RememberEvent calls each run as
// an independent governed session, and [Memory.LastWriteSession] reflects
// whichever write finished last. See the [Memory] documentation for the
// full concurrency contract.
func New(opts ...Option) (Memory, error) {
	cfg := config{
		mode:    modePassive,
		actorID: resolveActor(),
	}
	for _, opt := range opts {
		opt.applyOption(&cfg)
	}
	return newFromCfg(cfg)
}

// newFromCfg assembles a Memory from a fully-built config. Split out from [New] so
// [Memory.Tenant] can re-run the assembly against a tenant-scoped DSN, reusing the
// same client/extractor/kernel wiring.
func newFromCfg(cfg config) (Memory, error) {
	dsn := cfg.storageDSN
	if dsn == "" {
		dsn = resolveDSN()
	}
	if dsn == "" {
		return nil, errors.New("mnemos: no storage DSN; set MNEMOS_DB_URL or call WithStorage (with no home folder and no data folder, none is taken from the working folder)")
	}

	ctx := context.Background()
	conn, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("mnemos: open storage %q: %w", dsn, err)
	}

	// Build the LLM + embedding clients per the configured mode. The
	// internal types are wrapped behind providers.TextGenerator /
	// providers.Embedder for shared mode and built from ProviderConfig
	// for enhanced mode. Passive mode leaves them nil and the engines
	// degrade gracefully.
	llmClient, embClient, err := buildClients(cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("mnemos: build providers: %w", err)
	}

	// Build the extractor. Passive uses the rule-based engine; shared
	// and enhanced wrap an internal LLMEngine around the provided
	// client (bypassing pipeline.NewExtractor's env-driven path).
	extractor, err := buildExtractor(cfg.mode, llmClient)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("mnemos: build extractor: %w", err)
	}

	// The same constructor every cmd surface uses (newQueryEngine), so the
	// embedded store gets exactly the capabilities they get: the full-text leg,
	// decisions, incidents and the retraction journal (ADR 0037). It used to
	// chain them by hand here, which is how a capability added to the shared
	// constructor would have silently skipped the library.
	q := query.NewEngineWith(conn.Events, conn.Claims, conn.Relationships, query.EngineDeps{
		Embeddings:  conn.Embeddings,
		EmbedClient: embClient,
		LLM:         llmClient,
		Decisions:   conn.Decisions,
		Incidents:   conn.Incidents,
		Journal:     conn.Journal,
		// ADR 0038: recorded-as-of trust reads source dependence.
		Dependencies: conn.Dependencies,
	})

	// Chronos: use the supplied engine or boot a default in-memory one.
	// The default engine lets RememberEvent / Timeline work out of the
	// box; consumers wanting durable temporal patterns supply
	// WithChronos() with their own configured engine.
	chronosEngine := cfg.chronos
	chronosOwned := false
	if chronosEngine == nil {
		chronosEngine, err = embed.New() // defaults to memory storage
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("mnemos: boot embedded chronos: %w", err)
		}
		chronosOwned = true
	}

	m := &memory{
		conn:         conn,
		actorID:      cfg.actorID,
		info:         deriveInfo(cfg, dsn),
		cfg:          cfg,
		dsn:          dsn,
		tenant:       tenantFromDSN(dsn),
		extractor:    extractor,
		relator:      relate.NewEngine(),
		query:        q,
		embedder:     embClient,
		chronos:      chronosEngine,
		chronosOwned: chronosOwned,
		// logger backs the governed-write kernel's domain-event log. Nil
		// (the default) keeps axi chatter off stderr; WithLogger injects
		// a caller-supplied sink.
		logger: cfg.logger,
	}
	// Root context for background embedding work, cancelled by Close so
	// in-flight goroutines stop before the connection goes away.
	m.embedCtx, m.embedCancel = context.WithCancel(context.Background())
	m.embedSlots = make(chan struct{}, embedConcurrency)

	// The cumulative token budget (WithTokenBudget) is enforced at the
	// Mnemos layer across writes: a pre-execution gate rejects writes once
	// it's exhausted, and the threshold-crossing write reports post-hoc.
	// See governed_writes.go. It is distinct from axi's per-write MaxTokens
	// (env-driven), which caps a single session's spend.
	if cfg.tokenBudgetSet {
		m.tokenBudget = cfg.tokenBudget
	}

	// Build the in-process axi kernel every public write routes through.
	// This is unconditional: there is no direct-write fallback, so the
	// spec non-negotiable ("every write passes through axi-go") holds by
	// construction. The per-write budget is permissive (env-derived,
	// itself defaulting to unlimited tokens) so existing flows don't
	// break.
	budget := kernel.BudgetFromEnv()
	wkernel, err := buildWriteKernel(m, budget, cfg.evidenceLog)
	if err != nil {
		_ = conn.Close()
		if chronosOwned {
			_ = chronosEngine.Close()
		}
		return nil, fmt.Errorf("mnemos: build write kernel: %w", err)
	}
	m.wkernel = wkernel

	return m, nil
}

// buildClients converts the mode + supplied options into internal LLM
// and embedding clients. Returns (nil, nil, nil) for passive mode.
func buildClients(cfg config) (llm.Client, embedding.Client, error) {
	switch cfg.mode {
	case modePassive:
		return nil, nil, nil

	case modeShared:
		var lc llm.Client
		var ec embedding.Client
		if cfg.textGen != nil {
			lc = newTextGenAdapter(cfg.textGen)
		}
		if cfg.embedder != nil {
			ec = newEmbedderAdapter(cfg.embedder)
		}
		return lc, ec, nil

	case modeEnhanced:
		llmCfg := llm.Config{
			Provider: llm.Provider(cfg.enhancedCfg.LLMProvider),
			APIKey:   cfg.enhancedCfg.LLMAPIKey,
			Model:    cfg.enhancedCfg.LLMModel,
			BaseURL:  cfg.enhancedCfg.LLMBaseURL,
		}
		lc, err := llm.NewClient(llmCfg)
		if err != nil {
			return nil, nil, fmt.Errorf("llm client: %w", err)
		}

		embCfg := embedding.Config{
			Provider: llm.Provider(cfg.enhancedCfg.EmbedProvider),
			APIKey:   cfg.enhancedCfg.EmbedAPIKey,
			Model:    cfg.enhancedCfg.EmbedModel,
			BaseURL:  cfg.enhancedCfg.EmbedBaseURL,
		}
		if embCfg.Provider == "" {
			embCfg.Provider = llmCfg.Provider
		}
		if embCfg.APIKey == "" {
			embCfg.APIKey = llmCfg.APIKey
		}
		if embCfg.BaseURL == "" {
			embCfg.BaseURL = llmCfg.BaseURL
		}
		ec, err := embedding.NewClient(embCfg)
		if err != nil {
			// Embedding failure is not fatal; the query engine falls
			// back to token-overlap. Surface as a soft warning rather
			// than refusing to build.
			ec = nil
		}
		return lc, ec, nil

	default:
		return nil, nil, fmt.Errorf("unknown mode %d", cfg.mode)
	}
}

// buildExtractor returns a pipeline.Extractor matched to the mode. For
// passive, it's rule-based. For shared/enhanced, it wraps an LLM engine
// around the provided client.
func buildExtractor(m mode, lc llm.Client) (*pipeline.Extractor, error) {
	if m == modePassive || lc == nil {
		// Rule-based: never fails to construct.
		ext, err := pipeline.NewExtractor(false)
		if err != nil {
			return nil, err
		}
		return ext, nil
	}
	// Use the pipeline's LLM extractor so token usage is captured into
	// LastUsage — the bridge that lets the kernel's MaxTokens budget sum
	// real spend across each governed write.
	return pipeline.NewLLMExtractor(lc, pipeline.ExtractionCacheDir()), nil
}

// resolveDSN mirrors cmd/mnemos's DSN resolution: MNEMOS_DB_URL > a
// project-local .mnemos/mnemos.db (walked up from CWD like .git) > the
// XDG default ~/.local/share/mnemos/mnemos.db.
func resolveDSN() string {
	if u := os.Getenv("MNEMOS_DB_URL"); u != "" {
		return u
	}
	// Without a home or data folder none is taken from the working folder.
	if fileconfig.DataHome() == "" {
		return ""
	}
	return "sqlite://" + resolveDBPath()
}

func resolveDBPath() string {
	if p, _, ok := findProjectDB(); ok {
		return p
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if dataHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return filepath.Join("data", "mnemos.db")
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dataHome, "mnemos", "mnemos.db")
}

// findProjectDB walks up from CWD looking for a .mnemos directory.
// Stops at filesystem root or home directory to avoid adopting a parent
// project's DB by accident.
func findProjectDB() (dbPath, projectRoot string, ok bool) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", false
	}
	home, _ := os.UserHomeDir()
	dir := cwd
	for {
		if fileconfig.HasProject(dir) {
			if err := fileconfig.CheckProjectBrain(dir); err != nil {
				fileconfig.Tell(err)
				return "", "", false
			}
			path, err := fileconfig.Gate(dir, ".mnemos/mnemos.db", fileconfig.Open)
			if _, serr := os.Stat(path); err == nil && serr == nil {
				return path, dir, true
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir || parent == home {
			return "", "", false
		}
		dir = parent
	}
}

// resolveActor returns the actor id every write is stamped with. Reads
// MNEMOS_USER_ID; falls back to domain.SystemUser for unattributed
// writes. Library consumers can override via [WithActor].
func resolveActor() string {
	if id := os.Getenv("MNEMOS_USER_ID"); id != "" {
		return id
	}
	return domain.SystemUser
}

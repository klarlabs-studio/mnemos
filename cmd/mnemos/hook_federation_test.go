package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/query"
	"go.klarlabs.de/mnemos/internal/testhome"
)

func TestRepoBrainDSN(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("MNEMOS_URL", "") // not hosted
	// An opted-in repo below home.
	repo := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".mnemos"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "pkg", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	// The global brain is elsewhere.
	t.Setenv("MNEMOS_DB_URL", "sqlite://"+filepath.Join(home, ".local/share/mnemos/mnemos.db"))

	want := "sqlite://" + filepath.Join(repo, ".mnemos", "mnemos.db")
	if got, root := repoBrain(sub); got != want || root != repo {
		t.Errorf("repoBrain(%q) = (%q, %q), want (%q, %q)", sub, got, root, want, repo)
	}

	// Outside any repo (a bare dir under home) → no overlay.
	if got, _ := repoBrain(home); got != "" {
		t.Errorf("no repo → want empty, got %q", got)
	}

	// Empty cwd → no overlay.
	if got, _ := repoBrain(""); got != "" {
		t.Errorf("empty cwd → want empty, got %q", got)
	}

	// When the repo brain IS the pinned global brain, it is not an overlay.
	t.Setenv("MNEMOS_DB_URL", want)
	if got, _ := repoBrain(sub); got != "" {
		t.Errorf("repo brain == global → want empty, got %q", got)
	}
}

func TestRepoBrainDSN_HostedIsGlobalOnly(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	repo := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".mnemos"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MNEMOS_URL", "https://brain.example.com") // hosted
	if got, _ := repoBrain(repo); got != "" {
		t.Errorf("hosted mode has no repo overlay, got %q", got)
	}
}

// TestHostedWorkspaceTenant covers the hosted-federation tenant resolver (ADR
// 0009 Phase 3): a named workspace's tenant wins, a .mnemos repo falls back to
// its git-remote-derived tenant, and neither yields "".
func TestHostedWorkspaceTenant(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	// A named workspace over one folder.
	wsFolder := filepath.Join(home, "acme")
	if err := os.MkdirAll(wsFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := workspaceRegistry{Workspaces: map[string]*workspace{
		"acme": {Folders: []string{wsFolder}, DB: "sqlite:///w/acme.db"},
	}}
	if err := saveWorkspaceRegistry(reg); err != nil {
		t.Fatal(err)
	}
	if got, want := hostedWorkspaceTenant(wsFolder), deriveHostedTenant("acme"); got != want {
		t.Errorf("workspace tenant = %q, want %q", got, want)
	}

	// A .mnemos repo (no workspace) with a git remote → repo-key-derived tenant.
	repo := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".mnemos"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init")
	runGit(t, repo, "remote", "add", "origin", "https://example.com/proj.git")
	if got, want := hostedWorkspaceTenant(repo), deriveHostedTenant("https://example.com/proj.git"); got != want {
		t.Errorf("repo tenant = %q, want %q", got, want)
	}

	// Neither a workspace nor a repo → no scoped tenant.
	if got := hostedWorkspaceTenant(home); got != "" {
		t.Errorf("bare home → want empty, got %q", got)
	}
	if got := hostedWorkspaceTenant(""); got != "" {
		t.Errorf("empty cwd → want empty, got %q", got)
	}
}

func TestWithBrainDSN_RestoresEnv(t *testing.T) {
	t.Setenv("MNEMOS_DB_URL", "sqlite:///global.db")
	withBrainDSN("sqlite:///repo.db", func() {
		if os.Getenv("MNEMOS_DB_URL") != "sqlite:///repo.db" {
			t.Error("MNEMOS_DB_URL not repointed inside withBrainDSN")
		}
	})
	if os.Getenv("MNEMOS_DB_URL") != "sqlite:///global.db" {
		t.Error("MNEMOS_DB_URL not restored after withBrainDSN")
	}

	// When unset before, it is unset after.
	_ = os.Unsetenv("MNEMOS_DB_URL")
	withBrainDSN("sqlite:///repo.db", func() {})
	if _, present := os.LookupEnv("MNEMOS_DB_URL"); present {
		t.Error("MNEMOS_DB_URL should be unset after withBrainDSN when it started unset")
	}
}

func TestMergeRecall_RepoWinsAndDedups(t *testing.T) {
	repo := []recallClaim{
		{Text: "uses Kafka", Source: "workspace"},
		{Text: "shared fact", Source: "workspace"},
	}
	global := []recallClaim{
		{Text: "shared fact", Source: "global"}, // duplicate → repo wins
		{Text: "general pref", Source: "global"},
	}
	merged, contra := mergeRecall(repo, 1, global, 2, query.PrecedenceTenantWins)
	if len(merged) != 3 {
		t.Fatalf("want 3 merged claims, got %d: %+v", len(merged), merged)
	}
	// Repo claims lead.
	if merged[0].Source != "workspace" || merged[1].Source != "workspace" {
		t.Errorf("repo claims should lead: %+v", merged)
	}
	// The shared fact is attributed to repo, not global.
	for _, c := range merged {
		if c.Text == "shared fact" && c.Source != "workspace" {
			t.Errorf("duplicate should resolve to repo, got %q", c.Source)
		}
	}
	if contra != 3 {
		t.Errorf("contradictions should sum: want 3, got %d", contra)
	}
}

// TestMergeRecall_PrecedencePolicies exercises the ADR 0011 Phase C policy at
// the recall merge point: tenant-wins preserves today's output, global-wins
// flips the duplicate winner, and surface-dissonance keeps both conflicting
// claims and flags them.
func TestMergeRecall_PrecedencePolicies(t *testing.T) {
	repo := func() []recallClaim {
		return []recallClaim{
			{Text: "shared fact", Source: "workspace", TrustScore: 0.9},
			{Text: "the API is stable", Source: "workspace"},
		}
	}
	global := func() []recallClaim {
		return []recallClaim{
			{Text: "shared fact", Source: "global", TrustScore: 0.4}, // duplicate
			{Text: "the API is not stable", Source: "global"},        // conflict
		}
	}

	t.Run("tenant-wins keeps the repo copy of a duplicate", func(t *testing.T) {
		merged, _ := mergeRecall(repo(), 0, global(), 0, query.PrecedenceTenantWins)
		dup := findByText(merged, "shared fact")
		if dup == nil || dup.Source != "workspace" {
			t.Fatalf("duplicate should resolve to workspace: %+v", dup)
		}
		for _, c := range merged {
			if c.Conflicted {
				t.Errorf("tenant-wins must never flag dissonance: %+v", c)
			}
		}
	})

	t.Run("global-wins flips the duplicate winner", func(t *testing.T) {
		merged, _ := mergeRecall(repo(), 0, global(), 0, query.PrecedenceGlobalWins)
		dup := findByText(merged, "shared fact")
		if dup == nil || dup.Source != "global" {
			t.Fatalf("global-wins should keep the global copy: %+v", dup)
		}
		// Global tier now leads.
		if merged[0].Source != "global" {
			t.Errorf("global tier should lead under global-wins: %+v", merged)
		}
	})

	t.Run("surface-dissonance keeps both and flags the conflict", func(t *testing.T) {
		merged, _ := mergeRecall(repo(), 0, global(), 0, query.PrecedenceSurfaceDissonance)
		stable := findByText(merged, "the API is stable")
		notStable := findByText(merged, "the API is not stable")
		if stable == nil || notStable == nil {
			t.Fatalf("both sides of the conflict must survive: %+v", merged)
		}
		if !stable.Conflicted || !notStable.Conflicted {
			t.Errorf("both conflicting claims should be flagged: %+v / %+v", stable, notStable)
		}
		// A mere duplicate is not a conflict and must stay unflagged.
		if dup := findByText(merged, "shared fact"); dup == nil || dup.Conflicted {
			t.Errorf("duplicate should not be flagged as dissonance: %+v", dup)
		}
		// The renderer surfaces the warning.
		if out := renderRecall(merged, 0); !strings.Contains(out, "global and this workspace disagree") {
			t.Errorf("renderRecall should warn on dissonance: %q", out)
		}
	})
}

func findByText(claims []recallClaim, text string) *recallClaim {
	for i := range claims {
		if claims[i].Text == text {
			return &claims[i]
		}
	}
	return nil
}

func TestRenderRecall_TagsOnlyWhenRepoPresent(t *testing.T) {
	// Global-only: no tier tags, no repo footer.
	globalOnly := renderRecall([]recallClaim{{Type: "fact", Text: "x", Source: "global"}}, 0)
	if strings.Contains(globalOnly, "{global}") || strings.Contains(globalOnly, "scoped to this workspace") {
		t.Errorf("global-only recall should not tag tiers: %q", globalOnly)
	}
	// With a repo overlay: tags appear and the precedence note is shown.
	mixed := renderRecall([]recallClaim{
		{Type: "fact", Text: "r", Source: "workspace"},
		{Type: "fact", Text: "g", Source: "global"},
	}, 0)
	if !strings.Contains(mixed, "{workspace}") || !strings.Contains(mixed, "{global}") {
		t.Errorf("mixed recall should tag both tiers: %q", mixed)
	}
	if !strings.Contains(mixed, "override {global}") {
		t.Errorf("mixed recall should explain precedence: %q", mixed)
	}
}

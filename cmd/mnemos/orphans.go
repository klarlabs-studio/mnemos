package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/integrity"
	"go.klarlabs.de/mnemos/internal/workflow"
)

// `mnemos orphans` is the evidence-integrity inventory of the live beliefs
// (#610). Brain health reports one number, orphan_claims; this separates its
// causes (no link, a link to a source record that is gone, evidence that was
// withdrawn) and says which beliefs are kept out of answer support and why.
//
//	mnemos orphans [--list] [--json]          read-only inventory
//	mnemos orphans repair [--apply] [--json]  preview, or apply, verified repairs
//
// The inventory writes nothing. Without --list it prints counts only, so its
// output is safe to paste: no belief text, no source content, no ids.
//
// repair previews by default and writes only with --apply. It reattaches a
// belief to its original source only where that source verifies
// (integrity.PlanRepair), re-verifies at write time, journals each link
// through the governed writer, and repeated runs converge. It never deletes
// and never guesses a link.

const orphansUsage = "\n  mnemos orphans [--list] [--json]\n  mnemos orphans repair [--apply] [--json]"

type orphansArgs struct {
	repair bool
	apply  bool
	list   bool
}

func parseOrphansArgs(args []string) (orphansArgs, error) {
	var a orphansArgs
	if len(args) > 0 && args[0] == "repair" {
		a.repair = true
		args = args[1:]
	}
	for _, arg := range args {
		switch {
		case arg == "--list" && !a.repair:
			a.list = true
		case arg == "--apply" && a.repair:
			a.apply = true
		default:
			return orphansArgs{}, NewUserError("unknown argument %q for orphans%s", arg, orphansUsage)
		}
	}
	return a, nil
}

func handleOrphans(args []string, f Flags) {
	a, err := parseOrphansArgs(args)
	if err != nil {
		exitWithMnemosError(f.Verbose, err)
		return
	}
	switch {
	case a.repair && a.apply && !f.DryRun:
		err = applyOrphanRepair(f)
	case a.repair:
		err = previewOrphanRepair(f)
	default:
		err = orphanInventory(a.list, f)
	}
	if err != nil {
		exitWithMnemosError(f.Verbose, err)
	}
}

// readIntegrity opens the store, runs fn over a read-only inventory, and
// closes it. Nothing it calls writes.
func readIntegrity(fn func(context.Context, integrity.Repos, integrity.Report) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), jobTimeout())
	defer cancel()
	conn, err := openConn(ctx)
	if err != nil {
		return NewSystemError(err, "open store")
	}
	defer func() { _ = conn.Close() }()
	repos := integrity.Repos{Claims: conn.Claims, Events: conn.Events, Journal: conn.Journal}
	rep, err := integrity.Inventory(ctx, repos)
	if err != nil {
		return NewSystemError(err, "evidence inventory")
	}
	return fn(ctx, repos, rep)
}

func orphanInventory(list bool, f Flags) error {
	return readIntegrity(func(_ context.Context, _ integrity.Repos, rep integrity.Report) error {
		if !list {
			rep.Entries = nil
		}
		if f.JSON {
			return printJSON(rep)
		}
		printIntegrityTotals(os.Stdout, rep.Totals)
		if list {
			for _, e := range rep.Entries {
				fmt.Printf("  %s  %-14s %s\n", e.ClaimID, e.Class, e.Explanation)
			}
		}
		return nil
	})
}

func printIntegrityTotals(w io.Writer, t integrity.Totals) {
	_, _ = fmt.Fprintf(w, "live beliefs:        %d\n", t.Live)
	_, _ = fmt.Fprintf(w, "  supported:         %d  (eligible to support answers)\n", t.Supported)
	_, _ = fmt.Fprintf(w, "  missing_link:      %d  (no evidence link recorded)\n", t.MissingLink)
	_, _ = fmt.Fprintf(w, "  missing_source:    %d  (linked source record not stored)\n", t.MissingSource)
	_, _ = fmt.Fprintf(w, "  unsupported:       %d  (evidence closed or retracted)\n", t.Unsupported)
	_, _ = fmt.Fprintf(w, "answer-ineligible:   %d  (kept, excluded from answer support)\n", t.Ineligible)
	_, _ = fmt.Fprintf(w, "dangling links:      %d\nretracted links:     %d\nclosed links:        %d\n",
		t.DanglingLinks, t.RetractedLinks, t.ClosedLinks)
}

func previewOrphanRepair(f Flags) error {
	return readIntegrity(func(ctx context.Context, repos integrity.Repos, rep integrity.Report) error {
		plan, err := integrity.PlanRepair(ctx, repos, rep)
		if err != nil {
			return NewSystemError(err, "plan evidence repair")
		}
		if f.JSON {
			return printJSON(plan)
		}
		printRepairPlan(plan)
		fmt.Println("\n(preview — nothing written; re-run with --apply to link the verified sources)")
		return nil
	})
}

func printRepairPlan(plan integrity.RepairPlan) {
	fmt.Printf("verified repairs: %d\n", len(plan.Proposals))
	for _, p := range plan.Proposals {
		fmt.Printf("  %s <- %s  (%s)\n", p.ClaimID, p.EventID, p.SourceDocument)
	}
	fmt.Printf("left unresolved:  %d\n", len(plan.Unresolved))
	for _, u := range plan.Unresolved {
		fmt.Printf("  %s  %-14s %s\n", u.ClaimID, u.Class, u.Reason)
	}
}

func applyOrphanRepair(f Flags) error {
	return runJob("orphans-repair", map[string]string{"apply": "true"}, f.Verbose,
		func(ctx context.Context, job *workflow.Job, w *govwrite.Writer) error {
			conn := w.Conn()
			actor, err := resolveActor(ctx, conn.Users, f.Actor)
			if err != nil {
				return err
			}
			if err := job.SetStatus("loading", ""); err != nil {
				return err
			}
			repos := integrity.Repos{Claims: conn.Claims, Events: conn.Events, Journal: conn.Journal}
			rep, err := integrity.Inventory(ctx, repos)
			if err != nil {
				return NewSystemError(err, "evidence inventory")
			}
			plan, err := integrity.PlanRepair(ctx, repos, rep)
			if err != nil {
				return NewSystemError(err, "plan evidence repair")
			}
			// A repair that failed after recording a link left a belief the
			// plan no longer proposes (it may already be linked) with stale
			// trust; send those again so this run completes them.
			pending, err := integrity.PendingRescores(ctx, repos)
			if err != nil {
				return NewSystemError(err, "read unfinished repairs")
			}
			request := append(append([]integrity.Proposal(nil), plan.Proposals...), pending...)
			res := govwrite.EvidenceRepairResult{}
			if len(request) > 0 {
				if err := job.SetStatus("saving", ""); err != nil {
					return err
				}
				res, err = w.RepairEvidence(ctx, request, domain.ChangeNote{
					Reason: "orphans repair: original source verified", ChangedBy: actor,
				})
				if err != nil {
					return NewSystemError(err, "repair evidence")
				}
			}
			if f.JSON {
				return printJSON(struct {
					Plan   integrity.RepairPlan          `json:"plan"`
					Result govwrite.EvidenceRepairResult `json:"result"`
				}{plan, res})
			}
			printRepairPlan(plan)
			fmt.Printf("\nlinked %d, rescored %d from earlier repairs, skipped %d (each link journaled as %s)\n",
				len(res.Linked), len(res.Rescored), len(res.Skipped), integrity.JournalKindEvidenceRepair)
			for _, s := range res.Skipped {
				fmt.Printf("  skipped %s: %s\n", s.ClaimID, strings.TrimSpace(s.Reason))
			}
			return nil
		})
}

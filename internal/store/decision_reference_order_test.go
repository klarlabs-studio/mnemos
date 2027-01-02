package store_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// "Oldest first" holds also where the clock does not move between two
// references, as a coarse one does not, and where a time has no fraction.
func TestDecisionReferences_OldestFirstWithAStillClock(t *testing.T) {
	ctx := context.Background()
	still := time.Date(2027, 1, 2, 10, 0, 5, 0, time.UTC)
	defer clock.Install(func() time.Time { return still })()
	ref := func(n string) domain.Reference { return domain.Reference{Kind: domain.ReferenceTask, Ref: "o/r#" + n} }
	for _, b := range openBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			seedDecisions(t, b.conn, "dc-1")
			// Against the alphabet, within one call and over two.
			for _, refs := range [][]domain.Reference{{ref("9"), ref("8")}, {ref("7")}, {ref("6")}} {
				if err := b.conn.DecisionRefs.Add(ctx, "dc-1", refs, domain.ReferenceGiven, domain.WrittenBy{}); err != nil {
					t.Fatal(err)
				}
			}
			listed, err := b.conn.DecisionRefs.List(ctx, []string{"dc-1"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range listed["dc-1"] {
				got = append(got, r.Ref)
			}
			if want := []string{"o/r#9", "o/r#8", "o/r#7", "o/r#6"}; !reflect.DeepEqual(got, want) {
				t.Errorf("listed %v, want %v", got, want)
			}
		})
	}
}

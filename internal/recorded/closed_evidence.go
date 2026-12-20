package recorded

import (
	"context"
	"fmt"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
)

// closedEvidenceBatch bounds the ids in one ListClosedEvidenceByClaimIDs call.
const closedEvidenceBatch = 500

// ClosedEvidenceByClaim returns the closed evidence links of claimIDs, keyed
// by claim. Closed rows are read only in this package (ADR 0036 §8); callers
// outside it, such as the evidence-integrity inventory (#610), which needs to
// know that every link of a belief was closed rather than never recorded, ask
// here instead of calling the closed lister themselves.
func ClosedEvidenceByClaim(ctx context.Context, claims ports.ClaimRepository, claimIDs []string) (map[string][]domain.ClosedEvidence, error) {
	out := map[string][]domain.ClosedEvidence{}
	for start := 0; start < len(claimIDs); start += closedEvidenceBatch {
		got, err := claims.ListClosedEvidenceByClaimIDs(ctx, claimIDs[start:min(len(claimIDs), start+closedEvidenceBatch)])
		if err != nil {
			return nil, fmt.Errorf("list closed evidence: %w", err)
		}
		for _, c := range got {
			out[c.ClaimID] = append(out[c.ClaimID], c)
		}
	}
	return out, nil
}

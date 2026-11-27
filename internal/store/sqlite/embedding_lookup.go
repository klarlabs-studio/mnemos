package sqlite

import (
	"context"
	"fmt"
	"sort"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/ports"
	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlcgen"
)

var _ ports.EmbeddingLookup = EmbeddingRepository{}

// embeddingLookupBatch bounds the ids bound into one IN list, well under
// SQLite's variable limit.
const embeddingLookupBatch = 500

// ListByEntityIDs reads the vectors of the given entities only, through the
// (entity_id, entity_type) primary key, instead of the whole entity type.
//
// Rows are returned ordered by (created_at, rowid): the order
// ListEmbeddingsByEntityType's index scan on (entity_type, created_at)
// produces, ties included, so a candidate search ranks equal similarities
// exactly as the full scan did.
func (r EmbeddingRepository) ListByEntityIDs(ctx context.Context, entityType string, entityIDs []string) ([]domain.EmbeddingRecord, error) {
	rows, err := r.rawByEntityIDs(ctx, entityType, entityIDs)
	if err != nil {
		return nil, err
	}
	out := make([]domain.EmbeddingRecord, 0, len(rows))
	for _, row := range rows {
		rec, err := mapSQLEmbedding(row)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// rawByEntityIDs returns the undecoded rows, in full-scan order, so the vector
// search can skip an undecodable row exactly as its full scan does.
func (r EmbeddingRepository) rawByEntityIDs(ctx context.Context, entityType string, entityIDs []string) ([]sqlcgen.Embedding, error) {
	ids := uniqueStrings(entityIDs)
	if len(ids) == 0 {
		return nil, nil
	}
	type keyed struct {
		rowid int64
		row   sqlcgen.Embedding
	}
	rows := make([]keyed, 0, len(ids))
	for start := 0; start < len(ids); start += embeddingLookupBatch {
		chunk := ids[start:min(start+embeddingLookupBatch, len(ids))]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, entityType)
		for _, id := range chunk {
			args = append(args, id)
		}
		rs, err := r.db.QueryContext(ctx,
			`SELECT rowid, entity_id, entity_type, vector, model, dimensions, created_at, created_by
			 FROM embeddings
			 WHERE entity_type = ? AND entity_id IN (`+placeholders(len(chunk))+`)`,
			args...)
		if err != nil {
			return nil, fmt.Errorf("list embeddings by id: %w", err)
		}
		for rs.Next() {
			var k keyed
			if err := rs.Scan(&k.rowid, &k.row.EntityID, &k.row.EntityType, &k.row.Vector,
				&k.row.Model, &k.row.Dimensions, &k.row.CreatedAt, &k.row.CreatedBy); err != nil {
				closeRows(rs)
				return nil, fmt.Errorf("scan embedding row: %w", err)
			}
			rows = append(rows, k)
		}
		err = rs.Err()
		closeRows(rs)
		if err != nil {
			return nil, fmt.Errorf("iterate embedding rows: %w", err)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].row.CreatedAt != rows[j].row.CreatedAt {
			return rows[i].row.CreatedAt < rows[j].row.CreatedAt
		}
		return rows[i].rowid < rows[j].rowid
	})
	out := make([]sqlcgen.Embedding, len(rows))
	for i, k := range rows {
		out[i] = k.row
	}
	return out, nil
}

func uniqueStrings(xs []string) []string {
	seen := make(map[string]struct{}, len(xs))
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if _, ok := seen[x]; ok {
			continue
		}
		seen[x] = struct{}{}
		out = append(out, x)
	}
	return out
}

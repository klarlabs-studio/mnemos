package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/embedding"
	"go.klarlabs.de/mnemos/internal/ports"
)

// SearchClaimsByVector ranks entity_type='claim' embeddings by cosine
// similarity against queryVector. Scoring is performed in Go since the
// vector is stored as a raw LONGBLOB; behaviour mirrors the sqlite and
// postgres backends.
func (r EmbeddingRepository) SearchClaimsByVector(
	ctx context.Context,
	queryVector []float32,
	candidateClaimIDs map[string]struct{},
	model string,
	topK int,
	minSimilarity float64,
) ([]ports.ClaimSimilarityHit, error) {
	if len(queryVector) == 0 {
		return nil, nil
	}
	if candidateClaimIDs != nil && len(candidateClaimIDs) == 0 {
		return nil, nil
	}
	// The model filter confines the scan to the query embedder's model space
	// so vectors from a different model are never compared; an empty model
	// disables it (single unnamed space — backward compatible).
	//
	// A non-nil allowlist is pushed into the WHERE clause in chunks, so
	// scoring a few hundred candidates reads those rows only, not every claim
	// vector in the database (#584). Neither path has an ORDER BY, so equal
	// similarities come back in no promised order on either.
	const base = `SELECT entity_id, vector, model FROM embeddings WHERE entity_type = ? AND (? = '' OR model = ?)`
	hits := make([]ports.ClaimSimilarityHit, 0)
	scan := func(q string, args ...any) error {
		rows, err := r.db.QueryContext(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("list claim embeddings: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				entityID string
				blob     []byte
				rowModel string
			)
			if err := rows.Scan(&entityID, &blob, &rowModel); err != nil {
				return fmt.Errorf("scan claim embedding: %w", err)
			}
			vec, err := embedding.DecodeVector(blob)
			if err != nil {
				continue
			}
			sim, err := embedding.CosineSimilarity(queryVector, vec)
			if err != nil {
				continue
			}
			score := float64(sim)
			if score < minSimilarity {
				continue
			}
			hits = append(hits, ports.ClaimSimilarityHit{
				ClaimID:    entityID,
				Similarity: score,
				Model:      rowModel,
			})
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate claim embeddings: %w", err)
		}
		return nil
	}
	if candidateClaimIDs == nil {
		if err := scan(base, "claim", model, model); err != nil {
			return nil, err
		}
	} else {
		ids := make([]string, 0, len(candidateClaimIDs))
		for id := range candidateClaimIDs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for start := 0; start < len(ids); start += embeddingLookupBatch {
			in, args := inPlaceholders(ids[start:min(start+embeddingLookupBatch, len(ids))])
			args = append([]any{"claim", model, model}, args...)
			//nolint:gosec // G202: placeholders are generated ? tokens, not user input
			if err := scan(base+` AND entity_id IN (`+in+`)`, args...); err != nil {
				return nil, err
			}
		}
	}
	ports.SortClaimHitsDesc(hits)
	if topK > 0 && len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, nil
}

// EmbeddingRepository persists vector embeddings as LONGBLOB using
// the same little-endian float32 encoding as SQLite/Postgres so
// federation push/pull stays byte-compatible across backends.
type EmbeddingRepository struct {
	db *sql.DB
}

// Upsert stores or replaces an embedding for (entityID, entityType).
func (r EmbeddingRepository) Upsert(ctx context.Context, entityID, entityType string, vector []float32, model, createdBy string) error {
	blob := embedding.EncodeVector(vector)
	_, err := r.db.ExecContext(ctx, `
INSERT INTO embeddings (entity_id, entity_type, vector, model, dimensions, created_at, created_by)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
  vector = VALUES(vector),
  model = VALUES(model),
  dimensions = VALUES(dimensions),
  created_at = VALUES(created_at)`,
		entityID, entityType, blob, model, len(vector),
		clock.Now().UTC(), actorOr(createdBy),
	)
	if err != nil {
		return fmt.Errorf("upsert embedding: %w", err)
	}
	return nil
}

// Delete removes the embedding for (entityID, entityType). Idempotent.
func (r EmbeddingRepository) Delete(ctx context.Context, entityID, entityType string) error {
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM embeddings WHERE entity_id = ? AND entity_type = ?`,
		entityID, entityType,
	); err != nil {
		return fmt.Errorf("delete embedding (%s, %s): %w", entityID, entityType, err)
	}
	return nil
}

// ListByEntityType returns every embedding whose type matches.
func (r EmbeddingRepository) ListByEntityType(ctx context.Context, entityType string) ([]domain.EmbeddingRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT entity_id, entity_type, vector, model, dimensions, created_at, created_by
FROM embeddings WHERE entity_type = ?`, entityType)
	if err != nil {
		return nil, fmt.Errorf("list embeddings by type: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectEmbeddingRows(rows)
}

// CountAll returns the total number of embedding rows stored.
func (r EmbeddingRepository) CountAll(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM embeddings`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count embeddings: %w", err)
	}
	return n, nil
}

// DeleteAll wipes the embeddings table.
func (r EmbeddingRepository) DeleteAll(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM embeddings`); err != nil {
		return fmt.Errorf("delete all embeddings: %w", err)
	}
	return nil
}

// ListAll returns every embedding row ordered by created_at ascending.
func (r EmbeddingRepository) ListAll(ctx context.Context) ([]domain.EmbeddingRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT entity_id, entity_type, vector, model, dimensions, created_at, created_by
FROM embeddings ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("list all embeddings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectEmbeddingRows(rows)
}

func collectEmbeddingRows(rows *sql.Rows) ([]domain.EmbeddingRecord, error) {
	out := make([]domain.EmbeddingRecord, 0)
	for rows.Next() {
		var rec domain.EmbeddingRecord
		var vec []byte
		var dims int64
		if err := rows.Scan(&rec.EntityID, &rec.EntityType, &vec, &rec.Model, &dims, &rec.CreatedAt, &rec.CreatedBy); err != nil {
			return nil, fmt.Errorf("scan embedding row: %w", err)
		}
		v, err := embedding.DecodeVector(vec)
		if err != nil {
			return nil, fmt.Errorf("decode embedding: %w", err)
		}
		rec.Vector = v
		rec.Dimensions = int(dims)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// embeddingLookupBatch bounds the ids bound into one IN list.
const embeddingLookupBatch = 500

var _ ports.EmbeddingLookup = EmbeddingRepository{}

// ListByEntityIDs reads the vectors of the given entities only, instead of
// the whole entity type (#584). Ordered by created_at; ids without a stored
// vector are absent.
func (r EmbeddingRepository) ListByEntityIDs(ctx context.Context, entityType string, entityIDs []string) ([]domain.EmbeddingRecord, error) {
	ids := make([]string, 0, len(entityIDs))
	seen := make(map[string]struct{}, len(entityIDs))
	for _, id := range entityIDs {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	out := make([]domain.EmbeddingRecord, 0, len(ids))
	for start := 0; start < len(ids); start += embeddingLookupBatch {
		in, args := inPlaceholders(ids[start:min(start+embeddingLookupBatch, len(ids))])
		args = append([]any{entityType}, args...)
		//nolint:gosec // G202: placeholders are generated ? tokens, not user input
		rows, err := r.db.QueryContext(ctx, `
SELECT entity_id, entity_type, vector, model, dimensions, created_at, created_by
FROM embeddings WHERE entity_type = ? AND entity_id IN (`+in+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("list embeddings by id: %w", err)
		}
		recs, err := collectEmbeddingRows(rows)
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

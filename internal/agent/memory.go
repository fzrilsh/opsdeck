package agent

import (
	"context"
	"encoding/binary"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"opsdeck/internal/db"
)

const rrfK = 60.0

func EncodeVector(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

func DecodeVector(raw []byte) []float32 {
	if len(raw)%4 != 0 || len(raw) == 0 {
		return nil
	}
	n := len(raw) / 4
	vec := make([]float32, n)
	for i := 0; i < n; i++ {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return vec
}

func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func sanitizeFTSQuery(raw string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
	if len(tokens) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(tokens))
	seen := make(map[string]struct{}, len(tokens))
	for _, t := range tokens {
		t = strings.TrimSpace(t)
		if len(t) < 2 {
			continue
		}
		low := strings.ToLower(t)
		if _, exists := seen[low]; exists {
			continue
		}
		seen[low] = struct{}{}
		quoted = append(quoted, `"`+strings.ReplaceAll(t, `"`, ``)+`"`)
		if len(quoted) >= 12 {
			break
		}
	}
	if len(quoted) == 0 {
		return ""
	}
	return strings.Join(quoted, " OR ")
}

func sanitizePGTSQuery(raw string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(tokens) == 0 {
		return ""
	}
	terms := make([]string, 0, len(tokens))
	seen := make(map[string]struct{}, len(tokens))
	for _, t := range tokens {
		t = strings.TrimSpace(t)
		if len(t) < 2 {
			continue
		}
		low := strings.ToLower(t)
		if _, exists := seen[low]; exists {
			continue
		}
		seen[low] = struct{}{}
		terms = append(terms, low)
		if len(terms) >= 12 {
			break
		}
	}
	if len(terms) == 0 {
		return ""
	}
	return strings.Join(terms, " | ")
}

type MemoryManager struct {
	store *Store
	pool  *ProviderPool
}

func NewMemoryManager(store *Store, pool *ProviderPool) *MemoryManager {
	return &MemoryManager{store: store, pool: pool}
}

func (m *MemoryManager) Save(ctx context.Context, category, title, content, source string) (MemoryRecord, error) {
	rec, err := m.store.InsertMemory(category, title, content, source)
	if err != nil {
		return MemoryRecord{}, err
	}
	if m.pool != nil {
		text := content
		if title != "" {
			text = title + "\n" + content
		}
		if vec, model, err := m.pool.Embed(ctx, text); err == nil && len(vec) > 0 {
			if err := m.store.UpsertMemoryVector(rec.ID, len(vec), model, EncodeVector(vec)); err == nil {
				rec.HasVector = true
			}
		}
	}
	return rec, nil
}

func (m *MemoryManager) Search(ctx context.Context, query string, limit int) ([]MemoryRecord, error) {
	if limit <= 0 || limit > 10 {
		limit = 3
	}
	if m.store.pg != nil {
		return m.searchPostgres(ctx, query, limit)
	}
	return m.searchSQLite(ctx, query, limit)
}

func (m *MemoryManager) searchPostgres(ctx context.Context, query string, limit int) ([]MemoryRecord, error) {
	recordsByID := make(map[int64]MemoryRecord)
	rrfScores := make(map[int64]float64)

	// 1. Native Postgres tsvector Top-10
	if tsQuery := sanitizePGTSQuery(query); tsQuery != "" {
		rows, err := m.store.pg.Pool().Query(
			ctx,
			`SELECT id, category, title, content, source, created_at, (embedding IS NOT NULL)
			 FROM memories
			 WHERE search_tsv @@ to_tsquery('simple', $1)
			 ORDER BY ts_rank_cd(search_tsv, to_tsquery('simple', $1)) DESC, id DESC
			 LIMIT 10`,
			tsQuery,
		)
		if err == nil {
			rank := 1
			for rows.Next() {
				var r MemoryRecord
				var createdAt time.Time
				if scanErr := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &createdAt, &r.HasVector); scanErr == nil {
					r.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
					recordsByID[r.ID] = r
					rrfScores[r.ID] += 1.0 / (rrfK + float64(rank))
					rank++
				}
			}
			rows.Close()
		}
	}

	// 2. Native pgvector cosine similarity Top-10
	if m.pool != nil && strings.TrimSpace(query) != "" {
		if qVec, _, err := m.pool.Embed(ctx, query); err == nil && len(qVec) > 0 {
			vecLit := db.FormatVectorLiteral(qVec)
			rows, qErr := m.store.pg.Pool().Query(
				ctx,
				`SELECT id, category, title, content, source, created_at
				 FROM memories
				 WHERE embedding IS NOT NULL AND embedding_dim = $2
				   AND (1 - (embedding <=> $1::vector)) >= 0.35
				 ORDER BY embedding <=> $1::vector ASC, id DESC
				 LIMIT 10`,
				vecLit, len(qVec),
			)
			if qErr == nil {
				rank := 1
				for rows.Next() {
					var r MemoryRecord
					var createdAt time.Time
					if scanErr := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &createdAt); scanErr == nil {
						r.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
						r.HasVector = true
						recordsByID[r.ID] = r
						rrfScores[r.ID] += 1.0 / (rrfK + float64(rank))
						rank++
					}
				}
				rows.Close()
			}
		}
	}

	return rankMemoryRRF(recordsByID, rrfScores, limit), nil
}

func (m *MemoryManager) searchSQLite(ctx context.Context, query string, limit int) ([]MemoryRecord, error) {
	recordsByID := make(map[int64]MemoryRecord)
	rrfScores := make(map[int64]float64)

	// 1. FTS5 BM25 Top-10
	if ftsQuery := sanitizeFTSQuery(query); ftsQuery != "" {
		rows, err := m.store.db.sqlite.QueryContext(
			ctx,
			`SELECT m.id, m.category, m.title, m.content, m.source, m.created_at
			 FROM memories_fts f
			 JOIN memories m ON m.id = f.rowid
			 WHERE memories_fts MATCH ?
			 ORDER BY bm25(memories_fts) ASC
			 LIMIT 10`,
			ftsQuery,
		)
		if err == nil {
			rank := 1
			for rows.Next() {
				var r MemoryRecord
				if scanErr := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &r.CreatedAt); scanErr == nil {
					recordsByID[r.ID] = r
					rrfScores[r.ID] += 1.0 / (rrfK + float64(rank))
					rank++
				}
			}
			_ = rows.Close()
		}
	}

	// 2. Vector exact cosine Top-10 (when embedding tier has a working key)
	if m.pool != nil && strings.TrimSpace(query) != "" {
		if qVec, _, err := m.pool.Embed(ctx, query); err == nil && len(qVec) > 0 {
			type vecCandidate struct {
				rec MemoryRecord
				sim float64
			}
			rows, qErr := m.store.db.sqlite.QueryContext(
				ctx,
				`SELECT m.id, m.category, m.title, m.content, m.source, m.created_at, v.vec
				 FROM memories_vec v
				 JOIN memories m ON m.id = v.memory_id`,
			)
			if qErr == nil {
				cands := make([]vecCandidate, 0)
				for rows.Next() {
					var r MemoryRecord
					var blob []byte
					if scanErr := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &r.CreatedAt, &blob); scanErr == nil {
						vec := DecodeVector(blob)
						sim := CosineSimilarity(qVec, vec)
						if sim >= 0.35 {
							r.HasVector = true
							cands = append(cands, vecCandidate{rec: r, sim: sim})
						}
					}
				}
				_ = rows.Close()
				sort.Slice(cands, func(i, j int) bool {
					return cands[i].sim > cands[j].sim
				})
				if len(cands) > 10 {
					cands = cands[:10]
				}
				for idx, c := range cands {
					recordsByID[c.rec.ID] = c.rec
					rrfScores[c.rec.ID] += 1.0 / (rrfK + float64(idx+1))
				}
			}
		}
	}

	return rankMemoryRRF(recordsByID, rrfScores, limit), nil
}

func rankMemoryRRF(recordsByID map[int64]MemoryRecord, rrfScores map[int64]float64, limit int) []MemoryRecord {
	if len(rrfScores) == 0 {
		return []MemoryRecord{}
	}
	results := make([]MemoryRecord, 0, len(rrfScores))
	for id, score := range rrfScores {
		r := recordsByID[id]
		r.Score = score
		results = append(results, r)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			return results[i].ID > results[j].ID
		}
		return results[i].Score > results[j].Score
	})
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

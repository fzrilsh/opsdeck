package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"opsdeck/internal/db"
)

type NormPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type NormBounds struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type SemanticLocator struct {
	AppBundleID  string     `json:"appBundleId,omitempty"`
	Role         string     `json:"role,omitempty"`
	Subrole      string     `json:"subrole,omitempty"`
	Identifier   string     `json:"identifier,omitempty"`
	Label        string     `json:"label,omitempty"`
	Placeholder  string     `json:"placeholder,omitempty"`
	TextContains string     `json:"textContains,omitempty"`
	ZoneHint     *NormPoint `json:"zoneHint,omitempty"`
}

type DesktopFlowStep struct {
	Action       string           `json:"action"`
	App          string           `json:"app,omitempty"`
	URL          string           `json:"url,omitempty"`
	Locator      *SemanticLocator `json:"locator,omitempty"`
	TextTemplate string           `json:"textTemplate,omitempty"`
	Chord        []string         `json:"chord,omitempty"`
	Direction    string           `json:"direction,omitempty"`
	Amount       int              `json:"amount,omitempty"`
	Delta        int              `json:"delta,omitempty"`
	ClearFirst   bool             `json:"clearFirst,omitempty"`
	Risky        bool             `json:"risky"`
	WaitMs       int              `json:"waitMs,omitempty"`
	Note         string           `json:"note,omitempty"`
}

type DesktopFlow struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	AppName      string            `json:"appName"`
	AppBundleID  string            `json:"appBundleId"`
	OS           string            `json:"os,omitempty"`
	Params       []string          `json:"params"`
	StepCount    int               `json:"stepCount"`
	Steps        []DesktopFlowStep `json:"steps,omitempty"`
	SuccessCount int               `json:"successCount"`
	FailCount    int               `json:"failCount"`
	LastUsedAt   string            `json:"lastUsedAt,omitempty"`
	CreatedAt    string            `json:"createdAt"`
	UpdatedAt    string            `json:"updatedAt"`
	HasVector    bool              `json:"hasVector,omitempty"`
	Score        float64           `json:"score,omitempty"`
}

func normalizeFlowOS(osName string) string {
	cleaned := strings.ToLower(strings.TrimSpace(osName))
	if cleaned == "" {
		return "darwin"
	}
	return cleaned
}

func (s *Store) UpsertDesktopFlow(flow DesktopFlow, embeddingBlob []byte) (DesktopFlow, error) {
	flow.Name = strings.TrimSpace(flow.Name)
	if flow.Name == "" {
		return DesktopFlow{}, errors.New("flow name is required")
	}
	if len(flow.Steps) == 0 {
		return DesktopFlow{}, errors.New("flow steps cannot be empty")
	}
	flow.OS = normalizeFlowOS(flow.OS)
	if flow.Params == nil {
		flow.Params = []string{}
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	if flow.ID == "" {
		flow.ID = NewID("flow")
	}
	if flow.CreatedAt == "" {
		flow.CreatedAt = now
	}
	flow.UpdatedAt = now
	flow.StepCount = len(flow.Steps)

	paramsJSON, err := json.Marshal(flow.Params)
	if err != nil {
		return DesktopFlow{}, err
	}
	stepsJSON, err := json.Marshal(flow.Steps)
	if err != nil {
		return DesktopFlow{}, err
	}
	flow.HasVector = len(embeddingBlob) > 0

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		vec := DecodeVector(embeddingBlob)
		var vecLit *string
		dim := 0
		if len(vec) > 0 {
			lit := db.FormatVectorLiteral(vec)
			vecLit = &lit
			dim = len(vec)
		}
		_, err = s.pg.Pool().Exec(
			ctx,
			`INSERT INTO desktop_flows (
				id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
				embedding, embedding_dim, success_count, fail_count, last_used_at, created_at, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9::vector, $10, $11, $12, $13, $14, $15)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				description = excluded.description,
				app_name = excluded.app_name,
				app_bundle_id = excluded.app_bundle_id,
				os = excluded.os,
				params_json = excluded.params_json,
				steps_json = excluded.steps_json,
				embedding = COALESCE(excluded.embedding, desktop_flows.embedding),
				embedding_dim = CASE WHEN excluded.embedding_dim > 0 THEN excluded.embedding_dim ELSE desktop_flows.embedding_dim END,
				success_count = excluded.success_count,
				fail_count = excluded.fail_count,
				last_used_at = excluded.last_used_at,
				updated_at = excluded.updated_at`,
			flow.ID, flow.Name, strings.TrimSpace(flow.Description), strings.TrimSpace(flow.AppName),
			strings.TrimSpace(flow.AppBundleID), flow.OS, string(paramsJSON), string(stepsJSON),
			vecLit, dim, flow.SuccessCount, flow.FailCount, parseOptionalTimeISO(flow.LastUsedAt),
			parseTimeISO(flow.CreatedAt), nowTime,
		)
		if err != nil {
			return DesktopFlow{}, err
		}
		return flow, nil
	}

	_, err = s.db.sqlite.Exec(
		`INSERT INTO desktop_flows (
			id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
			embedding_blob, success_count, fail_count, last_used_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			app_name = excluded.app_name,
			app_bundle_id = excluded.app_bundle_id,
			os = excluded.os,
			params_json = excluded.params_json,
			steps_json = excluded.steps_json,
			embedding_blob = CASE WHEN length(excluded.embedding_blob) > 0 THEN excluded.embedding_blob ELSE desktop_flows.embedding_blob END,
			success_count = excluded.success_count,
			fail_count = excluded.fail_count,
			last_used_at = excluded.last_used_at,
			updated_at = excluded.updated_at`,
		flow.ID, flow.Name, strings.TrimSpace(flow.Description), strings.TrimSpace(flow.AppName),
		strings.TrimSpace(flow.AppBundleID), flow.OS, string(paramsJSON), string(stepsJSON),
		embeddingBlob, flow.SuccessCount, flow.FailCount, flow.LastUsedAt, flow.CreatedAt, flow.UpdatedAt,
	)
	if err != nil {
		return DesktopFlow{}, err
	}
	return flow, nil
}

func decodeDesktopFlowJSON(f *DesktopFlow, paramsRaw, stepsRaw []byte) {
	f.OS = normalizeFlowOS(f.OS)
	f.Params = []string{}
	if len(paramsRaw) > 0 {
		_ = json.Unmarshal(paramsRaw, &f.Params)
		if f.Params == nil {
			f.Params = []string{}
		}
	}
	f.Steps = []DesktopFlowStep{}
	if len(stepsRaw) > 0 {
		_ = json.Unmarshal(stepsRaw, &f.Steps)
		if f.Steps == nil {
			f.Steps = []DesktopFlowStep{}
		}
	}
	f.StepCount = len(f.Steps)
}

func scanPGDesktopFlowRow(scanner interface{ Scan(dest ...any) error }) (DesktopFlow, error) {
	var f DesktopFlow
	var paramsRaw, stepsRaw []byte
	var lastUsedAt *time.Time
	var createdAt, updatedAt time.Time
	err := scanner.Scan(
		&f.ID, &f.Name, &f.Description, &f.AppName, &f.AppBundleID, &f.OS,
		&paramsRaw, &stepsRaw, &f.HasVector, &f.SuccessCount, &f.FailCount,
		&lastUsedAt, &createdAt, &updatedAt,
	)
	if err != nil {
		return DesktopFlow{}, err
	}
	f.LastUsedAt = formatOptionalTimeISO(lastUsedAt)
	f.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	f.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
	decodeDesktopFlowJSON(&f, paramsRaw, stepsRaw)
	return f, nil
}

func scanDesktopFlowRow(scanner interface{ Scan(dest ...any) error }, includeBlob bool) (DesktopFlow, []byte, error) {
	var f DesktopFlow
	var paramsJSON, stepsJSON string
	var blob []byte
	var err error
	if includeBlob {
		err = scanner.Scan(
			&f.ID, &f.Name, &f.Description, &f.AppName, &f.AppBundleID, &f.OS,
			&paramsJSON, &stepsJSON, &blob, &f.SuccessCount, &f.FailCount,
			&f.LastUsedAt, &f.CreatedAt, &f.UpdatedAt,
		)
	} else {
		var hasVec int
		err = scanner.Scan(
			&f.ID, &f.Name, &f.Description, &f.AppName, &f.AppBundleID, &f.OS,
			&paramsJSON, &stepsJSON, &hasVec, &f.SuccessCount, &f.FailCount,
			&f.LastUsedAt, &f.CreatedAt, &f.UpdatedAt,
		)
		f.HasVector = hasVec != 0
	}
	if err != nil {
		return DesktopFlow{}, nil, err
	}
	decodeDesktopFlowJSON(&f, []byte(paramsJSON), []byte(stepsJSON))
	if includeBlob {
		f.HasVector = len(blob) > 0
	}
	return f, blob, nil
}

func (s *Store) GetDesktopFlow(id string) (DesktopFlow, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		row := s.pg.Pool().QueryRow(
			ctx,
			`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
			        (embedding IS NOT NULL), success_count, fail_count, last_used_at, created_at, updated_at
			 FROM desktop_flows WHERE id = $1`,
			id,
		)
		f, err := scanPGDesktopFlowRow(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return DesktopFlow{}, sql.ErrNoRows
		}
		return f, err
	}

	row := s.db.sqlite.QueryRow(
		`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
		        CASE WHEN embedding_blob IS NOT NULL AND length(embedding_blob) > 0 THEN 1 ELSE 0 END,
		        success_count, fail_count, last_used_at, created_at, updated_at
		 FROM desktop_flows WHERE id = ?`,
		id,
	)
	f, _, err := scanDesktopFlowRow(row, false)
	return f, err
}

func (s *Store) ListDesktopFlows(limit int) ([]DesktopFlow, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
			        (embedding IS NOT NULL), success_count, fail_count, last_used_at, created_at, updated_at
			 FROM desktop_flows
			 ORDER BY updated_at DESC, success_count DESC LIMIT $1`,
			limit,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]DesktopFlow, 0)
		for rows.Next() {
			f, err := scanPGDesktopFlowRow(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, f)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
		        CASE WHEN embedding_blob IS NOT NULL AND length(embedding_blob) > 0 THEN 1 ELSE 0 END,
		        success_count, fail_count, last_used_at, created_at, updated_at
		 FROM desktop_flows
		 ORDER BY updated_at DESC, success_count DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]DesktopFlow, 0)
	for rows.Next() {
		f, _, err := scanDesktopFlowRow(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) DeleteDesktopFlow(id string) error {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		tag, err := s.pg.Pool().Exec(ctx, `DELETE FROM desktop_flows WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return sql.ErrNoRows
		}
		return nil
	}

	res, err := s.db.sqlite.Exec(`DELETE FROM desktop_flows WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) IncrementDesktopFlowOutcome(id string, succeeded bool) error {
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		if succeeded {
			_, err := s.pg.Pool().Exec(
				ctx,
				`UPDATE desktop_flows SET success_count = success_count + 1, last_used_at = $1, updated_at = $2 WHERE id = $3`,
				nowTime, nowTime, id,
			)
			return err
		}
		_, err := s.pg.Pool().Exec(
			ctx,
			`UPDATE desktop_flows SET fail_count = fail_count + 1, last_used_at = $1, updated_at = $2 WHERE id = $3`,
			nowTime, nowTime, id,
		)
		return err
	}

	if succeeded {
		_, err := s.db.sqlite.Exec(
			`UPDATE desktop_flows SET success_count = success_count + 1, last_used_at = ?, updated_at = ? WHERE id = ?`,
			now, now, id,
		)
		return err
	}
	_, err := s.db.sqlite.Exec(
		`UPDATE desktop_flows SET fail_count = fail_count + 1, last_used_at = ?, updated_at = ? WHERE id = ?`,
		now, now, id,
	)
	return err
}

func (s *Store) UpdateDesktopFlowSteps(id string, steps []DesktopFlowStep, params []string, embeddingBlob []byte) error {
	if len(steps) == 0 {
		return errors.New("flow steps cannot be empty")
	}
	if params == nil {
		params = []string{}
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return err
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		return err
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		vec := DecodeVector(embeddingBlob)
		var vecLit *string
		dim := 0
		if len(vec) > 0 {
			lit := db.FormatVectorLiteral(vec)
			vecLit = &lit
			dim = len(vec)
		}
		tag, err := s.pg.Pool().Exec(
			ctx,
			`UPDATE desktop_flows
			 SET params_json = $1::jsonb,
			     steps_json = $2::jsonb,
			     embedding = COALESCE($3::vector, embedding),
			     embedding_dim = CASE WHEN $4 > 0 THEN $4 ELSE embedding_dim END,
			     success_count = success_count + 1,
			     last_used_at = $5,
			     updated_at = $6
			 WHERE id = $7`,
			string(paramsJSON), string(stepsJSON), vecLit, dim, nowTime, nowTime, id,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return sql.ErrNoRows
		}
		return nil
	}

	res, err := s.db.sqlite.Exec(
		`UPDATE desktop_flows
		 SET params_json = ?, steps_json = ?,
		     embedding_blob = CASE WHEN length(?) > 0 THEN ? ELSE embedding_blob END,
		     success_count = success_count + 1,
		     last_used_at = ?,
		     updated_at = ?
		 WHERE id = ?`,
		string(paramsJSON), string(stepsJSON), embeddingBlob, embeddingBlob, now, now, id,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type FlowManager struct {
	store *Store
	pool  *ProviderPool
}

func NewFlowManager(store *Store, pool *ProviderPool) *FlowManager {
	return &FlowManager{store: store, pool: pool}
}

func (m *FlowManager) buildEmbedText(f DesktopFlow) string {
	parts := []string{f.Name}
	if f.AppName != "" {
		parts = append(parts, f.AppName)
	}
	if f.Description != "" {
		parts = append(parts, f.Description)
	}
	if len(f.Params) > 0 {
		parts = append(parts, "params: "+strings.Join(f.Params, ", "))
	}
	return strings.Join(parts, "\n")
}

func (m *FlowManager) Save(ctx context.Context, flow DesktopFlow) (DesktopFlow, error) {
	var blob []byte
	if m.pool != nil {
		if vec, _, err := m.pool.Embed(ctx, m.buildEmbedText(flow)); err == nil && len(vec) > 0 {
			blob = EncodeVector(vec)
		}
	}
	return m.store.UpsertDesktopFlow(flow, blob)
}

func (m *FlowManager) PatchHealedFlow(ctx context.Context, flowID string, healedSteps []DesktopFlowStep, params []string) (DesktopFlow, error) {
	existing, err := m.store.GetDesktopFlow(flowID)
	if err != nil {
		return DesktopFlow{}, err
	}
	existing.Steps = healedSteps
	if len(params) > 0 {
		existing.Params = params
	} else {
		existing.Params = extractTemplateParams(healedSteps)
	}
	var blob []byte
	if m.pool != nil {
		if vec, _, err := m.pool.Embed(ctx, m.buildEmbedText(existing)); err == nil && len(vec) > 0 {
			blob = EncodeVector(vec)
		}
	}
	if err := m.store.UpdateDesktopFlowSteps(flowID, existing.Steps, existing.Params, blob); err != nil {
		return DesktopFlow{}, err
	}
	return m.store.GetDesktopFlow(flowID)
}

func (m *FlowManager) Search(ctx context.Context, query string, limit int) ([]DesktopFlow, error) {
	if limit <= 0 || limit > 20 {
		limit = 3
	}
	if m.store.pg != nil {
		return m.searchPostgres(ctx, query, limit)
	}
	return m.searchSQLite(ctx, query, limit)
}

func (m *FlowManager) searchPostgres(ctx context.Context, query string, limit int) ([]DesktopFlow, error) {
	flowsByID := make(map[string]DesktopFlow)
	rrfScores := make(map[string]float64)

	// 1. Native Postgres tsvector Top-10
	if tsQuery := sanitizePGTSQuery(query); tsQuery != "" {
		rows, err := m.store.pg.Pool().Query(
			ctx,
			`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
			        (embedding IS NOT NULL), success_count, fail_count, last_used_at, created_at, updated_at
			 FROM desktop_flows
			 WHERE search_tsv @@ to_tsquery('simple', $1)
			 ORDER BY ts_rank_cd(search_tsv, to_tsquery('simple', $1)) DESC, updated_at DESC
			 LIMIT 10`,
			tsQuery,
		)
		if err == nil {
			rank := 1
			for rows.Next() {
				f, scanErr := scanPGDesktopFlowRow(rows)
				if scanErr == nil {
					flowsByID[f.ID] = f
					rrfScores[f.ID] += 1.0 / (rrfK + float64(rank))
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
				`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
				        TRUE, success_count, fail_count, last_used_at, created_at, updated_at
				 FROM desktop_flows
				 WHERE embedding IS NOT NULL AND embedding_dim = $2
				   AND (1 - (embedding <=> $1::vector)) >= 0.35
				 ORDER BY embedding <=> $1::vector ASC, updated_at DESC
				 LIMIT 10`,
				vecLit, len(qVec),
			)
			if qErr == nil {
				rank := 1
				for rows.Next() {
					f, scanErr := scanPGDesktopFlowRow(rows)
					if scanErr == nil {
						f.HasVector = true
						flowsByID[f.ID] = f
						rrfScores[f.ID] += 1.0 / (rrfK + float64(rank))
						rank++
					}
				}
				rows.Close()
			}
		}
	}

	return rankFlowsRRF(flowsByID, rrfScores, limit), nil
}

func (m *FlowManager) searchSQLite(ctx context.Context, query string, limit int) ([]DesktopFlow, error) {
	flowsByID := make(map[string]DesktopFlow)
	rrfScores := make(map[string]float64)

	// 1. FTS5 BM25 Top-10
	if ftsQuery := sanitizeFTSQuery(query); ftsQuery != "" {
		rows, err := m.store.db.sqlite.QueryContext(
			ctx,
			`SELECT d.id, d.name, d.description, d.app_name, d.app_bundle_id, d.os, d.params_json, d.steps_json,
			        CASE WHEN d.embedding_blob IS NOT NULL AND length(d.embedding_blob) > 0 THEN 1 ELSE 0 END,
			        d.success_count, d.fail_count, d.last_used_at, d.created_at, d.updated_at
			 FROM desktop_flows_fts f
			 JOIN desktop_flows d ON d.rowid = f.rowid
			 WHERE desktop_flows_fts MATCH ?
			 ORDER BY bm25(desktop_flows_fts) ASC
			 LIMIT 10`,
			ftsQuery,
		)
		if err == nil {
			rank := 1
			for rows.Next() {
				f, _, scanErr := scanDesktopFlowRow(rows, false)
				if scanErr == nil {
					flowsByID[f.ID] = f
					rrfScores[f.ID] += 1.0 / (rrfK + float64(rank))
					rank++
				}
			}
			_ = rows.Close()
		}
	}

	// 2. Vector exact cosine Top-10
	if m.pool != nil && strings.TrimSpace(query) != "" {
		if qVec, _, err := m.pool.Embed(ctx, query); err == nil && len(qVec) > 0 {
			type vecCandidate struct {
				flow DesktopFlow
				sim  float64
			}
			rows, qErr := m.store.db.sqlite.QueryContext(
				ctx,
				`SELECT id, name, description, app_name, app_bundle_id, os, params_json, steps_json,
				        embedding_blob, success_count, fail_count, last_used_at, created_at, updated_at
				 FROM desktop_flows
				 WHERE embedding_blob IS NOT NULL AND length(embedding_blob) > 0`,
			)
			if qErr == nil {
				cands := make([]vecCandidate, 0)
				for rows.Next() {
					f, blob, scanErr := scanDesktopFlowRow(rows, true)
					if scanErr == nil {
						sim := CosineSimilarity(qVec, DecodeVector(blob))
						if sim >= 0.35 {
							f.HasVector = true
							cands = append(cands, vecCandidate{flow: f, sim: sim})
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
					flowsByID[c.flow.ID] = c.flow
					rrfScores[c.flow.ID] += 1.0 / (rrfK + float64(idx+1))
				}
			}
		}
	}

	return rankFlowsRRF(flowsByID, rrfScores, limit), nil
}

func rankFlowsRRF(flowsByID map[string]DesktopFlow, rrfScores map[string]float64, limit int) []DesktopFlow {
	if len(rrfScores) == 0 {
		return []DesktopFlow{}
	}
	results := make([]DesktopFlow, 0, len(rrfScores))
	for id, score := range rrfScores {
		f := flowsByID[id]
		f.Score = score
		results = append(results, f)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			if results[i].SuccessCount == results[j].SuccessCount {
				return results[i].UpdatedAt > results[j].UpdatedAt
			}
			return results[i].SuccessCount > results[j].SuccessCount
		}
		return results[i].Score > results[j].Score
	})
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// desktopTraceStep records one successful desktop GUI action during a turn.
type desktopTraceStep struct {
	Step        DesktopFlowStep
	AppName     string
	AppBundleID string
	RawText     string
	RawLabel    string
}

var templateVarRe = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)

func extractTemplateParams(steps []DesktopFlowStep) []string {
	seen := make(map[string]bool)
	out := make([]string, 0)
	addMatches := func(s string) {
		for _, m := range templateVarRe.FindAllStringSubmatch(s, -1) {
			if len(m) > 1 && !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
	}
	for _, st := range steps {
		addMatches(st.App)
		addMatches(st.URL)
		addMatches(st.TextTemplate)
		if st.Locator != nil {
			addMatches(st.Locator.Label)
			addMatches(st.Locator.TextContains)
		}
	}
	return out
}

// DistillFlow converts a successful trace of >=2 desktop steps into a parameterized
// DesktopFlow and upserts it into SQLite. It uses deterministic parameterization first
// and optionally refines names/parameter placeholders with T1_UTILITY when available.
func (m *FlowManager) DistillAndSave(ctx context.Context, userPrompt string, trace []desktopTraceStep) (flow DesktopFlow, updated bool, err error) {
	if shouldRejectTraceForFlow(trace) {
		return DesktopFlow{}, false, nil
	}

	baseFlow := buildDeterministicFlow(userPrompt, trace)
	if m.pool != nil {
		if refined, ok := m.tryLLMParameterize(ctx, userPrompt, baseFlow); ok {
			baseFlow = refined
		}
	}

	// Check if a matching flow already exists for the same app and step sequence to update instead of duplicating.
	existingList, listErr := m.store.ListDesktopFlows(100)
	if listErr == nil {
		for _, ex := range existingList {
			if isEquivalentFlow(ex, baseFlow) {
				baseFlow.ID = ex.ID
				baseFlow.CreatedAt = ex.CreatedAt
				baseFlow.SuccessCount = ex.SuccessCount + 1
				baseFlow.FailCount = ex.FailCount
				baseFlow.LastUsedAt = nowISO()
				updated = true
				break
			}
		}
	}
	if !updated {
		baseFlow.SuccessCount = 1
		baseFlow.LastUsedAt = nowISO()
	}

	saved, err := m.Save(ctx, baseFlow)
	return saved, updated, err
}

func isEquivalentFlow(a, b DesktopFlow) bool {
	if !strings.EqualFold(strings.TrimSpace(a.AppName), strings.TrimSpace(b.AppName)) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(a.Name), strings.TrimSpace(b.Name)) {
		return true
	}
	if len(a.Steps) != len(b.Steps) {
		return false
	}
	for i := range a.Steps {
		if a.Steps[i].Action != b.Steps[i].Action {
			return false
		}
	}
	return true
}

func stripInvisibleFormatRunes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

var flowStopWords = map[string]bool{
	"kirim": true, "pesan": true, "chat": true, "bilang": true, "tulis": true, "ketik": true,
	"buka": true, "klik": true, "click": true, "cari": true, "search": true, "find": true,
	"tolong": true, "coba": true, "dong": true, "bro": true, "ya": true, "aja": true, "saja": true,
	"ke": true, "di": true, "dari": true, "yang": true, "ini": true, "itu": true, "nya": true,
	"dengan": true, "untuk": true, "buat": true, "isi": true, "teks": true, "text": true,
	"send": true, "message": true, "open": true, "type": true, "press": true, "enter": true,
	"submit": true, "delete": true, "hapus": true, "save": true, "simpan": true, "close": true,
	"tutup": true, "back": true, "next": true, "settings": true, "compose": true, "reply": true,
	"whatsapp": true, "telegram": true, "discord": true, "slack": true, "mail": true,
	"chrome": true, "brave": true, "safari": true, "finder": true, "notes": true,
	"the": true, "and": true, "for": true, "with": true, "that": true, "this": true, "from": true,
}

func extractPromptEntityTokens(userPrompt string, typedValues map[string]string, appName string) []string {
	cleaned := userPrompt
	// Remove already-captured typed text values (e.g. message body) so we only inspect target/entity words.
	for raw := range typedValues {
		if len(raw) >= 2 {
			cleaned = strings.ReplaceAll(cleaned, raw, " ")
		}
	}
	// Remove quoted substrings (typically message body or literal input).
	quotedRe := regexp.MustCompile(`["“”'][^"“”']{2,}["“”']`)
	cleaned = quotedRe.ReplaceAllString(cleaned, " ")

	appLower := strings.ToLower(stripInvisibleFormatRunes(appName))
	words := strings.FieldsFunc(cleaned, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
	seen := make(map[string]bool)
	out := make([]string, 0, len(words))
	for _, w := range words {
		lw := strings.ToLower(strings.TrimSpace(w))
		if len(lw) < 3 || flowStopWords[lw] || lw == appLower || seen[lw] {
			continue
		}
		seen[lw] = true
		out = append(out, lw)
	}
	return out
}

func labelMatchesPromptEntity(label string, tokens []string) bool {
	if label == "" || len(tokens) == 0 {
		return false
	}
	normLabel := strings.ToLower(stripInvisibleFormatRunes(label))
	if normLabel == "" {
		return false
	}
	labelWords := strings.FieldsFunc(normLabel, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
	for _, tok := range tokens {
		for _, lw := range labelWords {
			if lw == tok {
				return true
			}
		}
	}
	return false
}

func isLockScreenApp(appName, bundleID string) bool {
	combined := strings.ToLower(stripInvisibleFormatRunes(appName) + " " + strings.TrimSpace(bundleID))
	if strings.TrimSpace(combined) == "" {
		return false
	}
	for _, kw := range []string{"loginwindow", "com.apple.loginwindow", "screensaverengine", "lockapp", "logonui"} {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return false
}

func isSendLikeStep(st DesktopFlowStep) bool {
	act := strings.ToLower(strings.TrimSpace(st.Action))
	if act == "key" {
		for _, k := range st.Chord {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "return" || lk == "enter" || lk == "kp_enter" {
				return true
			}
		}
	}
	if (act == "click" || act == "double_click") && st.Locator != nil {
		if hit, verb := matchesRiskyVerb(st.Locator.Label, st.Locator.Placeholder, st.Locator.Identifier, st.Locator.TextContains); hit {
			switch strings.ToLower(verb) {
			case "send", "kirim", "submit", "reply":
				return true
			}
		}
	}
	return false
}

func isClearQueryClick(st DesktopFlowStep) bool {
	act := strings.ToLower(strings.TrimSpace(st.Action))
	if (act != "click" && act != "double_click") || st.Locator == nil {
		return false
	}
	combined := strings.ToLower(stripInvisibleFormatRunes(st.Locator.Label + " " + st.Locator.Identifier + " " + st.Locator.TextContains))
	for _, kw := range []string{"hapus kueri", "hapus pencarian", "clear search", "clear query", "clear text", "clear input"} {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return false
}

func shouldRejectTraceForFlow(trace []desktopTraceStep) bool {
	if len(trace) < 2 {
		return true
	}
	for i, item := range trace {
		if isLockScreenApp(item.AppName, item.AppBundleID) || isLockScreenApp(item.Step.App, "") {
			return true
		}
		if i > 0 && isClearQueryClick(item.Step) && strings.EqualFold(strings.TrimSpace(trace[i-1].Step.Action), "type") {
			return true
		}
	}
	return false
}

func formatFlowStepsCompact(steps []DesktopFlowStep) string {
	if len(steps) == 0 {
		return ""
	}
	limit := len(steps)
	truncated := false
	if limit > 6 {
		limit = 6
		truncated = true
	}
	parts := make([]string, 0, limit+1)
	for i := 0; i < limit; i++ {
		st := steps[i]
		act := strings.TrimSpace(st.Action)
		var arg string
		switch strings.ToLower(act) {
		case "open_app", "focus_window":
			arg = stripInvisibleFormatRunes(st.App)
		case "type":
			arg = truncateText(stripInvisibleFormatRunes(st.TextTemplate), 32)
		case "key":
			arg = strings.Join(st.Chord, "+")
		case "click", "double_click", "right_click":
			if st.Locator != nil {
				if st.Locator.TextContains != "" {
					arg = truncateText(stripInvisibleFormatRunes(st.Locator.TextContains), 32)
				} else if st.Locator.Label != "" {
					arg = truncateText(stripInvisibleFormatRunes(st.Locator.Label), 32)
				} else if st.Locator.Identifier != "" {
					arg = truncateText(stripInvisibleFormatRunes(st.Locator.Identifier), 32)
				}
			}
		}
		if arg != "" {
			parts = append(parts, fmt.Sprintf("%s(%s)", act, arg))
		} else {
			parts = append(parts, act)
		}
	}
	if truncated {
		parts = append(parts, "...")
	}
	return strings.Join(parts, " -> ")
}

func buildDeterministicFlow(userPrompt string, trace []desktopTraceStep) DesktopFlow {
	var appName, appBundleID string
	for _, t := range trace {
		if appName == "" && t.AppName != "" {
			appName = stripInvisibleFormatRunes(t.AppName)
		}
		if appBundleID == "" && t.AppBundleID != "" {
			appBundleID = strings.TrimSpace(t.AppBundleID)
		}
		if appName == "" && t.Step.App != "" {
			appName = stripInvisibleFormatRunes(t.Step.App)
		}
	}
	if appName == "" && appBundleID != "" {
		appName = appBundleID
	}

	steps := make([]DesktopFlowStep, 0, len(trace))
	params := make([]string, 0)
	paramValues := make(map[string]string) // concrete -> placeholder
	seenParams := make(map[string]bool)
	addParam := func(name string) {
		if !seenParams[name] {
			seenParams[name] = true
			params = append(params, name)
		}
	}

	isMessaging := isMessagingApp(appName, appBundleID)
	totalTypes := 0
	for _, item := range trace {
		if item.Step.Action == "type" && item.Step.TextTemplate != "" {
			totalTypes++
		}
	}
	typeIndex := 0
	hasPriorClick := false
	for i, item := range trace {
		st := item.Step
		st.App = stripInvisibleFormatRunes(st.App)
		if st.Locator != nil {
			locCopy := *st.Locator
			locCopy.Label = stripInvisibleFormatRunes(locCopy.Label)
			locCopy.TextContains = stripInvisibleFormatRunes(locCopy.TextContains)
			locCopy.Placeholder = stripInvisibleFormatRunes(locCopy.Placeholder)
			st.Locator = &locCopy
		}
		if len(st.Chord) > 0 {
			st.Chord = append([]string(nil), st.Chord...)
		}

		var nextStep *DesktopFlowStep
		if i+1 < len(trace) {
			next := trace[i+1].Step
			nextStep = &next
		}

		if st.Action == "type" && st.TextTemplate != "" {
			typeIndex++
			raw := st.TextTemplate
			if ph, ok := paramValues[raw]; ok {
				st.TextTemplate = ph
			} else {
				paramName := inferParamName(typeIndex, isMessaging, st.Locator, nextStep, totalTypes, hasPriorClick)
				for seenParams[paramName] {
					paramName = fmt.Sprintf("%s_%d", paramName, typeIndex)
				}
				ph := "{{" + paramName + "}}"
				paramValues[raw] = ph
				addParam(paramName)
				st.TextTemplate = ph
			}
		} else if (st.Action == "click" || st.Action == "double_click") && st.Locator != nil && st.Locator.Label != "" {
			hasPriorClick = true
			if ph, ok := paramValues[st.Locator.Label]; ok {
				st.Locator.Label = ""
				st.Locator.TextContains = ph
				st.Locator.ZoneHint = nil
			}
		} else if st.Action == "click" || st.Action == "double_click" {
			hasPriorClick = true
		}
		steps = append(steps, st)
	}

	// 1. If a concrete value typed earlier appears inside a click label (exact or substring, e.g. "Juan" in "Juan Comsci B29"), parameterize it cleanly.
	for rawVal, ph := range paramValues {
		rawLow := strings.ToLower(strings.TrimSpace(rawVal))
		if len(rawLow) < 2 {
			continue
		}
		for i := range steps {
			if (steps[i].Action == "click" || steps[i].Action == "double_click") && steps[i].Locator != nil {
				lblLow := strings.ToLower(steps[i].Locator.Label)
				tcLow := strings.ToLower(steps[i].Locator.TextContains)
				if (lblLow != "" && strings.Contains(lblLow, rawLow)) || (tcLow != "" && strings.Contains(tcLow, rawLow)) {
					steps[i].Locator.Label = ""
					steps[i].Locator.TextContains = ph
					steps[i].Locator.ZoneHint = nil
				}
			}
		}
	}

	// 2. Generalize direct-clicked dynamic entities from userPrompt (e.g. clicking "Juan Comsci B29" directly without typing in Search first).
	promptEntities := extractPromptEntityTokens(userPrompt, paramValues, appName)
	for i := range steps {
		if (steps[i].Action != "click" && steps[i].Action != "double_click") || steps[i].Locator == nil {
			continue
		}
		loc := steps[i].Locator
		if strings.Contains(loc.Label, "{{") || strings.Contains(loc.TextContains, "{{") {
			continue
		}
		// Skip static developer-identified chrome buttons unless it's a dynamic row/cell/button without a fixed control identifier.
		if loc.Label != "" && labelMatchesPromptEntity(loc.Label, promptEntities) {
			paramName := "target"
			if isMessaging {
				paramName = "contact"
			}
			for seenParams[paramName] {
				paramName = fmt.Sprintf("%s_%d", paramName, i+1)
			}
			ph := "{{" + paramName + "}}"
			addParam(paramName)
			loc.Label = ""
			loc.Identifier = ""
			loc.TextContains = ph
			loc.ZoneHint = nil
		}
	}

	params = extractTemplateParams(steps)

	var name, desc string
	if isMessaging && seenParams["contact"] && seenParams["message"] {
		name = fmt.Sprintf("Kirim Pesan %s", appName)
		desc = fmt.Sprintf("Mengirim pesan teks ke kontak pilihan di %s.", appName)
	} else if isMessaging && seenParams["message"] && !seenParams["contact"] {
		name = fmt.Sprintf("Kirim Pesan %s (Chat Aktif)", appName)
		desc = fmt.Sprintf("Mengetik dan mengirim pesan teks di chat %s yang sedang terbuka.", appName)
	} else {
		name = strings.TrimSpace(truncateTitle(userPrompt))
		if appName != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(appName)) {
			name = appName + ": " + name
		}
		if name == "" {
			name = "Desktop Flow"
		}
		desc = fmt.Sprintf("Reusable %d-step workflow in %s.", len(steps), appName)
	}

	return DesktopFlow{
		Name:        name,
		Description: desc,
		AppName:     appName,
		AppBundleID: appBundleID,
		Params:      params,
		Steps:       steps,
		StepCount:   len(steps),
	}
}

func inferParamName(typeIdx int, isMessaging bool, loc *SemanticLocator, nextStep *DesktopFlowStep, totalTypes int, hasPriorClick bool) string {
	var hint string
	if loc != nil {
		hint = strings.ToLower(loc.Label + " " + loc.Placeholder + " " + loc.Identifier)
	}
	switch {
	case strings.Contains(hint, "search") || strings.Contains(hint, "cari") || strings.Contains(hint, "find") || strings.Contains(hint, "filter") || strings.Contains(hint, "recipient") || strings.Contains(hint, "kontak"):
		if isMessaging {
			return "contact"
		}
		return "query"
	case strings.Contains(hint, "subject") || strings.Contains(hint, "judul"):
		return "subject"
	case strings.Contains(hint, "message") || strings.Contains(hint, "pesan") || strings.Contains(hint, "reply") || strings.Contains(hint, "chat") || strings.Contains(hint, "compose") || strings.Contains(hint, "ketik") || strings.Contains(hint, "body") || strings.Contains(hint, "comment") || strings.Contains(hint, "komentar"):
		return "message"
	case strings.Contains(hint, "url") || strings.Contains(hint, "address"):
		return "url"
	}
	if isMessaging {
		if nextStep != nil && (nextStep.Risky || isSendLikeStep(*nextStep)) {
			return "message"
		}
		if totalTypes == 1 && hasPriorClick {
			return "message"
		}
		if typeIdx == 1 && totalTypes >= 2 {
			return "contact"
		}
		if typeIdx >= 2 {
			return "message"
		}
		if nextStep != nil {
			nextAct := strings.ToLower(strings.TrimSpace(nextStep.Action))
			if nextAct == "click" || nextAct == "double_click" {
				return "contact"
			}
		}
		return "message"
	}
	if typeIdx == 1 {
		return "input"
	}
	return fmt.Sprintf("input_%d", typeIdx)
}

func (m *FlowManager) tryLLMParameterize(ctx context.Context, userPrompt string, base DesktopFlow) (DesktopFlow, bool) {
	gReady, qReady := m.pool.ConfiguredProviders()
	if !gReady && !qReady {
		return base, false
	}
	distillCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	stepsRaw, _ := json.Marshal(base.Steps)
	prompt := fmt.Sprintf(
		"Distill this desktop automation trace into a GENERAL, REUSABLE parameterized playbook.\n"+
			"CRITICAL RULES:\n"+
			"1. `name` (3-6 words) and `description` (1 concise sentence) MUST be generic and NEVER hardcode specific person names, contact names, chat names, filenames, URLs, or message contents (e.g. use \"Kirim Pesan WhatsApp\", NEVER \"Kirim Pesan WhatsApp ke Juan\").\n"+
			"2. Parameterize ALL user-specific values (contacts, recipients, search queries, messages, filenames, channels) using `{{param_name}}` placeholders.\n"+
			"3. For click steps targeting a dynamic entity (like a contact row or file name), provide `locatorTemplates[i]` with `{\"label\":\"\",\"textContains\":\"{{contact}}\"}` (or null for static UI chrome buttons like Search/Send/Compose).\n"+
			"4. NEVER label message text typed right before pressing Return/Send as {{contact}}; use {{message}} for message content and {{contact}} ONLY for search boxes or clicked contact/group rows.\n"+
			"Return ONLY compact JSON with keys: `name`, `description`, `params` (string array), `textTemplates` (string array, length = steps), `locatorTemplates` (array of null or `{\"label\":string,\"textContains\":string}`, length = steps).\n"+
			"User request: %s\nApp: %s\nSteps: %s",
		truncateText(userPrompt, 240), base.AppName, string(stepsRaw),
	)
	res, err := m.pool.StreamChat(distillCtx, TierT1Utility, "Return ONLY valid JSON without markdown fences.", []ChatMessage{
		{Role: "user", Content: prompt},
	}, nil, nil)
	if err != nil {
		return base, false
	}
	cleaned := strings.TrimSpace(res.Content)
	cleaned = strings.TrimPrefix(cleaned, "```json")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSuffix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	type locatorTemplateOverride struct {
		Label        string `json:"label"`
		TextContains string `json:"textContains"`
	}
	var parsed struct {
		Name             string                     `json:"name"`
		Description      string                     `json:"description"`
		Params           []string                   `json:"params"`
		TextTemplates    []string                   `json:"textTemplates"`
		LocatorTemplates []*locatorTemplateOverride `json:"locatorTemplates"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return base, false
	}
	if strings.TrimSpace(parsed.Name) != "" {
		base.Name = strings.TrimSpace(truncateText(parsed.Name, 80))
	}
	if strings.TrimSpace(parsed.Description) != "" {
		base.Description = strings.TrimSpace(truncateText(parsed.Description, 220))
	}
	if len(parsed.TextTemplates) == len(base.Steps) {
		for i, tmpl := range parsed.TextTemplates {
			if base.Steps[i].Action == "type" && strings.TrimSpace(tmpl) != "" {
				base.Steps[i].TextTemplate = strings.TrimSpace(tmpl)
			}
		}
	}
	if len(parsed.LocatorTemplates) == len(base.Steps) {
		for i, ov := range parsed.LocatorTemplates {
			if ov == nil || base.Steps[i].Locator == nil {
				continue
			}
			lbl := stripInvisibleFormatRunes(ov.Label)
			tc := stripInvisibleFormatRunes(ov.TextContains)
			if strings.Contains(tc, "{{") {
				base.Steps[i].Locator.TextContains = tc
				base.Steps[i].Locator.Label = ""
				base.Steps[i].Locator.Identifier = ""
				base.Steps[i].Locator.ZoneHint = nil
			} else if strings.Contains(lbl, "{{") {
				base.Steps[i].Locator.TextContains = lbl
				base.Steps[i].Locator.Label = ""
				base.Steps[i].Locator.Identifier = ""
				base.Steps[i].Locator.ZoneHint = nil
			}
		}
	}
	extracted := extractTemplateParams(base.Steps)
	if len(extracted) > 0 {
		base.Params = extracted
	} else if len(parsed.Params) > 0 {
		base.Params = parsed.Params
	}
	return base, true
}

const (
	DesktopModeAutoSafe    = "auto_safe"
	DesktopModeStepConfirm = "step_confirm"
)

func normalizeDesktopMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), DesktopModeStepConfirm) {
		return DesktopModeStepConfirm
	}
	return DesktopModeAutoSafe
}

func isMessagingApp(appName, bundleID string) bool {
	combined := strings.ToLower(appName + " " + bundleID)
	for _, kw := range []string{
		"whatsapp", "mail", "discord", "slack", "telegram", "messages",
		"imessage", "mobileSMS", "outlook", "spark", "thunderbird", "signal",
	} {
		if strings.Contains(combined, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

var riskyVerbRe = regexp.MustCompile(`(?i)\b(send|kirim|delete|hapus|remove|pay|bayar|checkout|purchase|confirm|submit|publish|logout|sign\s+out|restart|shutdown|format|empty\s+trash)\b`)

// splitIdentifierTokens splits camelCase, snake_case, and kebab-case into space-separated
// lowercase words so risky verbs like "SendButton" or "btn_kirim" match cleanly without
// false positives on substrings inside unrelated words.
func splitIdentifierTokens(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	var prevLower bool
	for _, r := range s {
		if r == '_' || r == '-' || r == '.' || r == '/' || r == ':' {
			b.WriteByte(' ')
			prevLower = false
			continue
		}
		if unicode.IsUpper(r) && prevLower {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
		prevLower = unicode.IsLower(r) || unicode.IsDigit(r)
	}
	return b.String()
}

func matchesRiskyVerb(texts ...string) (bool, string) {
	for _, raw := range texts {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		norm := splitIdentifierTokens(raw)
		if m := riskyVerbRe.FindString(norm); m != "" {
			return true, m
		}
	}
	return false, ""
}

type ObservedUIElement struct {
	Ref          string           `json:"ref"`
	Role         string           `json:"role,omitempty"`
	Subrole      string           `json:"subrole,omitempty"`
	Identifier   string           `json:"identifier,omitempty"`
	Label        string           `json:"label,omitempty"`
	Value        string           `json:"value,omitempty"`
	Placeholder  string           `json:"placeholder,omitempty"`
	TextContains string           `json:"textContains,omitempty"`
	AppBundleID  string           `json:"appBundleId,omitempty"`
	BoundsNorm   *NormBounds      `json:"boundsNorm,omitempty"`
	ZoneHint     *NormPoint       `json:"zoneHint,omitempty"`
	Locator      *SemanticLocator `json:"locator,omitempty"`
}

func (e ObservedUIElement) ToSemanticLocator(defaultBundleID string) *SemanticLocator {
	if e.Locator != nil {
		locCopy := *e.Locator
		if locCopy.AppBundleID == "" {
			locCopy.AppBundleID = defaultBundleID
		}
		return &locCopy
	}
	bundle := e.AppBundleID
	if bundle == "" {
		bundle = defaultBundleID
	}
	loc := &SemanticLocator{
		AppBundleID:  bundle,
		Role:         e.Role,
		Subrole:      e.Subrole,
		Identifier:   e.Identifier,
		Label:        e.Label,
		Placeholder:  e.Placeholder,
		TextContains: e.TextContains,
		ZoneHint:     e.ZoneHint,
	}
	if loc.ZoneHint == nil && e.BoundsNorm != nil {
		loc.ZoneHint = &NormPoint{
			X: e.BoundsNorm.X + e.BoundsNorm.W/2,
			Y: e.BoundsNorm.Y + e.BoundsNorm.H/2,
		}
	}
	return loc
}

type desktopActArgs struct {
	Action      string   `json:"action"`
	Ref         string   `json:"ref"`
	App         string   `json:"app"`
	Text        string   `json:"text"`
	Chord       []string `json:"chord"`
	Direction   string   `json:"direction"`
	Amount      int      `json:"amount"`
	Delta       int      `json:"delta"`
	ClearFirst  bool     `json:"clear_first"`
	X           *float64 `json:"x"`
	Y           *float64 `json:"y"`
	Label       string   `json:"label"`
	TargetLabel string   `json:"target_label"`
	Intent      string   `json:"intent"`
	Note        string   `json:"note"`
	WaitForApp  string   `json:"wait_for_app"`
}

// classifyDesktopActRisk applies the Option-A dynamic confirmation gate for desktop_act.
func classifyDesktopActRisk(
	desktopMode string,
	args desktopActArgs,
	elem *ObservedUIElement,
	frontmostApp string,
	frontmostBundleID string,
) (risky bool, reason string) {
	act := strings.ToLower(strings.TrimSpace(args.Action))
	if normalizeDesktopMode(desktopMode) == DesktopModeStepConfirm {
		if act == "wait" {
			return false, ""
		}
		return true, fmt.Sprintf("Step confirmation enabled for desktop action %q", act)
	}

	// auto_safe mode: safe navigation never nags
	switch act {
	case "focus_window", "scroll", "wait", "":
		return false, ""
	case "click", "double_click", "right_click", "drag":
		var elemLabel, elemPlaceholder, elemID, elemText string
		if elem != nil {
			elemLabel = elem.Label
			elemPlaceholder = elem.Placeholder
			elemID = elem.Identifier
			elemText = elem.TextContains
		}
		if hit, verb := matchesRiskyVerb(
			elemLabel, elemPlaceholder, elemID, elemText,
			args.Label, args.TargetLabel, args.Intent, args.Note,
		); hit {
			target := elemLabel
			if target == "" {
				target = args.Label
			}
			if target == "" {
				target = args.TargetLabel
			}
			if target == "" {
				target = verb
			}
			return true, fmt.Sprintf("Confirm risky %s on %q (%s)", act, target, verb)
		}
		return false, ""
	case "key":
		hasEnter := false
		for _, k := range args.Chord {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "return" || lk == "enter" || lk == "kp_enter" {
				hasEnter = true
				break
			}
		}
		if hasEnter {
			app := args.App
			if app == "" {
				app = frontmostApp
			}
			bundle := frontmostBundleID
			if elem != nil && elem.AppBundleID != "" {
				bundle = elem.AppBundleID
			}
			if isMessagingApp(app, bundle) {
				return true, fmt.Sprintf("Confirm pressing Return/Enter inside %s", app)
			}
		}
		if hit, verb := matchesRiskyVerb(args.Intent, args.Note); hit {
			return true, fmt.Sprintf("Confirm risky key chord (%s)", verb)
		}
		return false, ""
	case "type":
		if strings.Contains(args.Text, "\n") || strings.Contains(args.Text, "\r") {
			app := args.App
			if app == "" {
				app = frontmostApp
			}
			if isMessagingApp(app, frontmostBundleID) {
				return true, fmt.Sprintf("Confirm sending multiline text with newline inside %s", app)
			}
		}
		return false, ""
	default:
		return false, ""
	}
}

type DesktopTargetEvent struct {
	BoundsNorm *NormBounds `json:"boundsNorm,omitempty"`
	Label      string      `json:"label,omitempty"`
	Action     string      `json:"action,omitempty"`
	Phase      string      `json:"phase"`
}

type FlowSavedEvent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	AppName   string `json:"appName"`
	StepCount int    `json:"stepCount"`
	Updated   bool   `json:"updated"`
}

type healTracker struct {
	flowID          string
	failedStepIndex int
	baseFlow        DesktopFlow
	params          map[string]string
	healedSteps     []desktopTraceStep
}

type desktopTurnState struct {
	mode                    string
	lastFrontmostApp        string
	lastFrontmostBundleID   string
	lastElementsByRef       map[string]ObservedUIElement
	usedDesktopTools        bool
	trace                   []desktopTraceStep
	executedFlowIDs         []string
	healPending             *healTracker
	userRejected            bool
	guardStopped            bool
	userTakeover            bool
	screenLocked            bool
	lastDesktopActSig       string
	consecutiveIdenticalAct int
	consecutiveNoProgress   int
}

func newDesktopTurnState(mode string) *desktopTurnState {
	return &desktopTurnState{
		mode:              normalizeDesktopMode(mode),
		lastElementsByRef: make(map[string]ObservedUIElement),
	}
}

func isDesktopToolName(name string) bool {
	switch name {
	case "mac_open_app_or_url", "desktop_list_windows", "desktop_observe_ui", "desktop_act", "desktop_observe_screen", "desktop_run_flow":
		return true
	default:
		return false
	}
}

func desktopActSignature(args desktopActArgs) string {
	var xStr, yStr string
	if args.X != nil {
		xStr = fmt.Sprintf("%.4f", *args.X)
	}
	if args.Y != nil {
		yStr = fmt.Sprintf("%.4f", *args.Y)
	}
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(args.Action)),
		strings.TrimSpace(args.Ref),
		strings.TrimSpace(args.App),
		args.Text,
		strings.Join(args.Chord, "+"),
		strings.ToLower(strings.TrimSpace(args.Direction)),
		fmt.Sprintf("%d:%d", args.Amount, args.Delta),
		xStr,
		yStr,
	}, "|")
}

func (s *desktopTurnState) absorbUISnapshot(raw string) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return
	}
	var payload struct {
		FrontmostApp      string              `json:"frontmostApp"`
		AppName           string              `json:"appName"`
		FrontmostBundleID string              `json:"frontmostBundleId"`
		BundleID          string              `json:"bundleId"`
		AppBundleID       string              `json:"appBundleId"`
		Elements          []ObservedUIElement `json:"elements"`
		CurrentUI         *struct {
			FrontmostApp      string              `json:"frontmostApp"`
			FrontmostBundleID string              `json:"frontmostBundleId"`
			BundleID          string              `json:"bundleId"`
			Elements          []ObservedUIElement `json:"elements"`
		} `json:"currentUI"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return
	}
	if payload.FrontmostApp != "" {
		s.lastFrontmostApp = payload.FrontmostApp
	} else if payload.AppName != "" {
		s.lastFrontmostApp = payload.AppName
	}
	for _, b := range []string{payload.FrontmostBundleID, payload.BundleID, payload.AppBundleID} {
		if b != "" {
			s.lastFrontmostBundleID = b
			break
		}
	}
	elems := payload.Elements
	if len(elems) == 0 && payload.CurrentUI != nil {
		if payload.CurrentUI.FrontmostApp != "" {
			s.lastFrontmostApp = payload.CurrentUI.FrontmostApp
		}
		if payload.CurrentUI.FrontmostBundleID != "" {
			s.lastFrontmostBundleID = payload.CurrentUI.FrontmostBundleID
		} else if payload.CurrentUI.BundleID != "" {
			s.lastFrontmostBundleID = payload.CurrentUI.BundleID
		}
		elems = payload.CurrentUI.Elements
	}
	if len(elems) > 0 {
		next := make(map[string]ObservedUIElement, len(elems))
		for _, el := range elems {
			if el.Ref != "" {
				next[el.Ref] = el
			}
		}
		s.lastElementsByRef = next
	}
}

func buildPatchedFlowSteps(existing DesktopFlow, failedIdx int, healed []desktopTraceStep, params map[string]string) []DesktopFlowStep {
	if failedIdx < 0 {
		failedIdx = 0
	}
	if failedIdx > len(existing.Steps) {
		failedIdx = len(existing.Steps)
	}
	out := make([]DesktopFlowStep, 0, failedIdx+len(healed))
	out = append(out, existing.Steps[:failedIdx]...)
	for _, h := range healed {
		st := h.Step
		if st.Locator != nil {
			locCopy := *st.Locator
			st.Locator = &locCopy
		}
		for k, v := range params {
			if v == "" {
				continue
			}
			ph := "{{" + k + "}}"
			if st.TextTemplate == v {
				st.TextTemplate = ph
			}
			if st.Locator != nil {
				if st.Locator.Label == v {
					st.Locator.Label = ph
				}
				if st.Locator.TextContains == v {
					st.Locator.TextContains = ph
				}
			}
		}
		out = append(out, st)
	}
	return out
}



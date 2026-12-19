package agent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite"

	"opsdeck/internal/db"
)

type Session struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Mode      string `json:"mode"`
	Tier      string `json:"tier"`
	Pinned    bool   `json:"pinned"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type ToolCallRecord struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"args,omitempty"`
	Result    string          `json:"result,omitempty"`
	Status    string          `json:"status,omitempty"`
	Thought   string          `json:"thoughtSignature,omitempty"`
	DeviceID  string          `json:"deviceId,omitempty"`
	AsyncJob  string          `json:"asyncJobId,omitempty"`
}

type Message struct {
	ID           int64             `json:"id"`
	SessionID    string            `json:"sessionId"`
	Role         string            `json:"role"`
	Content      string            `json:"content"`
	ModelUsed    string            `json:"modelUsed,omitempty"`
	ToolCalls    []ToolCallRecord  `json:"toolCalls,omitempty"`
	ToolCallID   string            `json:"toolCallId,omitempty"`
	Attachments  []MediaAttachment `json:"attachments,omitempty"`
	MetadataJSON string            `json:"metadataJson,omitempty"`
	CreatedAt    string            `json:"createdAt"`
}

type MemoryRecord struct {
	ID        int64   `json:"id"`
	Category  string  `json:"category"`
	Title     string  `json:"title"`
	Content   string  `json:"content"`
	Source    string  `json:"source"`
	CreatedAt string  `json:"createdAt"`
	HasVector bool    `json:"hasVector,omitempty"`
	Score     float64 `json:"score,omitempty"`
}

type ProviderKeyView struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Label         string `json:"label"`
	MaskedKey     string `json:"maskedKey"`
	Enabled       bool   `json:"enabled"`
	Priority      int    `json:"priority"`
	LastError     string `json:"lastError,omitempty"`
	CooldownUntil string `json:"cooldownUntil,omitempty"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

type providerKeySecret struct {
	ID       string
	Provider string
	Label    string
	APIKey   string
	Enabled  bool
	Priority int
}

type AsyncJob struct {
	ID             string `json:"id"`
	SessionID      string `json:"sessionId"`
	DeviceID       string `json:"deviceId"`
	ToolName       string `json:"toolName"`
	ConversationID string `json:"conversationId,omitempty"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status"`
	Summary        string `json:"summary,omitempty"`
	Output         string `json:"output,omitempty"`
	Error          string `json:"error,omitempty"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
}

type pgExecResult struct {
	rowsAffected int64
}

func (r pgExecResult) LastInsertId() (int64, error) {
	return 0, errors.New("LastInsertId is not supported on PostgreSQL")
}

func (r pgExecResult) RowsAffected() (int64, error) {
	return r.rowsAffected, nil
}

// storeDB bridges direct Exec callers (such as orchestrator.go and config.go)
// across SQLite and PostgreSQL without breaking existing call sites.
type storeDB struct {
	sqlite *sql.DB
	pg     *db.DB
}

func translatePlaceholders(query string) string {
	var b strings.Builder
	b.Grow(len(query) + 8)
	inSingle := false
	idx := 1
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inSingle && i+1 < len(query) && query[i+1] == '\'' {
				b.WriteByte(query[i+1])
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if ch == '?' && !inSingle {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func (d *storeDB) Exec(query string, args ...any) (sql.Result, error) {
	if d == nil {
		return nil, errors.New("store database is nil")
	}
	if d.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		tag, err := d.pg.Pool().Exec(ctx, translatePlaceholders(query), args...)
		if err != nil {
			return nil, err
		}
		return pgExecResult{rowsAffected: tag.RowsAffected()}, nil
	}
	if d.sqlite != nil {
		return d.sqlite.Exec(query, args...)
	}
	return nil, errors.New("store database has no active backend")
}

type Store struct {
	db     *storeDB
	pg     *db.DB
	dbPath string
}

func NewID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	if prefix == "" {
		return hex.EncodeToString(b)
	}
	return prefix + "_" + hex.EncodeToString(b)
}

func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func parseTimeISO(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

func parseOptionalTimeISO(raw string) *time.Time {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	t := parseTimeISO(raw)
	return &t
}

func formatOptionalTimeISO(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "opsdeck-agent.db")
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)",
		dbPath,
	)
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(1)
	sqldb.SetMaxIdleConns(1)

	s := &Store{
		db:     &storeDB{sqlite: sqldb},
		dbPath: dbPath,
	}
	if err := s.migrate(); err != nil {
		_ = sqldb.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)
	return s, nil
}

// NewStoreWithPostgres creates an agent Store backed by PostgreSQL + pgvector.
func NewStoreWithPostgres(pgDB *db.DB) (*Store, error) {
	if pgDB == nil || pgDB.Pool() == nil {
		return nil, errors.New("postgres database is required")
	}
	return &Store{
		db: &storeDB{pg: pgDB},
		pg: pgDB,
	}, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if s.db.sqlite != nil {
		return s.db.sqlite.Close()
	}
	return nil
}

func (s *Store) pgCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	mode TEXT NOT NULL DEFAULT 'chat',
	tier TEXT NOT NULL DEFAULT 'fast',
	pinned INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	model_used TEXT NOT NULL DEFAULT '',
	tool_calls_json TEXT NOT NULL DEFAULT '',
	tool_call_id TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, id);

CREATE TABLE IF NOT EXISTS memories (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	category TEXT NOT NULL DEFAULT 'note',
	title TEXT NOT NULL DEFAULT '',
	content TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'agent',
	created_at TEXT NOT NULL
);

CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5(
	title,
	content,
	content=memories,
	content_rowid=id
);

CREATE TRIGGER IF NOT EXISTS memories_ai AFTER INSERT ON memories BEGIN
	INSERT INTO memories_fts(rowid, title, content) VALUES (new.id, new.title, new.content);
END;
CREATE TRIGGER IF NOT EXISTS memories_ad AFTER DELETE ON memories BEGIN
	INSERT INTO memories_fts(memories_fts, rowid, title, content) VALUES('delete', old.id, old.title, old.content);
END;
CREATE TRIGGER IF NOT EXISTS memories_au AFTER UPDATE ON memories BEGIN
	INSERT INTO memories_fts(memories_fts, rowid, title, content) VALUES('delete', old.id, old.title, old.content);
	INSERT INTO memories_fts(rowid, title, content) VALUES (new.id, new.title, new.content);
END;

CREATE TABLE IF NOT EXISTS memories_vec (
	memory_id INTEGER PRIMARY KEY,
	dim INTEGER NOT NULL,
	model TEXT NOT NULL,
	vec BLOB NOT NULL,
	FOREIGN KEY(memory_id) REFERENCES memories(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS provider_keys (
	id TEXT PRIMARY KEY,
	provider TEXT NOT NULL,
	label TEXT NOT NULL,
	api_key TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	priority INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	cooldown_until TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_provider_keys_provider ON provider_keys(provider, enabled, priority);

CREATE TABLE IF NOT EXISTS agent_settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS async_jobs (
	id TEXT PRIMARY KEY,
	session_id TEXT NOT NULL,
	device_id TEXT NOT NULL,
	tool_name TEXT NOT NULL,
	conversation_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	output TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_async_jobs_session ON async_jobs(session_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS desktop_flows (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	app_name TEXT NOT NULL DEFAULT '',
	app_bundle_id TEXT NOT NULL DEFAULT '',
	os TEXT NOT NULL DEFAULT 'darwin',
	params_json TEXT NOT NULL DEFAULT '[]',
	steps_json TEXT NOT NULL DEFAULT '[]',
	embedding_blob BLOB,
	success_count INTEGER NOT NULL DEFAULT 0,
	fail_count INTEGER NOT NULL DEFAULT 0,
	last_used_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_desktop_flows_app ON desktop_flows(app_name, updated_at DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS desktop_flows_fts USING fts5(
	name,
	description,
	app_name,
	content=desktop_flows
);

CREATE TRIGGER IF NOT EXISTS desktop_flows_ai AFTER INSERT ON desktop_flows BEGIN
	INSERT INTO desktop_flows_fts(rowid, name, description, app_name)
	VALUES (new.rowid, new.name, new.description, new.app_name);
END;
CREATE TRIGGER IF NOT EXISTS desktop_flows_ad AFTER DELETE ON desktop_flows BEGIN
	INSERT INTO desktop_flows_fts(desktop_flows_fts, rowid, name, description, app_name)
	VALUES('delete', old.rowid, old.name, old.description, old.app_name);
END;
CREATE TRIGGER IF NOT EXISTS desktop_flows_au AFTER UPDATE ON desktop_flows BEGIN
	INSERT INTO desktop_flows_fts(desktop_flows_fts, rowid, name, description, app_name)
	VALUES('delete', old.rowid, old.name, old.description, old.app_name);
	INSERT INTO desktop_flows_fts(rowid, name, description, app_name)
	VALUES (new.rowid, new.name, new.description, new.app_name);
END;
`
	if _, err := s.db.sqlite.Exec(schema); err != nil {
		return err
	}
	// Backwards-compatible column migration for pre-existing SQLite DBs.
	_, _ = s.db.sqlite.Exec(`ALTER TABLE desktop_flows ADD COLUMN os TEXT NOT NULL DEFAULT 'darwin'`)
	return nil
}

func (s *Store) CreateSession(title, mode, tier string) (Session, error) {
	if strings.TrimSpace(title) == "" {
		title = "New conversation"
	}
	if mode != "voice" {
		mode = "chat"
	}
	if tier != "deep" {
		tier = "fast"
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	sess := Session{
		ID:        NewID("sess"),
		Title:     strings.TrimSpace(title),
		Mode:      mode,
		Tier:      tier,
		CreatedAt: now,
		UpdatedAt: now,
	}

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		_, err := s.pg.Pool().Exec(
			ctx,
			`INSERT INTO sessions (id, title, mode, tier, pinned, created_at, updated_at) VALUES ($1, $2, $3, $4, FALSE, $5, $6)`,
			sess.ID, sess.Title, sess.Mode, sess.Tier, nowTime, nowTime,
		)
		return sess, err
	}

	_, err := s.db.sqlite.Exec(
		`INSERT INTO sessions (id, title, mode, tier, pinned, created_at, updated_at) VALUES (?, ?, ?, ?, 0, ?, ?)`,
		sess.ID, sess.Title, sess.Mode, sess.Tier, sess.CreatedAt, sess.UpdatedAt,
	)
	return sess, err
}

func (s *Store) ListSessions(limit int) ([]Session, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, title, mode, tier, pinned, created_at, updated_at
			 FROM sessions ORDER BY pinned DESC, updated_at DESC LIMIT $1`,
			limit,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]Session, 0)
		for rows.Next() {
			var item Session
			var createdAt, updatedAt time.Time
			if err := rows.Scan(&item.ID, &item.Title, &item.Mode, &item.Tier, &item.Pinned, &createdAt, &updatedAt); err != nil {
				return nil, err
			}
			item.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
			out = append(out, item)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT id, title, mode, tier, pinned, created_at, updated_at FROM sessions ORDER BY pinned DESC, updated_at DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Session, 0)
	for rows.Next() {
		var item Session
		var pinned int
		if err := rows.Scan(&item.ID, &item.Title, &item.Mode, &item.Tier, &pinned, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Pinned = pinned != 0
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) GetSession(id string) (Session, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		var item Session
		var createdAt, updatedAt time.Time
		err := s.pg.Pool().QueryRow(
			ctx,
			`SELECT id, title, mode, tier, pinned, created_at, updated_at FROM sessions WHERE id = $1`,
			id,
		).Scan(&item.ID, &item.Title, &item.Mode, &item.Tier, &item.Pinned, &createdAt, &updatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return Session{}, sql.ErrNoRows
		}
		if err != nil {
			return Session{}, err
		}
		item.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		return item, nil
	}

	var item Session
	var pinned int
	err := s.db.sqlite.QueryRow(
		`SELECT id, title, mode, tier, pinned, created_at, updated_at FROM sessions WHERE id = ?`,
		id,
	).Scan(&item.ID, &item.Title, &item.Mode, &item.Tier, &pinned, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return Session{}, err
	}
	item.Pinned = pinned != 0
	return item, nil
}

func (s *Store) UpdateSession(id, title, tier string) error {
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		if title != "" && tier != "" {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE sessions SET title = $1, tier = $2, updated_at = $3 WHERE id = $4`, strings.TrimSpace(title), tier, nowTime, id)
			return err
		}
		if title != "" {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE sessions SET title = $1, updated_at = $2 WHERE id = $3`, strings.TrimSpace(title), nowTime, id)
			return err
		}
		if tier != "" {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE sessions SET tier = $1, updated_at = $2 WHERE id = $3`, tier, nowTime, id)
			return err
		}
		_, err := s.pg.Pool().Exec(ctx, `UPDATE sessions SET updated_at = $1 WHERE id = $2`, nowTime, id)
		return err
	}

	if title != "" && tier != "" {
		_, err := s.db.sqlite.Exec(`UPDATE sessions SET title = ?, tier = ?, updated_at = ? WHERE id = ?`, strings.TrimSpace(title), tier, now, id)
		return err
	}
	if title != "" {
		_, err := s.db.sqlite.Exec(`UPDATE sessions SET title = ?, updated_at = ? WHERE id = ?`, strings.TrimSpace(title), now, id)
		return err
	}
	if tier != "" {
		_, err := s.db.sqlite.Exec(`UPDATE sessions SET tier = ?, updated_at = ? WHERE id = ?`, tier, now, id)
		return err
	}
	_, err := s.db.sqlite.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, now, id)
	return err
}

func (s *Store) DeleteSession(id string) error {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		tag, err := s.pg.Pool().Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return sql.ErrNoRows
		}
		return nil
	}

	res, err := s.db.sqlite.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) AddMessage(msg Message) (Message, error) {
	if msg.CreatedAt == "" {
		msg.CreatedAt = nowISO()
	}
	var tcJSON string
	if len(msg.ToolCalls) > 0 {
		b, err := json.Marshal(msg.ToolCalls)
		if err != nil {
			return Message{}, err
		}
		tcJSON = string(b)
	}
	if len(msg.Attachments) > 0 && msg.MetadataJSON == "" {
		b, err := json.Marshal(struct {
			Attachments []MediaAttachment `json:"attachments"`
		}{Attachments: msg.Attachments})
		if err != nil {
			return Message{}, err
		}
		msg.MetadataJSON = string(b)
	}

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		createdAt := parseTimeISO(msg.CreatedAt)
		err := s.pg.Pool().QueryRow(
			ctx,
			`INSERT INTO messages (session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			 RETURNING id`,
			msg.SessionID, msg.Role, msg.Content, msg.ModelUsed, tcJSON, msg.ToolCallID, msg.MetadataJSON, createdAt,
		).Scan(&msg.ID)
		if err != nil {
			return Message{}, err
		}
		_, _ = s.pg.Pool().Exec(ctx, `UPDATE sessions SET updated_at = $1 WHERE id = $2`, createdAt, msg.SessionID)
		return msg, nil
	}

	res, err := s.db.sqlite.Exec(
		`INSERT INTO messages (session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.SessionID, msg.Role, msg.Content, msg.ModelUsed, tcJSON, msg.ToolCallID, msg.MetadataJSON, msg.CreatedAt,
	)
	if err != nil {
		return Message{}, err
	}
	msg.ID, _ = res.LastInsertId()
	_, _ = s.db.sqlite.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, msg.CreatedAt, msg.SessionID)
	return msg, nil
}

func (s *Store) ListMessages(sessionID string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 400 {
		limit = 200
	}
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at
			 FROM (
				SELECT id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at
				FROM messages WHERE session_id = $1 ORDER BY id DESC LIMIT $2
			 ) sub ORDER BY id ASC`,
			sessionID, limit,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]Message, 0)
		for rows.Next() {
			var m Message
			var tcJSON string
			var createdAt time.Time
			if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &m.Content, &m.ModelUsed, &tcJSON, &m.ToolCallID, &m.MetadataJSON, &createdAt); err != nil {
				return nil, err
			}
			m.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			decodeMessageExtras(&m, tcJSON)
			out = append(out, m)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at
		 FROM (
			SELECT id, session_id, role, content, model_used, tool_calls_json, tool_call_id, metadata_json, created_at
			FROM messages WHERE session_id = ? ORDER BY id DESC LIMIT ?
		 ) sub ORDER BY id ASC`,
		sessionID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Message, 0)
	for rows.Next() {
		var m Message
		var tcJSON string
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &m.Content, &m.ModelUsed, &tcJSON, &m.ToolCallID, &m.MetadataJSON, &m.CreatedAt); err != nil {
			return nil, err
		}
		decodeMessageExtras(&m, tcJSON)
		out = append(out, m)
	}
	return out, rows.Err()
}

func decodeMessageExtras(m *Message, tcJSON string) {
	if tcJSON != "" {
		_ = json.Unmarshal([]byte(tcJSON), &m.ToolCalls)
	}
	if m.MetadataJSON != "" {
		var meta struct {
			Attachments []MediaAttachment `json:"attachments"`
		}
		if err := json.Unmarshal([]byte(m.MetadataJSON), &meta); err == nil && len(meta.Attachments) > 0 {
			m.Attachments = meta.Attachments
		}
	}
}

func (s *Store) InsertMemory(category, title, content, source string) (MemoryRecord, error) {
	if strings.TrimSpace(content) == "" {
		return MemoryRecord{}, errors.New("memory content is required")
	}
	if strings.TrimSpace(category) == "" {
		category = "note"
	}
	if strings.TrimSpace(source) == "" {
		source = "agent"
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	cat := strings.TrimSpace(category)
	ttl := strings.TrimSpace(title)
	cnt := strings.TrimSpace(content)
	src := strings.TrimSpace(source)

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		var id int64
		err := s.pg.Pool().QueryRow(
			ctx,
			`INSERT INTO memories (category, title, content, source, created_at) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			cat, ttl, cnt, src, nowTime,
		).Scan(&id)
		if err != nil {
			return MemoryRecord{}, err
		}
		return MemoryRecord{
			ID:        id,
			Category:  cat,
			Title:     ttl,
			Content:   cnt,
			Source:    src,
			CreatedAt: now,
		}, nil
	}

	res, err := s.db.sqlite.Exec(
		`INSERT INTO memories (category, title, content, source, created_at) VALUES (?, ?, ?, ?, ?)`,
		cat, ttl, cnt, src, now,
	)
	if err != nil {
		return MemoryRecord{}, err
	}
	id, _ := res.LastInsertId()
	return MemoryRecord{
		ID:        id,
		Category:  cat,
		Title:     ttl,
		Content:   cnt,
		Source:    src,
		CreatedAt: now,
	}, nil
}

func (s *Store) UpsertMemoryVector(memoryID int64, dim int, model string, vec []byte) error {
	if s.pg != nil {
		decoded := DecodeVector(vec)
		if len(decoded) == 0 {
			return errors.New("invalid memory vector")
		}
		if dim <= 0 {
			dim = len(decoded)
		}
		ctx, cancel := s.pgCtx()
		defer cancel()
		_, err := s.pg.Pool().Exec(
			ctx,
			`UPDATE memories SET embedding = $1::vector, embedding_dim = $2, embedding_model = $3 WHERE id = $4`,
			db.FormatVectorLiteral(decoded), dim, model, memoryID,
		)
		return err
	}

	_, err := s.db.sqlite.Exec(
		`INSERT INTO memories_vec (memory_id, dim, model, vec) VALUES (?, ?, ?, ?)
		 ON CONFLICT(memory_id) DO UPDATE SET dim = excluded.dim, model = excluded.model, vec = excluded.vec`,
		memoryID, dim, model, vec,
	)
	return err
}

func (s *Store) ListMemories(limit int) ([]MemoryRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, category, title, content, source, created_at, (embedding IS NOT NULL) AS has_vec
			 FROM memories
			 ORDER BY id DESC LIMIT $1`,
			limit,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]MemoryRecord, 0)
		for rows.Next() {
			var r MemoryRecord
			var createdAt time.Time
			if err := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &createdAt, &r.HasVector); err != nil {
				return nil, err
			}
			r.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			out = append(out, r)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT m.id, m.category, m.title, m.content, m.source, m.created_at,
		 CASE WHEN v.memory_id IS NOT NULL THEN 1 ELSE 0 END AS has_vec
		 FROM memories m
		 LEFT JOIN memories_vec v ON v.memory_id = m.id
		 ORDER BY m.id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]MemoryRecord, 0)
	for rows.Next() {
		var r MemoryRecord
		var hasVec int
		if err := rows.Scan(&r.ID, &r.Category, &r.Title, &r.Content, &r.Source, &r.CreatedAt, &hasVec); err != nil {
			return nil, err
		}
		r.HasVector = hasVec != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMemory(id int64) error {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		tag, err := s.pg.Pool().Exec(ctx, `DELETE FROM memories WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return sql.ErrNoRows
		}
		return nil
	}

	res, err := s.db.sqlite.Exec(`DELETE FROM memories WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) CreateProviderKey(provider, label, apiKey string, priority int) (ProviderKeyView, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != ProviderGoogle && provider != ProviderGroq {
		return ProviderKeyView{}, errors.New("provider must be 'google' or 'groq'")
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return ProviderKeyView{}, errors.New("apiKey is required")
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = strings.ToUpper(provider) + " key"
	}
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	id := NewID("key")

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		_, err := s.pg.Pool().Exec(
			ctx,
			`INSERT INTO provider_keys (id, provider, label, api_key, enabled, priority, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, TRUE, $5, $6, $7)`,
			id, provider, label, apiKey, priority, nowTime, nowTime,
		)
		if err != nil {
			return ProviderKeyView{}, err
		}
	} else {
		_, err := s.db.sqlite.Exec(
			`INSERT INTO provider_keys (id, provider, label, api_key, enabled, priority, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 1, ?, ?, ?)`,
			id, provider, label, apiKey, priority, now, now,
		)
		if err != nil {
			return ProviderKeyView{}, err
		}
	}

	return ProviderKeyView{
		ID:        id,
		Provider:  provider,
		Label:     label,
		MaskedKey: MaskKey(apiKey),
		Enabled:   true,
		Priority:  priority,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

func (s *Store) ListProviderKeys() ([]ProviderKeyView, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, provider, label, api_key, enabled, priority, last_error, cooldown_until, created_at, updated_at
			 FROM provider_keys ORDER BY provider ASC, priority ASC, created_at ASC`,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]ProviderKeyView, 0)
		for rows.Next() {
			var item ProviderKeyView
			var rawKey string
			var createdAt, updatedAt time.Time
			if err := rows.Scan(&item.ID, &item.Provider, &item.Label, &rawKey, &item.Enabled, &item.Priority, &item.LastError, &item.CooldownUntil, &createdAt, &updatedAt); err != nil {
				return nil, err
			}
			item.MaskedKey = MaskKey(rawKey)
			item.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			item.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
			out = append(out, item)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT id, provider, label, api_key, enabled, priority, last_error, cooldown_until, created_at, updated_at
		 FROM provider_keys ORDER BY provider ASC, priority ASC, created_at ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ProviderKeyView, 0)
	for rows.Next() {
		var item ProviderKeyView
		var rawKey string
		var enabled int
		if err := rows.Scan(&item.ID, &item.Provider, &item.Label, &rawKey, &enabled, &item.Priority, &item.LastError, &item.CooldownUntil, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		item.Enabled = enabled != 0
		item.MaskedKey = MaskKey(rawKey)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ListUsableKeys(provider string) ([]providerKeySecret, error) {
	cleanProvider := strings.ToLower(strings.TrimSpace(provider))
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT id, provider, label, api_key, enabled, priority
			 FROM provider_keys WHERE provider = $1 AND enabled = TRUE ORDER BY priority ASC, created_at ASC`,
			cleanProvider,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]providerKeySecret, 0)
		for rows.Next() {
			var k providerKeySecret
			if err := rows.Scan(&k.ID, &k.Provider, &k.Label, &k.APIKey, &k.Enabled, &k.Priority); err != nil {
				return nil, err
			}
			out = append(out, k)
		}
		return out, rows.Err()
	}

	rows, err := s.db.sqlite.Query(
		`SELECT id, provider, label, api_key, enabled, priority
		 FROM provider_keys WHERE provider = ? AND enabled = 1 ORDER BY priority ASC, created_at ASC`,
		cleanProvider,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]providerKeySecret, 0)
	for rows.Next() {
		var k providerKeySecret
		var enabled int
		if err := rows.Scan(&k.ID, &k.Provider, &k.Label, &k.APIKey, &enabled, &k.Priority); err != nil {
			return nil, err
		}
		k.Enabled = enabled != 0
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) GetKeySecretByID(id string) (providerKeySecret, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		var k providerKeySecret
		err := s.pg.Pool().QueryRow(
			ctx,
			`SELECT id, provider, label, api_key, enabled, priority FROM provider_keys WHERE id = $1`,
			id,
		).Scan(&k.ID, &k.Provider, &k.Label, &k.APIKey, &k.Enabled, &k.Priority)
		if errors.Is(err, pgx.ErrNoRows) {
			return providerKeySecret{}, sql.ErrNoRows
		}
		return k, err
	}

	var k providerKeySecret
	var enabled int
	err := s.db.sqlite.QueryRow(
		`SELECT id, provider, label, api_key, enabled, priority FROM provider_keys WHERE id = ?`,
		id,
	).Scan(&k.ID, &k.Provider, &k.Label, &k.APIKey, &enabled, &k.Priority)
	k.Enabled = enabled != 0
	return k, err
}

func (s *Store) CountProviderKeys() (int, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		var n int
		err := s.pg.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM provider_keys`).Scan(&n)
		return n, err
	}

	var n int
	err := s.db.sqlite.QueryRow(`SELECT COUNT(*) FROM provider_keys`).Scan(&n)
	return n, err
}

func (s *Store) UpdateProviderKey(id string, enabled *bool, label *string) error {
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		if enabled != nil && label != nil {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE provider_keys SET enabled = $1, label = $2, updated_at = $3 WHERE id = $4`, *enabled, strings.TrimSpace(*label), nowTime, id)
			return err
		}
		if enabled != nil {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE provider_keys SET enabled = $1, updated_at = $2 WHERE id = $3`, *enabled, nowTime, id)
			return err
		}
		if label != nil {
			_, err := s.pg.Pool().Exec(ctx, `UPDATE provider_keys SET label = $1, updated_at = $2 WHERE id = $3`, strings.TrimSpace(*label), nowTime, id)
			return err
		}
		return nil
	}

	if enabled != nil && label != nil {
		ev := 0
		if *enabled {
			ev = 1
		}
		_, err := s.db.sqlite.Exec(`UPDATE provider_keys SET enabled = ?, label = ?, updated_at = ? WHERE id = ?`, ev, strings.TrimSpace(*label), now, id)
		return err
	}
	if enabled != nil {
		ev := 0
		if *enabled {
			ev = 1
		}
		_, err := s.db.sqlite.Exec(`UPDATE provider_keys SET enabled = ?, updated_at = ? WHERE id = ?`, ev, now, id)
		return err
	}
	if label != nil {
		_, err := s.db.sqlite.Exec(`UPDATE provider_keys SET label = ?, updated_at = ? WHERE id = ?`, strings.TrimSpace(*label), now, id)
		return err
	}
	return nil
}

func (s *Store) MarkProviderKeyStatus(id, lastError, cooldownUntil string) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		_, _ = s.pg.Pool().Exec(
			ctx,
			`UPDATE provider_keys SET last_error = $1, cooldown_until = $2, updated_at = $3 WHERE id = $4`,
			lastError, cooldownUntil, time.Now().UTC(), id,
		)
		return
	}

	_, _ = s.db.sqlite.Exec(
		`UPDATE provider_keys SET last_error = ?, cooldown_until = ?, updated_at = ? WHERE id = ?`,
		lastError, cooldownUntil, nowISO(), id,
	)
}

func (s *Store) DeleteProviderKey(id string) error {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		tag, err := s.pg.Pool().Exec(ctx, `DELETE FROM provider_keys WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return sql.ErrNoRows
		}
		return nil
	}

	res, err := s.db.sqlite.Exec(`DELETE FROM provider_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func appSettingKeyForAgent(key string) string {
	if key == "agent_config" {
		return "agent_config"
	}
	return "agent_setting:" + key
}

func (s *Store) GetSetting(key string) (string, error) {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		raw, ok, err := s.pg.GetSettingRaw(ctx, appSettingKeyForAgent(key))
		if err != nil {
			return "", err
		}
		if !ok {
			return "", sql.ErrNoRows
		}
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, `"`) {
			var str string
			if json.Unmarshal(raw, &str) == nil {
				return str, nil
			}
		}
		return string(raw), nil
	}

	var val string
	err := s.db.sqlite.QueryRow(`SELECT value FROM agent_settings WHERE key = ?`, key).Scan(&val)
	return val, err
}

func (s *Store) SetSetting(key, val string) error {
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		trimmed := strings.TrimSpace(val)
		if json.Valid([]byte(trimmed)) {
			return s.pg.SetSetting(ctx, appSettingKeyForAgent(key), json.RawMessage(trimmed))
		}
		return s.pg.SetSetting(ctx, appSettingKeyForAgent(key), val)
	}

	_, err := s.db.sqlite.Exec(
		`INSERT INTO agent_settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, val, nowISO(),
	)
	return err
}

func (s *Store) UpsertAsyncJob(job AsyncJob) error {
	now := nowISO()
	if job.CreatedAt == "" {
		job.CreatedAt = now
	}
	if job.UpdatedAt == "" {
		job.UpdatedAt = now
	}

	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		_, err := s.pg.Pool().Exec(
			ctx,
			`INSERT INTO async_jobs (id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			 ON CONFLICT(id) DO UPDATE SET
				status = excluded.status,
				title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE async_jobs.title END,
				conversation_id = CASE WHEN excluded.conversation_id <> '' THEN excluded.conversation_id ELSE async_jobs.conversation_id END,
				summary = CASE WHEN excluded.summary <> '' THEN excluded.summary ELSE async_jobs.summary END,
				output = CASE WHEN excluded.output <> '' THEN excluded.output ELSE async_jobs.output END,
				error = excluded.error,
				updated_at = excluded.updated_at`,
			job.ID, job.SessionID, job.DeviceID, job.ToolName, job.ConversationID, job.Title, job.Status,
			job.Summary, job.Output, job.Error, parseTimeISO(job.CreatedAt), parseTimeISO(job.UpdatedAt),
		)
		return err
	}

	_, err := s.db.sqlite.Exec(
		`INSERT INTO async_jobs (id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			title = CASE WHEN excluded.title != '' THEN excluded.title ELSE async_jobs.title END,
			conversation_id = CASE WHEN excluded.conversation_id != '' THEN excluded.conversation_id ELSE async_jobs.conversation_id END,
			summary = CASE WHEN excluded.summary != '' THEN excluded.summary ELSE async_jobs.summary END,
			output = CASE WHEN excluded.output != '' THEN excluded.output ELSE async_jobs.output END,
			error = excluded.error,
			updated_at = excluded.updated_at`,
		job.ID, job.SessionID, job.DeviceID, job.ToolName, job.ConversationID, job.Title, job.Status, job.Summary, job.Output, job.Error, job.CreatedAt, job.UpdatedAt,
	)
	return err
}

func (s *Store) ListAsyncJobs(sessionID string, limit int) ([]AsyncJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if s.pg != nil {
		ctx, cancel := s.pgCtx()
		defer cancel()
		var rows pgx.Rows
		var err error
		if sessionID != "" {
			rows, err = s.pg.Pool().Query(
				ctx,
				`SELECT id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at
				 FROM async_jobs WHERE session_id = $1 ORDER BY updated_at DESC LIMIT $2`,
				sessionID, limit,
			)
		} else {
			rows, err = s.pg.Pool().Query(
				ctx,
				`SELECT id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at
				 FROM async_jobs ORDER BY updated_at DESC LIMIT $1`,
				limit,
			)
		}
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		out := make([]AsyncJob, 0)
		for rows.Next() {
			var j AsyncJob
			var createdAt, updatedAt time.Time
			if err := rows.Scan(&j.ID, &j.SessionID, &j.DeviceID, &j.ToolName, &j.ConversationID, &j.Title, &j.Status, &j.Summary, &j.Output, &j.Error, &createdAt, &updatedAt); err != nil {
				return nil, err
			}
			j.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
			j.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
			out = append(out, j)
		}
		return out, rows.Err()
	}

	var rows *sql.Rows
	var err error
	if sessionID != "" {
		rows, err = s.db.sqlite.Query(
			`SELECT id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at
			 FROM async_jobs WHERE session_id = ? ORDER BY updated_at DESC LIMIT ?`,
			sessionID, limit,
		)
	} else {
		rows, err = s.db.sqlite.Query(
			`SELECT id, session_id, device_id, tool_name, conversation_id, title, status, summary, output, error, created_at, updated_at
			 FROM async_jobs ORDER BY updated_at DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AsyncJob, 0)
	for rows.Next() {
		var j AsyncJob
		if err := rows.Scan(&j.ID, &j.SessionID, &j.DeviceID, &j.ToolName, &j.ConversationID, &j.Title, &j.Status, &j.Summary, &j.Output, &j.Error, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

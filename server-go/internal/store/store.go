// Package store is the SQLite persistence layer, ported from the TypeScript
// database.ts. It uses the pure-Go modernc.org/sqlite driver so the compiled
// host is a fully static binary with no cgo or Node dependency.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

const dismissalThreshold = 3

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// Serialize access; SQLite + a single connection avoids SQLITE_BUSY while
	// still allowing the host to field concurrent requests safely.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}

	s := &Store{db: db}
	if err := s.initSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initSchema() error {
	_, err := s.db.Exec(`
    CREATE TABLE IF NOT EXISTS documents (
      doc_id TEXT PRIMARY KEY,
      title TEXT,
      target_tone TEXT,
      last_result TEXT,
      last_analyzed_at TEXT,
      analysis_count INTEGER DEFAULT 0
    );

    CREATE TABLE IF NOT EXISTS analysis_history (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      doc_id TEXT NOT NULL REFERENCES documents(doc_id),
      timestamp TEXT NOT NULL,
      suggestion_count INTEGER,
      tone TEXT,
      readability_score REAL,
      flesch_score REAL,
      publish_ready INTEGER DEFAULT 0,
      model TEXT,
      prompt_version TEXT DEFAULT 'v1'
    );

    CREATE TABLE IF NOT EXISTS analysis_category_counts (
      analysis_id INTEGER NOT NULL REFERENCES analysis_history(id),
      category TEXT NOT NULL,
      count INTEGER NOT NULL,
      PRIMARY KEY (analysis_id, category)
    );

    CREATE TABLE IF NOT EXISTS suggestion_actions (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      doc_id TEXT NOT NULL REFERENCES documents(doc_id),
      analysis_id INTEGER REFERENCES analysis_history(id),
      timestamp TEXT NOT NULL,
      category TEXT,
      severity TEXT,
      original_text TEXT,
      replacement TEXT,
      action TEXT NOT NULL CHECK (action IN ('accepted', 'dismissed')),
      source TEXT DEFAULT 'analyze' CHECK (source IN ('analyze', 'chat'))
    );

    CREATE TABLE IF NOT EXISTS chat_history (
      id INTEGER PRIMARY KEY AUTOINCREMENT,
      doc_id TEXT NOT NULL REFERENCES documents(doc_id),
      conversation_id TEXT NOT NULL,
      timestamp TEXT NOT NULL,
      role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
      content TEXT NOT NULL
    );

    CREATE INDEX IF NOT EXISTS idx_analysis_doc_time ON analysis_history(doc_id, timestamp);
    CREATE INDEX IF NOT EXISTS idx_suggestion_doc_time ON suggestion_actions(doc_id, timestamp);
    CREATE INDEX IF NOT EXISTS idx_chat_doc_conv ON chat_history(doc_id, conversation_id, timestamp);
  `)
	return err
}

func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func (s *Store) Close() error { return s.db.Close() }

// --- Documents ---

func (s *Store) UpsertDocument(docID string, title *string) error {
	var t any
	if title != nil {
		t = *title
	}
	_, err := s.db.Exec(`
		INSERT INTO documents (doc_id, title) VALUES (?, ?)
		ON CONFLICT(doc_id) DO UPDATE SET title = COALESCE(?, title)`,
		docID, t, t)
	return err
}

func (s *Store) GetTargetTone(docID string) (*string, error) {
	var tone sql.NullString
	err := s.db.QueryRow("SELECT target_tone FROM documents WHERE doc_id = ?", docID).Scan(&tone)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !tone.Valid {
		return nil, nil
	}
	return &tone.String, nil
}

func (s *Store) SetTargetTone(docID string, tone *string) error {
	if _, err := s.db.Exec(
		"INSERT INTO documents (doc_id) VALUES (?) ON CONFLICT(doc_id) DO NOTHING", docID,
	); err != nil {
		return err
	}
	var t any
	if tone != nil {
		t = *tone
	}
	_, err := s.db.Exec("UPDATE documents SET target_tone = ? WHERE doc_id = ?", t, docID)
	return err
}

func (s *Store) SaveLastResult(docID string, resultJSON string) error {
	_, err := s.db.Exec("UPDATE documents SET last_result = ? WHERE doc_id = ?", resultJSON, docID)
	return err
}

func (s *Store) GetLastResult(docID string) (json.RawMessage, error) {
	var raw sql.NullString
	err := s.db.QueryRow("SELECT last_result FROM documents WHERE doc_id = ?", docID).Scan(&raw)
	if err == sql.ErrNoRows || !raw.Valid || raw.String == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !json.Valid([]byte(raw.String)) {
		return nil, nil
	}
	return json.RawMessage(raw.String), nil
}

// RemoveSuggestionFromLastResult atomically drops the suggestion with the given
// id from the document's stored analysis result. Accepted/dismissed suggestions
// must not reappear when the panel reloads and re-fetches last_result. The
// read-modify-write runs in a single transaction so concurrent actions on the
// same doc can't clobber each other's edits. Missing docs/results or ids are a
// no-op (nil error).
func (s *Store) RemoveSuggestionFromLastResult(docID, suggestionID string) error {
	if docID == "" || suggestionID == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var raw sql.NullString
	err = tx.QueryRow("SELECT last_result FROM documents WHERE doc_id = ?", docID).Scan(&raw)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if !raw.Valid || raw.String == "" {
		return nil
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(raw.String), &result); err != nil {
		return nil // malformed stored result: leave it untouched
	}
	arr, ok := result["suggestions"].([]any)
	if !ok {
		return nil
	}
	kept := make([]any, 0, len(arr))
	removed := false
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			if id, _ := m["id"].(string); id == suggestionID {
				removed = true
				continue
			}
		}
		kept = append(kept, item)
	}
	if !removed {
		return nil
	}
	result["suggestions"] = kept
	updated, err := json.Marshal(result)
	if err != nil {
		return nil
	}
	if _, err := tx.Exec("UPDATE documents SET last_result = ? WHERE doc_id = ?", string(updated), docID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) GetAnalysisCount(docID string) (int, error) {
	var n int
	err := s.db.QueryRow("SELECT analysis_count FROM documents WHERE doc_id = ?", docID).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return n, err
}

type AnalysisData struct {
	SuggestionCount  int
	CategoryCounts   map[string]int
	Tone             string
	ReadabilityScore float64
	FleschScore      *float64
	PublishReady     bool
	Model            *string
}

func (s *Store) RecordAnalysis(docID string, data AnalysisData) (int64, error) {
	now := nowISO()
	if _, err := s.db.Exec(
		"UPDATE documents SET last_analyzed_at = ?, analysis_count = analysis_count + 1 WHERE doc_id = ?",
		now, docID,
	); err != nil {
		return 0, err
	}

	var flesch, model any
	if data.FleschScore != nil {
		flesch = *data.FleschScore
	}
	if data.Model != nil {
		model = *data.Model
	}
	res, err := s.db.Exec(`
		INSERT INTO analysis_history (doc_id, timestamp, suggestion_count, tone, readability_score, flesch_score, publish_ready, model)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		docID, now, data.SuggestionCount, data.Tone, data.ReadabilityScore, flesch, boolToInt(data.PublishReady), model)
	if err != nil {
		return 0, err
	}
	analysisID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for cat, count := range data.CategoryCounts {
		if _, err := s.db.Exec(
			"INSERT INTO analysis_category_counts (analysis_id, category, count) VALUES (?, ?, ?)",
			analysisID, cat, count,
		); err != nil {
			return 0, err
		}
	}
	return analysisID, nil
}

type SuggestionAction struct {
	DocID        string
	AnalysisID   *int64
	Category     string
	Severity     string
	OriginalText string
	Replacement  string
	Action       string
	Source       string
}

func (s *Store) RecordSuggestionAction(a SuggestionAction) error {
	var analysisID any
	if a.AnalysisID != nil {
		analysisID = *a.AnalysisID
	}
	source := a.Source
	if source == "" {
		source = "analyze"
	}
	_, err := s.db.Exec(`
		INSERT INTO suggestion_actions (doc_id, analysis_id, timestamp, category, severity, original_text, replacement, action, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.DocID, analysisID, nowISO(), a.Category, a.Severity, a.OriginalText, a.Replacement, a.Action, source)
	return err
}

// --- Chat ---

type ChatMessage struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

func (s *Store) SaveChatMessage(docID, conversationID, role, content string) error {
	_, err := s.db.Exec(`
		INSERT INTO chat_history (doc_id, conversation_id, timestamp, role, content)
		VALUES (?, ?, ?, ?, ?)`,
		docID, conversationID, nowISO(), role, content)
	return err
}

func (s *Store) GetChatHistory(docID, conversationID string, limit int) ([]ChatMessage, error) {
	rows, err := s.db.Query(`
		SELECT role, content, timestamp FROM chat_history
		WHERE doc_id = ? AND conversation_id = ?
		ORDER BY timestamp DESC LIMIT ?`, docID, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []ChatMessage
	for rows.Next() {
		var m ChatMessage
		if err := rows.Scan(&m.Role, &m.Content, &m.Timestamp); err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	// Query is DESC; reverse to chronological order to match the TS behavior.
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, rows.Err()
}

// DeleteConversation removes all stored messages for a single chat conversation,
// so "clear conversation" purges its history without touching other
// conversations or document memory. Missing ids are a safe no-op.
func (s *Store) DeleteConversation(docID, conversationID string) error {
	if docID == "" || conversationID == "" {
		return nil
	}
	_, err := s.db.Exec(
		"DELETE FROM chat_history WHERE doc_id = ? AND conversation_id = ?",
		docID, conversationID)
	return err
}

// --- Learned preferences ---

func (s *Store) GetUserPreferences() ([]string, error) {
	rows, err := s.db.Query(`
		SELECT category, original_text, COUNT(*) as cnt
		FROM suggestion_actions
		WHERE action = 'dismissed' AND category IN ('tone', 'style', 'clarity', 'conciseness')
		GROUP BY category, original_text
		HAVING cnt >= ?
		ORDER BY cnt DESC
		LIMIT 10`, dismissalThreshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var prefs []string
	for rows.Next() {
		var category, original string
		var cnt int
		if err := rows.Scan(&category, &original, &cnt); err != nil {
			return nil, err
		}
		prefs = append(prefs, fmt.Sprintf(
			"User has repeatedly dismissed %s suggestions about %q (%d times) — skip similar suggestions.",
			category, truncate(original, 50), cnt))
	}
	return prefs, rows.Err()
}

type MemoryPreference struct {
	Category   string `json:"category"`
	Pattern    string `json:"pattern"`
	Dismissals int    `json:"dismissals"`
}

type CategoryCount struct {
	Category string `json:"category"`
	Cnt      int    `json:"cnt"`
}

type MemorySummary struct {
	Preferences            []MemoryPreference `json:"preferences"`
	AcceptedPatterns       []CategoryCount    `json:"acceptedPatterns"`
	TotalSuggestionActions int                `json:"totalSuggestionActions"`
	TotalChatMessages      int                `json:"totalChatMessages"`
	TotalConversations     int                `json:"totalConversations"`
	TotalAnalyses          int                `json:"totalAnalyses"`
}

func (s *Store) GetMemorySummary() (*MemorySummary, error) {
	out := &MemorySummary{
		Preferences:      []MemoryPreference{},
		AcceptedPatterns: []CategoryCount{},
	}

	rows, err := s.db.Query(`
		SELECT category, original_text, COUNT(*) as cnt
		FROM suggestion_actions
		WHERE action = 'dismissed' AND category IN ('tone', 'style', 'clarity', 'conciseness')
		GROUP BY category, original_text
		HAVING cnt >= ?
		ORDER BY cnt DESC LIMIT 10`, dismissalThreshold)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var category, original string
		var cnt int
		if err := rows.Scan(&category, &original, &cnt); err != nil {
			rows.Close()
			return nil, err
		}
		out.Preferences = append(out.Preferences, MemoryPreference{
			Category: category, Pattern: truncate(original, 80), Dismissals: cnt,
		})
	}
	rows.Close()

	accRows, err := s.db.Query(`
		SELECT category, COUNT(*) as cnt FROM suggestion_actions
		WHERE action = 'accepted' GROUP BY category ORDER BY cnt DESC`)
	if err != nil {
		return nil, err
	}
	for accRows.Next() {
		var c CategoryCount
		if err := accRows.Scan(&c.Category, &c.Cnt); err != nil {
			accRows.Close()
			return nil, err
		}
		out.AcceptedPatterns = append(out.AcceptedPatterns, c)
	}
	accRows.Close()

	out.TotalSuggestionActions = s.count("SELECT COUNT(*) FROM suggestion_actions")
	out.TotalChatMessages = s.count("SELECT COUNT(*) FROM chat_history")
	out.TotalConversations = s.count("SELECT COUNT(DISTINCT conversation_id) FROM chat_history")
	out.TotalAnalyses = s.count("SELECT COUNT(*) FROM analysis_history")
	return out, nil
}

func (s *Store) ClearMemory() error {
	for _, stmt := range []string{
		"DELETE FROM chat_history",
		"DELETE FROM suggestion_actions",
		"DELETE FROM analysis_category_counts",
		"DELETE FROM analysis_history",
		"DELETE FROM documents",
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ClearDocumentMemory(docID string) error {
	stmts := []string{
		"DELETE FROM chat_history WHERE doc_id = ?",
		"DELETE FROM suggestion_actions WHERE doc_id = ?",
		"DELETE FROM analysis_category_counts WHERE analysis_id IN (SELECT id FROM analysis_history WHERE doc_id = ?)",
		"DELETE FROM analysis_history WHERE doc_id = ?",
		"DELETE FROM documents WHERE doc_id = ?",
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt, docID); err != nil {
			return err
		}
	}
	return nil
}

// --- helpers ---

func (s *Store) count(query string, args ...any) int {
	var n int
	_ = s.db.QueryRow(query, args...).Scan(&n)
	return n
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

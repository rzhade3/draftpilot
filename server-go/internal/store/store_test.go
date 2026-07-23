package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRemoveSuggestionFromLastResult(t *testing.T) {
	s := newTestStore(t)
	const docID = "doc1"
	if err := s.UpsertDocument(docID, nil); err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}
	result := `{"suggestions":[{"id":"s0","originalText":"a"},{"id":"s1","originalText":"b"},{"id":"s2","originalText":"c"}]}`
	if err := s.SaveLastResult(docID, result); err != nil {
		t.Fatalf("SaveLastResult: %v", err)
	}

	if err := s.RemoveSuggestionFromLastResult(docID, "s1"); err != nil {
		t.Fatalf("RemoveSuggestionFromLastResult: %v", err)
	}

	raw, err := s.GetLastResult(docID)
	if err != nil {
		t.Fatalf("GetLastResult: %v", err)
	}
	got := string(raw)
	if strings.Contains(got, `"id":"s1"`) {
		t.Fatalf("expected s1 to be pruned, got %s", got)
	}
	for _, id := range []string{`"id":"s0"`, `"id":"s2"`} {
		if !strings.Contains(got, id) {
			t.Fatalf("expected %s to remain, got %s", id, got)
		}
	}
}

func TestRemoveSuggestionFromLastResultNoops(t *testing.T) {
	s := newTestStore(t)
	const docID = "doc1"

	// No document row yet: safe no-op.
	if err := s.RemoveSuggestionFromLastResult(docID, "s0"); err != nil {
		t.Fatalf("missing doc should be no-op, got %v", err)
	}

	if err := s.UpsertDocument(docID, nil); err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}
	result := `{"suggestions":[{"id":"s0"}]}`
	if err := s.SaveLastResult(docID, result); err != nil {
		t.Fatalf("SaveLastResult: %v", err)
	}

	// Unknown id: leaves result unchanged.
	if err := s.RemoveSuggestionFromLastResult(docID, "nope"); err != nil {
		t.Fatalf("unknown id should be no-op, got %v", err)
	}
	raw, err := s.GetLastResult(docID)
	if err != nil {
		t.Fatalf("GetLastResult: %v", err)
	}
	if !strings.Contains(string(raw), `"id":"s0"`) {
		t.Fatalf("expected s0 to remain untouched, got %s", string(raw))
	}

	// Empty ids: no-op.
	if err := s.RemoveSuggestionFromLastResult("", "s0"); err != nil {
		t.Fatalf("empty docID should be no-op, got %v", err)
	}
	if err := s.RemoveSuggestionFromLastResult(docID, ""); err != nil {
		t.Fatalf("empty suggestionID should be no-op, got %v", err)
	}
}

func TestDeleteConversation(t *testing.T) {
	s := newTestStore(t)
	const docID = "doc1"
	if err := s.UpsertDocument(docID, nil); err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}
	// Two separate conversations on the same doc.
	for _, m := range []struct{ conv, role, content string }{
		{"convA", "user", "hello A"},
		{"convA", "assistant", "hi A"},
		{"convB", "user", "hello B"},
	} {
		if err := s.SaveChatMessage(docID, m.conv, m.role, m.content); err != nil {
			t.Fatalf("SaveChatMessage: %v", err)
		}
	}

	if err := s.DeleteConversation(docID, "convA"); err != nil {
		t.Fatalf("DeleteConversation: %v", err)
	}

	if got, _ := s.GetChatHistory(docID, "convA", 50); len(got) != 0 {
		t.Fatalf("expected convA cleared, got %d messages", len(got))
	}
	if got, _ := s.GetChatHistory(docID, "convB", 50); len(got) != 1 {
		t.Fatalf("expected convB untouched (1 message), got %d", len(got))
	}

	// Empty ids are a safe no-op.
	if err := s.DeleteConversation("", "convB"); err != nil {
		t.Fatalf("empty docID should be no-op, got %v", err)
	}
	if err := s.DeleteConversation(docID, ""); err != nil {
		t.Fatalf("empty conversationID should be no-op, got %v", err)
	}
	if got, _ := s.GetChatHistory(docID, "convB", 50); len(got) != 1 {
		t.Fatalf("no-op deletes should leave convB intact, got %d", len(got))
	}
}

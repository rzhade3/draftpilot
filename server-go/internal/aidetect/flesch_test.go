package aidetect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestFleschMatchesGoldenVectors locks the Go Flesch port to the authoritative
// vectors generated from extension/sidepanel.js. If the JS implementation
// changes, regenerate testdata/flesch_vectors.json and this test enforces that
// the Go port is updated to match — preventing silent drift between the two.
func TestFleschMatchesGoldenVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "flesch_vectors.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var vectors []struct {
		Text   string `json:"text"`
		Flesch int    `json:"flesch"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(vectors) == 0 {
		t.Fatal("fixture is empty")
	}
	for _, v := range vectors {
		if got := fleschScore(v.Text); got != v.Flesch {
			t.Errorf("fleschScore(%q) = %d, want %d", v.Text, got, v.Flesch)
		}
	}
}

package aidetect

import (
	"context"
	"strings"
	"testing"
)

// aiSample exhibits the statistical hallmarks a modern detector should catch:
// near-uniform sentence lengths, repeated openers, high word/phrase repetition,
// low lexical diversity, and no contractions — NOT merely "AI buzzwords".
const aiSample = "The system processes the data and stores the final results. " +
	"The system analyzes the data and reports the final results. " +
	"The system validates the data and confirms the final results. " +
	"The system monitors the data and tracks the final results. " +
	"The system reviews the data and records the final results."

const humanSample = "I woke up late again. The coffee? Cold, bitter, kind of disgusting — " +
	"but I drank it because there wasn't time to brew another pot before the bus left. " +
	"My cat stared me down from the windowsill, demanding breakfast with the quiet menace " +
	"only a small furry tyrant can muster. I gave in, obviously. She always wins these standoffs."

func TestDetectHumanSample(t *testing.T) {
	got, err := New(DefaultOptions()).Detect(context.Background(), humanSample)
	if err != nil {
		t.Fatal(err)
	}
	if got.Score >= 50 {
		t.Errorf("human sample scored %d (expected <50); reasons: %v", got.Score, got.Reasons)
	}
	if got.IsAIGenerated {
		t.Errorf("human sample should not be flagged AI-generated")
	}
	if got.Method != "heuristic-logistic" || got.ModelVersion != "v1" {
		t.Errorf("unexpected method/version: %q/%q", got.Method, got.ModelVersion)
	}
	if got.Segments == nil || len(got.Segments) != 0 {
		t.Errorf("segments should be present and empty in Phase 1")
	}
	if len(got.Features) == 0 {
		t.Errorf("features should be populated")
	}
}

func TestDetectAISample(t *testing.T) {
	got, err := New(DefaultOptions()).Detect(context.Background(), aiSample)
	if err != nil {
		t.Fatal(err)
	}
	if got.Score < 50 {
		t.Errorf("AI sample scored %d (expected >=50); reasons: %v", got.Score, got.Reasons)
	}
	if !got.IsAIGenerated {
		t.Errorf("AI sample should be flagged AI-generated")
	}
	if len(got.Reasons) == 0 {
		t.Errorf("expected explanatory reasons")
	}
}

func TestDetectSeparation(t *testing.T) {
	d := New(DefaultOptions())
	human, _ := d.Detect(context.Background(), humanSample)
	ai, _ := d.Detect(context.Background(), aiSample)
	if ai.Score <= human.Score {
		t.Errorf("AI score (%d) should exceed human score (%d)", ai.Score, human.Score)
	}
}

func TestDetectShortTextAbstains(t *testing.T) {
	got, err := New(DefaultOptions()).Detect(context.Background(), "Hello there. How are you?")
	if err != nil {
		t.Fatal(err)
	}
	if !got.LowConfidence {
		t.Errorf("short text should be low-confidence")
	}
	if got.IsAIGenerated {
		t.Errorf("short text should never be asserted as AI-generated")
	}
	found := false
	for _, c := range got.Reasons {
		if c == ReasonLowConfidenceShort {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a low-confidence short-text reason code, got: %v", got.Reasons)
	}
}

func TestDetectEmptyIsHandledByCaller(t *testing.T) {
	// Detector itself is defensive on empty input (the handler rejects it first).
	got, err := New(DefaultOptions()).Detect(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Score < 0 || got.Score > 100 {
		t.Errorf("score out of range on empty input: %d", got.Score)
	}
}

func TestCustomTellPhrasesOption(t *testing.T) {
	opts := DefaultOptions()
	opts.TellPhrases = []string{"zzz-marker"}
	d := New(opts)
	withMarker := strings.Repeat("This is a normal enough sentence about things. ", 6) + "zzz-marker zzz-marker zzz-marker."
	got, _ := d.Detect(context.Background(), withMarker)
	if got.Features["tell_phrase_rate"] == 0 {
		t.Errorf("custom tell-phrase list should register hits")
	}
}

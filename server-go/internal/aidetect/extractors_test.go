package aidetect

import (
	"math"
	"testing"
)

func TestBurstinessUniformVsVaried(t *testing.T) {
	uniform := NewDocument("one two three four. one two three four. one two three four.")
	varied := NewDocument("Hi. This particular sentence is considerably longer than the two around it. Ok.")

	bu := burstinessExtractor{}.Extract(uniform)["burstiness"]
	bv := burstinessExtractor{}.Extract(varied)["burstiness"]

	if bu != 0 {
		t.Errorf("uniform sentences should have ~0 burstiness, got %f", bu)
	}
	if bv <= bu {
		t.Errorf("varied (%f) should exceed uniform (%f) burstiness", bv, bu)
	}
}

func TestRepeatedOpeners(t *testing.T) {
	// Repeated single-word opener (anaphora) → intentionally NOT flagged, since
	// it's a legitimate human rhetorical device and too false-positive-prone.
	uniRepeat := NewDocument("However the plan changed. However nobody noticed. However it worked out anyway.").SentenceWords
	if got := repeatedOpeners(uniRepeat); got != 0 {
		t.Errorf("repeated single-word opener should NOT be flagged, got %f", got)
	}

	// Common determiner openers with differing continuations → NOT penalized.
	commonStart := NewDocument("The dog barked loudly. The weather turned cold. The meeting ran long.").SentenceWords
	if got := repeatedOpeners(commonStart); got != 0 {
		t.Errorf("differing bigram openers should not count, got %f", got)
	}

	// Repeated opening bigram → detected.
	biRepeat := NewDocument("The system runs. The system stops. The system waits.").SentenceWords
	if got := repeatedOpeners(biRepeat); got == 0 {
		t.Errorf("repeated bigram opener should be detected, got %f", got)
	}

	// Varied openers → no repetition.
	varied := NewDocument("Rain fell hard. Birds scattered quickly. Somewhere a door slammed shut.").SentenceWords
	if got := repeatedOpeners(varied); got != 0 {
		t.Errorf("varied openers should score 0, got %f", got)
	}
}

func TestDuplicateTrigramRate(t *testing.T) {
	repetitive := []string{"the", "cat", "ran", "the", "cat", "ran", "the", "cat", "ran"}
	diverse := []string{"a", "b", "c", "d", "e", "f", "g", "h"}

	if r := duplicateTrigramRate(repetitive); r <= 0.4 {
		t.Errorf("repetitive text should have high duplicate-trigram rate, got %f", r)
	}
	if r := duplicateTrigramRate(diverse); r != 0 {
		t.Errorf("all-unique trigrams should score 0, got %f", r)
	}
}

func TestJaccard(t *testing.T) {
	a := map[string]struct{}{"x": {}, "y": {}}
	b := map[string]struct{}{"y": {}, "z": {}}
	if got := jaccard(a, b); math.Abs(got-1.0/3.0) > 1e-9 {
		t.Errorf("jaccard = %f, want 1/3", got)
	}
	if got := jaccard(a, a); got != 1 {
		t.Errorf("identical sets should have jaccard 1, got %f", got)
	}
}

func TestWindowedTTR(t *testing.T) {
	allUnique := []string{"a", "b", "c", "d"}
	allSame := []string{"a", "a", "a", "a"}
	if got := windowedTTR(allUnique, 200); got != 1 {
		t.Errorf("all-unique TTR should be 1, got %f", got)
	}
	if got := windowedTTR(allSame, 200); got != 0.25 {
		t.Errorf("four identical tokens TTR should be 0.25, got %f", got)
	}
}

func TestMTLDMonotonic(t *testing.T) {
	repetitive := make([]string, 60)
	for i := range repetitive {
		repetitive[i] = []string{"the", "cat"}[i%2]
	}
	diverse := make([]string, 60)
	for i := range diverse {
		diverse[i] = string(rune('a' + i%26))
	}
	if mtld(diverse) <= mtld(repetitive) {
		t.Errorf("diverse MTLD (%f) should exceed repetitive (%f)", mtld(diverse), mtld(repetitive))
	}
}

func TestStyleContractionAndParagraphs(t *testing.T) {
	// Contractions present, uneven paragraphs.
	human := NewDocument("I can't believe it's already done.\n\nReally, though? Wow, that was quick and unexpected and genuinely surprising to everyone involved.")
	f := styleExtractor{}.Extract(human)
	if f["contraction_rate"] == 0 {
		t.Errorf("expected non-zero contraction rate for text with contractions")
	}
}

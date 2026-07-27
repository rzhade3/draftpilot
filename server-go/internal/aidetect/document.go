// Package aidetect implements a local, in-process AI-text-likelihood detector.
//
// The detector is a calibrated statistical ensemble with three seams so future
// phases drop in without rewrites:
//
//  1. Extractors turn a Document into named numeric features.
//  2. A Scorer combines features into a calibrated probability.
//  3. A Detector orchestrates extraction + scoring into a Result.
//
// Phase 1 is entirely in-process and deterministic: no network egress, no
// external models. A stubbed RemoteScorer reserves the Phase-2 seam.
package aidetect

import (
	"regexp"
	"strings"
)

var (
	wordRe      = regexp.MustCompile(`[A-Za-z']+`)
	sentenceRe  = regexp.MustCompile(`[.!?]+`)
	paragraphRe = regexp.MustCompile(`\n\s*\n`)
)

// Document holds the raw text alongside tokenizations computed once and shared
// by every extractor, avoiding repeated splitting.
type Document struct {
	Raw        string
	Words      []string // lowercased [A-Za-z']+ tokens, in order
	Sentences  []string // trimmed, non-empty sentences
	Paragraphs []string // trimmed, non-empty paragraphs

	// SentenceWords holds the lowercased [A-Za-z']+ tokens of each sentence,
	// index-aligned with Sentences. Computed once here so sentence-level
	// extractors (burstiness, repetition) never re-run the tokenizer.
	SentenceWords [][]string
	// ParagraphWordCounts is the word count of each paragraph, index-aligned
	// with Paragraphs, so the style extractor need not re-tokenize.
	ParagraphWordCounts []int
}

// NewDocument tokenizes text a single time.
func NewDocument(text string) *Document {
	sentences := splitNonEmpty(sentenceRe, text)
	paragraphs := splitNonEmpty(paragraphRe, text)
	return &Document{
		Raw:                 text,
		Words:               extractWords(text),
		Sentences:           sentences,
		Paragraphs:          paragraphs,
		SentenceWords:       tokenizeEach(sentences),
		ParagraphWordCounts: wordCounts(paragraphs),
	}
}

// tokenizeEach returns the lowercased word tokens of each segment.
func tokenizeEach(segments []string) [][]string {
	out := make([][]string, len(segments))
	for i, s := range segments {
		out[i] = extractWords(s)
	}
	return out
}

// wordCounts returns the word count of each segment.
func wordCounts(segments []string) []int {
	out := make([]int, len(segments))
	for i, s := range segments {
		out[i] = len(wordRe.FindAllString(s, -1))
	}
	return out
}

func extractWords(text string) []string {
	raw := wordRe.FindAllString(text, -1)
	out := make([]string, len(raw))
	for i, w := range raw {
		out[i] = strings.ToLower(w)
	}
	return out
}

// splitNonEmpty splits text on re and returns trimmed, non-empty pieces.
func splitNonEmpty(re *regexp.Regexp, text string) []string {
	parts := re.Split(text, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

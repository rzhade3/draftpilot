package aidetect

import (
	"math"
	"regexp"
	"strings"
)

// This file is a faithful Go port of calculateFlesch/countSyllables in
// extension/sidepanel.js. It is intentionally kept algorithmically identical so
// the shared golden-vector fixture (testdata/flesch_vectors.json) passes in both
// the Go and JS test suites, preventing the two implementations from drifting.
//
// NOTE: the client-side UI Flesch remains the user-visible metric. This copy is
// a detector-internal feature only; because the same Go code runs at fit-time
// and inference-time, there is no train/serve skew.

var (
	syllStripSuffix = regexp.MustCompile(`(?:[^laeiouy]es|ed|[^laeiouy]e)$`)
	syllLeadingY    = regexp.MustCompile(`^y`)
	syllVowelGroups = regexp.MustCompile(`[aeiouy]{1,2}`)
	syllNonAZ       = regexp.MustCompile(`[^a-z]`)
	whitespaceRe    = regexp.MustCompile(`\s+`)
	hasLetterRe     = regexp.MustCompile(`[a-zA-Z]`)
)

// countSyllables mirrors the JS heuristic in sidepanel.js.
func countSyllables(word string) int {
	word = syllNonAZ.ReplaceAllString(strings.ToLower(word), "")
	if word == "" {
		return 0
	}
	if len(word) <= 3 {
		return 1
	}
	word = syllStripSuffix.ReplaceAllString(word, "")
	word = syllLeadingY.ReplaceAllString(word, "")
	matches := syllVowelGroups.FindAllString(word, -1)
	if len(matches) == 0 {
		return 1
	}
	return len(matches)
}

// fleschScore returns the Flesch Reading Ease score clamped to [0,100], matching
// the JS implementation (which splits words on whitespace and keeps tokens that
// contain at least one letter).
func fleschScore(text string) int {
	sentences := splitNonEmpty(sentenceRe, text)

	var words []string
	for _, tok := range whitespaceRe.Split(text, -1) {
		if hasLetterRe.MatchString(tok) {
			words = append(words, tok)
		}
	}

	totalSyllables := 0
	for _, w := range words {
		totalSyllables += countSyllables(w)
	}

	numSentences := math.Max(float64(len(sentences)), 1)
	numWords := math.Max(float64(len(words)), 1)

	score := 206.835 - 1.015*(numWords/numSentences) - 84.6*(float64(totalSyllables)/numWords)
	clamped := math.Round(score)
	if clamped < 0 {
		clamped = 0
	} else if clamped > 100 {
		clamped = 100
	}
	return int(clamped)
}

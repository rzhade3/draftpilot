package aidetect

import (
	"math"
	"strings"
)

// --- shared statistics helpers ---

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// coeffVar returns the coefficient of variation (stdDev/mean), a length-
// independent measure of spread. Returns 0 for <2 samples or zero mean.
func coeffVar(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	m := mean(xs)
	if m == 0 {
		return 0
	}
	var v float64
	for _, x := range xs {
		v += (x - m) * (x - m)
	}
	v /= float64(len(xs))
	return math.Sqrt(v) / m
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

func sentenceWordCounts(d *Document) []float64 {
	counts := make([]float64, len(d.SentenceWords))
	for i, ws := range d.SentenceWords {
		counts[i] = float64(len(ws))
	}
	return counts
}

// --- burstiness ---

// burstinessExtractor measures variation in sentence length. Human writing
// mixes short and long sentences (high burstiness); LLM prose is unusually
// uniform (low burstiness).
type burstinessExtractor struct{}

func (burstinessExtractor) Name() string { return "burstiness" }
func (burstinessExtractor) Extract(d *Document) Features {
	return Features{"burstiness": clamp01(coeffVar(sentenceWordCounts(d)))}
}

// --- repetition ---

// repetitionExtractor captures templated phrasing: repeated sentence openers,
// duplicated trigrams, and overlap between adjacent sentences.
type repetitionExtractor struct{}

func (repetitionExtractor) Name() string { return "repetition" }
func (repetitionExtractor) Extract(d *Document) Features {
	return Features{
		"repeat_openers": repeatedOpeners(d.SentenceWords),
		"dup_trigram":    duplicateTrigramRate(d.Words),
		"adj_overlap":    adjacentOverlap(d.SentenceWords),
	}
}

// repeatedOpeners estimates how templated sentence openings are by counting
// repeated opening *bigrams* (e.g. "The system" ... "The system"). It
// deliberately ignores repeated single-word openers: those are far more prone to
// false positives, since anaphora (intentionally repeating an opening word) is a
// common, legitimate human rhetorical device, and no stoplist of "safe" openers
// is complete. Multi-word openers are a much stronger, lower-FP signal of
// machine-templated structure. Normalized by the number of eligible (>=2-word)
// sentences. Operates on the Document's pre-tokenized, lowercased SentenceWords.
func repeatedOpeners(sentenceWords [][]string) float64 {
	bi := map[[2]string]int{}
	eligible := 0
	for _, words := range sentenceWords {
		if len(words) < 2 {
			continue
		}
		eligible++
		bi[[2]string{words[0], words[1]}]++
	}
	if eligible < 2 {
		return 0
	}

	// Each occurrence of an opening bigram beyond the first counts as a repeat.
	repeats := 0
	for _, c := range bi {
		if c > 1 {
			repeats += c - 1
		}
	}
	return clamp01(float64(repeats) / float64(eligible))
}

func duplicateTrigramRate(words []string) float64 {
	if len(words) < 3 {
		return 0
	}
	total := len(words) - 2
	// [3]string keys are hashed natively by Go and reference the already-tokenized
	// words, avoiding a per-trigram string concatenation/allocation while staying
	// exact (no hash-collision risk).
	seen := make(map[[3]string]struct{}, total)
	for i := 0; i < total; i++ {
		seen[[3]string{words[i], words[i+1], words[i+2]}] = struct{}{}
	}
	return 1 - float64(len(seen))/float64(total)
}

func adjacentOverlap(sentenceWords [][]string) float64 {
	if len(sentenceWords) < 2 {
		return 0
	}
	sets := make([]map[string]struct{}, len(sentenceWords))
	for i, words := range sentenceWords {
		set := make(map[string]struct{}, len(words))
		for _, w := range words {
			set[w] = struct{}{}
		}
		sets[i] = set
	}
	jaccards := make([]float64, 0, len(sets)-1)
	for i := 0; i+1 < len(sets); i++ {
		jaccards = append(jaccards, jaccard(sets[i], sets[i+1]))
	}
	return mean(jaccards)
}

func jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for w := range a {
		if _, ok := b[w]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// --- lexical diversity ---

// lexicalExtractor measures vocabulary richness via a windowed type-token ratio
// and MTLD. Human text tends to be lexically less even than LLM text. Higher
// values indicate more human-like diversity.
type lexicalExtractor struct{}

func (lexicalExtractor) Name() string { return "lexical" }
func (lexicalExtractor) Extract(d *Document) Features {
	return Features{
		"lexical_ttr":  windowedTTR(d.Words, 200),
		"lexical_mtld": clamp01(mtld(d.Words) / 100),
	}
}

func windowedTTR(words []string, window int) float64 {
	n := len(words)
	if n == 0 {
		return 1
	}
	if n > window {
		words = words[:window]
		n = window
	}
	types := map[string]struct{}{}
	for _, w := range words {
		types[w] = struct{}{}
	}
	return float64(len(types)) / float64(n)
}

// mtld is the Measure of Textual Lexical Diversity, averaged over a forward and
// backward pass with the standard 0.72 TTR factor threshold.
func mtld(words []string) float64 {
	if len(words) < 10 {
		return 0
	}
	fwd := mtldPass(words)
	rev := make([]string, len(words))
	for i, w := range words {
		rev[len(words)-1-i] = w
	}
	return (fwd + mtldPass(rev)) / 2
}

func mtldPass(words []string) float64 {
	const threshold = 0.72
	factors := 0.0
	types := map[string]struct{}{}
	tokens := 0
	for _, w := range words {
		tokens++
		types[w] = struct{}{}
		ttr := float64(len(types)) / float64(tokens)
		if ttr <= threshold {
			factors++
			types = map[string]struct{}{}
			tokens = 0
		}
	}
	if tokens > 0 {
		ttr := float64(len(types)) / float64(tokens)
		factors += (1 - ttr) / (1 - threshold)
	}
	if factors == 0 {
		return float64(len(words))
	}
	return float64(len(words)) / factors
}

// --- style regularity ---

// styleExtractor captures punctuation habits, paragraph uniformity, and
// contraction frequency. LLM prose skews toward even paragraphs, characteristic
// punctuation, and few contractions.
type styleExtractor struct{}

func (styleExtractor) Name() string { return "style" }
func (styleExtractor) Extract(d *Document) Features {
	numWords := math.Max(float64(len(d.Words)), 1)

	emDash := float64(strings.Count(d.Raw, "—") + strings.Count(d.Raw, "--"))
	semicolon := float64(strings.Count(d.Raw, ";"))
	contractions := 0
	for _, w := range d.Words {
		if strings.Contains(w, "'") {
			contractions++
		}
	}

	paraCounts := make([]float64, len(d.ParagraphWordCounts))
	for i, c := range d.ParagraphWordCounts {
		paraCounts[i] = float64(c)
	}
	// Uniform paragraph lengths (low CV) skew AI, so invert the CV.
	paraUniformity := 0.0
	if len(paraCounts) >= 2 {
		paraUniformity = clamp01(1 - coeffVar(paraCounts))
	}

	return Features{
		"em_dash_rate":     clamp01(emDash / numWords * 100),
		"semicolon_rate":   clamp01(semicolon / numWords * 100),
		"contraction_rate": clamp01(float64(contractions) / numWords * 20),
		"para_uniformity":  paraUniformity,
	}
}

// --- readability ---

// readabilityExtractor exposes the internal Flesch score (0..1) as a feature.
type readabilityExtractor struct{}

func (readabilityExtractor) Name() string { return "readability" }
func (readabilityExtractor) Extract(d *Document) Features {
	return Features{"flesch_norm": float64(fleschScore(d.Raw)) / 100}
}

// --- tell-phrases ---

// aiTellPhrases are formulaic transitions/filler LLMs overuse. Matched as
// lowercased substrings.
//
// CAVEAT: this is a weak, auxiliary heuristic, NOT a primary detection signal.
// Modern AI detectors do not rely on fixed "tell-word" lists — they are easily
// evaded by paraphrasing and are a documented source of false positives that
// disproportionately flag non-native English writers and formal prose. It
// carries a deliberately small weight (see weights.go) and is configurable via
// Options.TellPhrases. Prefer the statistical/stylometric signals (burstiness,
// lexical diversity, repetition) and the future perplexity feature.
var aiTellPhrases = []string{
	"delve", "delving", "tapestry", "navigating the", "in the realm of",
	"it's important to note", "it is important to note", "it's worth noting",
	"it is worth noting", "moreover", "furthermore", "in conclusion",
	"in today's world", "ever-evolving", "ever-changing", "landscape of",
	"underscores", "a testament to", "plays a crucial role", "plays a vital role",
	"when it comes to", "at the end of the day", "unlock the",
	"harness the power", "in summary", "let's dive", "dive into",
}

// tellPhraseExtractor counts formulaic phrases, normalized per sentence.
type tellPhraseExtractor struct{}

func (tellPhraseExtractor) Name() string { return "tellphrases" }
func (tellPhraseExtractor) Extract(d *Document) Features {
	return Features{"tell_phrase_rate": tellPhraseRate(d, aiTellPhrases)}
}

// customTellPhraseExtractor uses a config-provided phrase list.
type customTellPhraseExtractor struct{ phrases []string }

func (customTellPhraseExtractor) Name() string { return "tellphrases" }
func (e customTellPhraseExtractor) Extract(d *Document) Features {
	return Features{"tell_phrase_rate": tellPhraseRate(d, e.phrases)}
}

func tellPhraseRate(d *Document, phrases []string) float64 {
	lower := strings.ToLower(d.Raw)
	hits := 0
	for _, p := range phrases {
		hits += strings.Count(lower, strings.ToLower(p))
	}
	denom := math.Max(float64(len(d.Sentences)), 1)
	return clamp01(float64(hits) / denom)
}

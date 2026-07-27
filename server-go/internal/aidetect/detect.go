package aidetect

import (
	"context"
	"math"
	"sort"
)

// Result is the additive, backward-compatible response the extension consumes.
// Existing fields (score, isAIGenerated, reasons, perplexity, burstiness) keep
// their meaning; the rest are additive and safe for older clients to ignore.
type Result struct {
	Score         int                `json:"score"`
	IsAIGenerated bool               `json:"isAIGenerated"`
	Reasons       []ReasonCode       `json:"reasonCodes"`
	Perplexity    float64            `json:"perplexity"`
	Burstiness    float64            `json:"burstiness"`
	Confidence    float64            `json:"confidence"`
	Features      map[string]float64 `json:"features"`
	Method        string             `json:"method"`
	ModelVersion  string             `json:"modelVersion"`
	LowConfidence bool               `json:"lowConfidence"`
	Segments      []Segment          `json:"segments"` // reserved for Phase 3
}

// Segment is reserved for future segment-level (Phase 3) detection so the
// response contract is forward-compatible. It is always empty in Phase 1.
type Segment struct {
	Start int     `json:"start"`
	End   int     `json:"end"`
	Score int     `json:"score"`
	Prob  float64 `json:"prob"`
}

// Options tune detector behavior; all are overridable via app config.
type Options struct {
	// AbstainMinWords: texts shorter than this are flagged low-confidence and
	// never asserted as AI-generated.
	AbstainMinWords int
	// AIThreshold: probability at/above which text is labeled AI-generated.
	// Chosen precision-first (default 0.6).
	AIThreshold float64
	// TellPhrases overrides the built-in formulaic-phrase list when non-empty.
	TellPhrases []string
}

// DefaultOptions returns the built-in Phase-1 configuration.
func DefaultOptions() Options {
	return Options{AbstainMinWords: 40, AIThreshold: 0.6}
}

// Detector produces an AI-likelihood Result for a piece of text.
type Detector interface {
	Detect(ctx context.Context, text string) (Result, error)
}

// HeuristicDetector is the in-process Phase-1 detector: local extractors + a
// local logistic scorer, with zero network egress.
type HeuristicDetector struct {
	extractors []Extractor
	scorer     Scorer
	opts       Options
}

// New builds the default in-process detector.
func New(opts Options) *HeuristicDetector {
	if opts.AbstainMinWords <= 0 {
		opts.AbstainMinWords = 40
	}
	if opts.AIThreshold <= 0 {
		opts.AIThreshold = 0.6
	}
	extractors := defaultExtractors()
	if len(opts.TellPhrases) > 0 {
		// Replace the tell-phrase extractor with a config-provided list.
		for i, e := range extractors {
			if _, ok := e.(tellPhraseExtractor); ok {
				extractors[i] = customTellPhraseExtractor{phrases: opts.TellPhrases}
			}
		}
	}
	return &HeuristicDetector{
		extractors: extractors,
		scorer:     newDefaultScorer(),
		opts:       opts,
	}
}

// Detect runs extraction + scoring. It never makes network calls.
func (d *HeuristicDetector) Detect(_ context.Context, text string) (Result, error) {
	doc := NewDocument(text)

	features := Features{}
	for _, e := range d.extractors {
		merge(features, e.Extract(doc))
	}

	prob, contrib := d.scorer.Score(features)

	numWords := len(doc.Words)
	lowConfidence := numWords < d.opts.AbstainMinWords

	confidence := 2 * math.Abs(prob-0.5)
	if lowConfidence && d.opts.AbstainMinWords > 0 {
		confidence *= float64(numWords) / float64(d.opts.AbstainMinWords)
	}
	confidence = clamp01(confidence)

	isAI := !lowConfidence && prob >= d.opts.AIThreshold

	return Result{
		Score:         int(math.Round(prob * 100)),
		IsAIGenerated: isAI,
		Reasons:       buildReasons(contrib, prob, lowConfidence),
		Perplexity:    0, // Phase 2
		Burstiness:    round2(features["burstiness"]),
		Confidence:    round2(confidence),
		Features:      roundedFeatures(features),
		Method:        "heuristic-logistic",
		ModelVersion:  d.scorer.Version(),
		LowConfidence: lowConfidence,
		Segments:      []Segment{},
	}, nil
}

// ReasonCode is a stable, locale-independent identifier for why the detector
// leaned the way it did. Codes are the public contract; the frontend maps each
// to localized display text. Codes are deliberately their own vocabulary,
// decoupled from internal feature keys, so signals can be reworded, merged, or
// split without breaking the wire format or the UI.
type ReasonCode string

const (
	ReasonUniformSentenceLength ReasonCode = "UNIFORM_SENTENCE_LENGTH"
	ReasonRepeatedOpeners       ReasonCode = "REPEATED_OPENERS"
	ReasonRepeatedTrigrams      ReasonCode = "REPEATED_TRIGRAMS"
	ReasonAdjacentOverlap       ReasonCode = "ADJACENT_SENTENCE_OVERLAP"
	ReasonLimitedVocabulary     ReasonCode = "LIMITED_VOCABULARY"
	ReasonLowLexicalDiversity   ReasonCode = "LOW_LEXICAL_DIVERSITY"
	ReasonHeavyEmDash           ReasonCode = "HEAVY_EM_DASH"
	ReasonFrequentSemicolons    ReasonCode = "FREQUENT_SEMICOLONS"
	ReasonFewContractions       ReasonCode = "FEW_CONTRACTIONS"
	ReasonUniformParagraphs     ReasonCode = "UNIFORM_PARAGRAPHS"
	ReasonGeneratedReadability  ReasonCode = "GENERATED_READABILITY"
	ReasonFormulaicPhrases      ReasonCode = "FORMULAIC_PHRASES"

	// Synthetic codes not tied to a single feature.
	ReasonHumanLikeVariation ReasonCode = "HUMAN_LIKE_VARIATION"
	ReasonWeakMixedSignals   ReasonCode = "WEAK_MIXED_SIGNALS"
	ReasonLowConfidenceShort ReasonCode = "LOW_CONFIDENCE_SHORT_TEXT"
)

// reasonCodeByFeature maps each scorer feature to the reason code emitted when
// that feature makes a positive (AI-leaning) contribution. Because contributions
// already fold in the weight sign, a positive contribution always means "this
// signal looks AI-like", regardless of the raw feature direction.
var reasonCodeByFeature = map[string]ReasonCode{
	"burstiness":       ReasonUniformSentenceLength,
	"repeat_openers":   ReasonRepeatedOpeners,
	"dup_trigram":      ReasonRepeatedTrigrams,
	"adj_overlap":      ReasonAdjacentOverlap,
	"lexical_ttr":      ReasonLimitedVocabulary,
	"lexical_mtld":     ReasonLowLexicalDiversity,
	"em_dash_rate":     ReasonHeavyEmDash,
	"semicolon_rate":   ReasonFrequentSemicolons,
	"contraction_rate": ReasonFewContractions,
	"para_uniformity":  ReasonUniformParagraphs,
	"flesch_norm":      ReasonGeneratedReadability,
	"tell_phrase_rate": ReasonFormulaicPhrases,
}

// buildReasons surfaces the top AI-pushing contributions as stable reason codes,
// generated from the same values the scorer used so explanations never drift
// from the score. The frontend is responsible for localizing each code.
func buildReasons(contrib map[string]float64, prob float64, lowConfidence bool) []ReasonCode {
	type kv struct {
		name string
		val  float64
	}
	var items []kv
	for name, c := range contrib {
		if c > 0.05 {
			items = append(items, kv{name, c})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].val > items[j].val })

	reasons := []ReasonCode{}
	for i, it := range items {
		if i >= 4 {
			break
		}
		if code, ok := reasonCodeByFeature[it.name]; ok {
			reasons = append(reasons, code)
		}
	}

	if len(reasons) == 0 {
		if prob < 0.5 {
			reasons = append(reasons, ReasonHumanLikeVariation)
		} else {
			reasons = append(reasons, ReasonWeakMixedSignals)
		}
	}
	if lowConfidence {
		reasons = append(reasons, ReasonLowConfidenceShort)
	}
	return reasons
}

func roundedFeatures(f Features) map[string]float64 {
	out := make(map[string]float64, len(f))
	for k, v := range f {
		out[k] = round2(v)
	}
	return out
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

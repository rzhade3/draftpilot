package aidetect

// Hand-set v1 logistic weights. These are chosen by judgment to be sign-correct
// and to separate typical human vs. LLM text; they are NOT fitted. A future
// offline harness (cmd/fit-detector) can replace these constants — plus populate
// standardization means/stds — without any code change.
//
// Sign convention: a POSITIVE weight means a larger feature value pushes the
// score toward "AI-generated"; a NEGATIVE weight pushes toward "human".
//
// Weighting rationale: the bulk of the signal comes from statistical/stylometric
// features (burstiness, lexical diversity, repetition, paragraph uniformity),
// which is what modern AI detectors actually rely on. tell_phrase_rate is
// deliberately a MINOR auxiliary signal — fixed "AI buzzword" lists are weak,
// trivially evaded by paraphrasing, and a known source of false positives that
// disproportionately flag non-native English speakers and formal registers.
// Treat any tell-phrase-driven output as advisory, not decisive.
var defaultCoef = map[string]float64{
	"burstiness":       -3.5, // uniform sentence lengths → AI
	"repeat_openers":   2.5,  // repeated sentence openers → AI
	"dup_trigram":      2.5,  // duplicated trigrams → AI
	"adj_overlap":      2.5,  // high adjacent-sentence overlap → AI
	"lexical_ttr":      -2.0, // high lexical diversity → human
	"lexical_mtld":     -1.5, // high MTLD → human
	"em_dash_rate":     1.0,  // heavy em-dash use → AI
	"semicolon_rate":   0.5,  // heavy semicolon use → weak AI
	"contraction_rate": -2.0, // contractions → human
	"para_uniformity":  2.0,  // uniform paragraph lengths → AI
	"flesch_norm":      0.2,  // weak signal
	"tell_phrase_rate": 0.8,  // formulaic filler → MINOR auxiliary (bias-prone; see note)
}

const (
	defaultBias        = 0.3
	defaultTemperature = 1.5
	defaultModelVer    = "v1"
)

// newDefaultScorer builds the hand-set LogisticScorer. Standardization defaults
// to identity (nil mean/std), so weights operate on the raw ~[0,1] features.
func newDefaultScorer() *LogisticScorer {
	coef := make(map[string]float64, len(defaultCoef))
	for k, v := range defaultCoef {
		coef[k] = v
	}
	return &LogisticScorer{
		version: defaultModelVer,
		coef:    coef,
		bias:    defaultBias,
		temp:    defaultTemperature,
	}
}

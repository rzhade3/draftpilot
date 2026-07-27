package aidetect

// Features is a bag of named numeric signals extracted from a Document. Values
// are normalized to roughly [0,1] so hand-set logistic weights stay legible.
type Features map[string]float64

// Extractor produces a set of named features from a Document. Each extractor is
// independent; adding a new signal (e.g. a Phase-2 perplexity extractor) is a
// single Register call and touches nothing else.
type Extractor interface {
	Name() string
	Extract(*Document) Features
}

// merge copies src into dst, returning dst.
func merge(dst, src Features) Features {
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// defaultExtractors is the registered Phase-1 ensemble, in a stable order.
func defaultExtractors() []Extractor {
	return []Extractor{
		burstinessExtractor{},
		repetitionExtractor{},
		lexicalExtractor{},
		styleExtractor{},
		readabilityExtractor{},
		tellPhraseExtractor{},
	}
}

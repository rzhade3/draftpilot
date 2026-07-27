package aidetect

import (
	"errors"
	"math"
)

// Scorer maps a feature vector to a calibrated AI-likelihood probability in
// [0,1] and returns each feature's signed contribution (used to derive reasons).
type Scorer interface {
	Score(Features) (prob float64, contrib map[string]float64)
	Version() string
}

// LogisticScorer combines features with a calibrated logistic model:
//
//	z    = bias + Σ coef_i · standardize(feature_i)
//	prob = sigmoid(z / temperature)
//
// Standardization params (Mean/Std) default to identity for the hand-set v1
// weights, which operate directly on the ~[0,1] features. A future fitting step
// (cmd/fit-detector) can populate Mean/Std/Coef without any interface change.
type LogisticScorer struct {
	version string
	mean    map[string]float64
	std     map[string]float64
	coef    map[string]float64
	bias    float64
	temp    float64
}

func (s *LogisticScorer) Version() string { return s.version }

func (s *LogisticScorer) Score(f Features) (float64, map[string]float64) {
	contrib := make(map[string]float64, len(s.coef))
	z := s.bias
	for name, w := range s.coef {
		v := f[name]
		std := s.std[name]
		if std == 0 {
			std = 1
		}
		norm := (v - s.mean[name]) / std
		c := w * norm
		contrib[name] = c
		z += c
	}
	temp := s.temp
	if temp == 0 {
		temp = 1
	}
	return sigmoid(z / temp), contrib
}

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// errRemoteNotConfigured is returned by the stubbed RemoteScorer.
var errRemoteNotConfigured = errors.New("aidetect: remote scorer not configured")

// RemoteScorer reserves the Phase-2 seam: it would send only the fixed numeric
// feature vector (never raw text) to a scoring service. It is a stub in Phase 1
// and is not wired into the default detector; the local LogisticScorer is used.
type RemoteScorer struct {
	Endpoint string
	Fallback Scorer
}

func (r *RemoteScorer) Version() string { return "remote-stub" }

// Score is not implemented in Phase 1. When Endpoint is unset it delegates to
// the local Fallback so enabling the seam later is a drop-in change.
func (r *RemoteScorer) Score(f Features) (float64, map[string]float64) {
	if r.Endpoint == "" && r.Fallback != nil {
		return r.Fallback.Score(f)
	}
	// Phase 2 will POST the numeric vector here. Until then, fail closed to the
	// fallback rather than emitting an unfounded score.
	if r.Fallback != nil {
		return r.Fallback.Score(f)
	}
	return 0, map[string]float64{}
}

// remoteError exists so the not-implemented state is greppable/testable.
func (r *RemoteScorer) remoteError() error { return errRemoteNotConfigured }

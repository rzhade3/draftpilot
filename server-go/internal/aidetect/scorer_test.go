package aidetect

import "testing"

func TestLogisticScorerRangeAndSigns(t *testing.T) {
	s := newDefaultScorer()

	base := Features{
		"burstiness": 0.5, "repeat_openers": 0.05, "dup_trigram": 0.1,
		"adj_overlap": 0.1, "lexical_ttr": 0.6, "lexical_mtld": 0.7,
		"em_dash_rate": 0.05, "semicolon_rate": 0.05, "contraction_rate": 0.5,
		"para_uniformity": 0.4, "flesch_norm": 0.6, "tell_phrase_rate": 0.05,
	}
	baseProb, _ := s.Score(base)
	if baseProb < 0 || baseProb > 1 {
		t.Fatalf("probability out of range: %f", baseProb)
	}

	// More tell-phrases must increase the AI probability (positive weight).
	moreTells := cloneFeatures(base)
	moreTells["tell_phrase_rate"] = 0.6
	if p, _ := s.Score(moreTells); p <= baseProb {
		t.Errorf("increasing tell_phrase_rate should raise prob: %f !> %f", p, baseProb)
	}

	// More burstiness must decrease the AI probability (negative weight).
	moreBurst := cloneFeatures(base)
	moreBurst["burstiness"] = 1.0
	if p, _ := s.Score(moreBurst); p >= baseProb {
		t.Errorf("increasing burstiness should lower prob: %f !< %f", p, baseProb)
	}

	// More contractions must decrease the AI probability (negative weight).
	moreContractions := cloneFeatures(base)
	moreContractions["contraction_rate"] = 1.0
	if p, _ := s.Score(moreContractions); p >= baseProb {
		t.Errorf("increasing contraction_rate should lower prob: %f !< %f", p, baseProb)
	}
}

func TestRemoteScorerFallsBackToLocal(t *testing.T) {
	local := newDefaultScorer()
	remote := &RemoteScorer{Fallback: local}

	f := Features{"tell_phrase_rate": 0.5, "burstiness": 0.3}
	rp, _ := remote.Score(f)
	lp, _ := local.Score(f)
	if rp != lp {
		t.Errorf("unconfigured RemoteScorer should mirror local fallback: %f != %f", rp, lp)
	}
	if remote.remoteError() == nil {
		t.Errorf("expected remote stub to report a not-configured error")
	}
}

func cloneFeatures(f Features) Features {
	out := make(Features, len(f))
	for k, v := range f {
		out[k] = v
	}
	return out
}

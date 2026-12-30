package transcription

import "scriberr/internal/inference"

// TimingQuality describes upstream alignment without changing or dropping words.
// Counts refer to returned entries, which may be fragments rather than words.
type TimingQuality struct {
	EntriesBeyondAudio int   `json:"entries_beyond_audio"`
	MaxOverrunMS       int64 `json:"max_overrun_ms"`
	StartRegressions   int   `json:"start_regressions"`
}

func assessTiming(words []inference.Word, durationMS int64) TimingQuality {
	var quality TimingQuality
	for i, word := range words {
		overrun := max(word.StartMS, word.EndMS) - durationMS
		if overrun > 0 {
			quality.EntriesBeyondAudio++
			quality.MaxOverrunMS = max(quality.MaxOverrunMS, overrun)
		}
		if i > 0 && word.StartMS < words[i-1].StartMS {
			quality.StartRegressions++
		}
	}
	return quality
}

package proxy

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics of the lane speech pipeline (speech.go). They register on first use
// so the pipeline adds nothing to a proxy that serves no speech lane.
var (
	speechRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flexinfer_proxy_speech_requests_total",
		Help: "Speech requests served by a lane pipeline, by outcome.",
	}, []string{"model", "outcome"})
	speechFirstAudioSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "flexinfer_proxy_speech_first_audio_seconds",
		Help:    "Time from a speech request's arrival to its first audio byte.",
		Buckets: []float64{0.2, 0.3, 0.4, 0.5, 0.6, 0.8, 1, 1.5, 2, 3, 5, 10, 30, 60, 120},
	}, []string{"model"})
	speechRealtimeFactor = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "flexinfer_proxy_speech_realtime_factor",
		Help:    "Seconds of audio written per second of request time.",
		Buckets: []float64{0.5, 0.75, 0.9, 1, 1.1, 1.2, 1.3, 1.5, 2, 3, 5},
	}, []string{"model"})
	speechAudioSecondsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flexinfer_proxy_speech_audio_seconds_total",
		Help: "Seconds of audio written by the speech pipeline.",
	}, []string{"model"})
	speechUnderrunsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "flexinfer_proxy_speech_underruns_total",
		Help: "Audio chunks written after a listener playing from the first byte had run out of audio.",
	}, []string{"model"})

	speechMetricsOnce sync.Once
)

func registerSpeechMetrics() {
	speechMetricsOnce.Do(func() {
		for _, c := range []prometheus.Collector{
			speechRequestsTotal, speechFirstAudioSeconds, speechRealtimeFactor,
			speechAudioSecondsTotal, speechUnderrunsTotal,
		} {
			// A second registry user (a test binary) may have it already.
			_ = prometheus.Register(c)
		}
	})
}

// observeSpeech records one finished speech request. firstAudio is zero when
// no audio was written.
func observeSpeech(model, outcome string, firstAudio time.Duration, audioSeconds float64, wall time.Duration, underruns int) {
	registerSpeechMetrics()
	speechRequestsTotal.WithLabelValues(model, outcome).Inc()
	speechAudioSecondsTotal.WithLabelValues(model).Add(audioSeconds)
	speechUnderrunsTotal.WithLabelValues(model).Add(float64(underruns))
	if outcome != "success" {
		return
	}
	speechFirstAudioSeconds.WithLabelValues(model).Observe(firstAudio.Seconds())
	if wall > 0 {
		speechRealtimeFactor.WithLabelValues(model).Observe(audioSeconds / wall.Seconds())
	}
}

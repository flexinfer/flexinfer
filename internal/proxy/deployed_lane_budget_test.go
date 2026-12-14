package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

const laneBudgetAnnotation = "flexinfer.ai/lane-first-byte-budget"

// deployedLaneBudgets reads every Model manifest in dirs and returns each
// lane's annotations, keyed by Model name, for the lanes that set a budget.
func deployedLaneBudgets(t *testing.T, dirs ...string) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
		require.NoError(t, err)
		for _, file := range files {
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			docs := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
			for {
				doc, err := docs.Read()
				if errors.Is(err, io.EOF) {
					break
				}
				require.NoError(t, err, file)
				var m struct {
					Kind     string `json:"kind"`
					Metadata struct {
						Name        string            `json:"name"`
						Annotations map[string]string `json:"annotations"`
					} `json:"metadata"`
				}
				require.NoError(t, yaml.Unmarshal(doc, &m), file)
				if m.Kind != "Model" {
					continue
				}
				if _, ok := m.Metadata.Annotations[laneBudgetAnnotation]; ok {
					out[m.Metadata.Name] = m.Metadata.Annotations
				}
			}
		}
	}
	return out
}

// laneBudgetAsLoaded is the budget the proxy runs a lane under, given its
// Model annotations, when the proxy-wide default is def.
func laneBudgetAsLoaded(name string, annotations map[string]string, def time.Duration) time.Duration {
	p := &Proxy{laneConfig: Config{LaneBreakerThreshold: 3, LaneFirstByteBudget: def}}
	p.prepareLane(name, annotations)
	b := p.lane(name)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.budget
}

// A budget the proxy cannot parse is not an error anywhere: prepareLane
// silently keeps the 120 s default (lane_breaker.go), so "3600" without a unit
// would cut a lane at two minutes. Every deployed budget must load as written.
func TestDeployedLaneBudgetsLoadAsWritten(t *testing.T) {
	lanes := deployedLaneBudgets(t, "../../deploy/models", "../../deploy/debug", "../../deploy/experiments")
	require.NotEmpty(t, lanes)
	const def = 120 * time.Second
	for name, annotations := range lanes {
		want, err := time.ParseDuration(annotations[laneBudgetAnnotation])
		if assert.NoError(t, err, "%s: %s does not parse", name, laneBudgetAnnotation) {
			assert.Positive(t, want, name)
			assert.Equal(t, want, laneBudgetAsLoaded(name, annotations, def), "%s runs under its annotated budget", name)
		}
	}
}

// The speaker lane answers only when the whole file is diarized, so its
// first-byte budget is the longest recording it can take. The step runs at
// about 0.178 of the recording's length on the Radeon VII (six Board
// meetings, 2026-12-13), and the news-analyzer fetcher keeps recordings of up
// to three hours. 900 s cut anything over ~84 minutes.
func TestSpeakerLaneBudgetCoversAThreeHourRecording(t *testing.T) {
	lanes := deployedLaneBudgets(t, "../../deploy/models")
	annotations, ok := lanes["pyannote-diarization-radeonvii"]
	require.True(t, ok, "the speaker lane sets %s", laneBudgetAnnotation)
	const (
		longestRecording = 3 * time.Hour
		speakerStepShare = 0.178
		margin           = 1.5
	)
	need := time.Duration(float64(longestRecording) * speakerStepShare * margin)
	got := laneBudgetAsLoaded("pyannote-diarization-radeonvii", annotations, 120*time.Second)
	assert.GreaterOrEqual(t, got, need, "a three-hour recording's speaker step (%s) with a %.1fx margin",
		time.Duration(float64(longestRecording)*speakerStepShare).Round(time.Second), margin)
}

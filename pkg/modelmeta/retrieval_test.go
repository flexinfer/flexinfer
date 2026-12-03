package modelmeta

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

func retrievalSpec(backend, config string) *aiv1alpha2.ModelSpec {
	return &aiv1alpha2.ModelSpec{Backend: backend, Config: &apiextensionsv1.JSON{Raw: []byte(config)}}
}

// The limits of the lanes in deploy/models, each checked against the engine
// at its lane Service (validation row gfx906-embed-window-2026-12-01).
func TestResolveRetrievalLimits(t *testing.T) {
	for _, tc := range []struct {
		name, backend, config string
		want                  RetrievalLimits
	}{
		{"bge-large: an encoder fits one ubatch", "llamacpp",
			`{"embedding":true,"contextSize":512,"batchSize":2048,"ubatchSize":512}`,
			RetrievalLimits{MaxInputTokens: 512, MaxBatch: 2048, Truncate: true}},
		{"gte: a last-token pooler splits, up to the context exclusive; its slots share one pool, so no truncation", "llamacpp",
			`{"embedding":true,"pooling":"last","contextSize":1024,"batchSize":2048,"ubatchSize":512}`,
			RetrievalLimits{MaxInputTokens: 1023, MaxBatch: 2048, SharedContext: true}},
		{"gte with a context per slot truncates", "llamacpp",
			`{"embedding":true,"pooling":"last","contextSize":4096,"batchSize":2048,"ubatchSize":512,"parallel":4}`,
			RetrievalLimits{MaxInputTokens: 1023, MaxBatch: 2048, Truncate: true}},
		{"qwen3-embedding-4b: one slot owns the context", "llamacpp",
			`{"embedding":true,"pooling":"last","contextSize":4096,"batchSize":512,"ubatchSize":512,"parallel":1}`,
			RetrievalLimits{MaxInputTokens: 4095, MaxBatch: 2048, Truncate: true}},
		{"bge-reranker: the lower bound of the encoder and causal rules", "llamacpp",
			`{"reranking":true,"contextSize":512,"batchSize":2048,"ubatchSize":512}`,
			RetrievalLimits{MaxInputTokens: 511, MaxBatch: 2048, Rerank: true}},
		{"qwen3-reranker: a causal reranker stops below the context", "llamacpp",
			`{"reranking":true,"contextSize":1024,"batchSize":1024,"ubatchSize":1024,"parallel":1}`,
			RetrievalLimits{MaxInputTokens: 1023, MaxBatch: 2048, Rerank: true}},
		{"an explicit --parallel divides the context", "llamacpp",
			`{"embedding":true,"pooling":"last","contextSize":4096,"parallel":4}`,
			RetrievalLimits{MaxInputTokens: 1023, MaxBatch: 2048, Truncate: true}},
		{"the ubatch defaults to llama-server's 512", "llamacpp",
			`{"embedding":true,"contextSize":8192}`,
			RetrievalLimits{MaxInputTokens: 512, MaxBatch: 2048, Truncate: true}},
		{"a batch below the ubatch bounds it", "llamacpp",
			`{"embedding":true,"contextSize":8192,"batchSize":256,"ubatchSize":512}`,
			RetrievalLimits{MaxInputTokens: 256, MaxBatch: 2048, Truncate: true}},
		{"a context below the ubatch bounds an encoder", "llamacpp",
			`{"embedding":true,"contextSize":256,"ubatchSize":512}`,
			RetrievalLimits{MaxInputTokens: 256, MaxBatch: 2048, Truncate: true}},
		{"maxBatch is the Model's to set", "llamacpp",
			`{"embedding":true,"contextSize":512,"maxBatch":64}`,
			RetrievalLimits{MaxInputTokens: 512, MaxBatch: 64, Truncate: true}},
		{"a last-token pooler with no context size has no derivable limit", "llamacpp",
			`{"embedding":true,"pooling":"last"}`, RetrievalLimits{}},
		{"a chat lane on llama.cpp", "llamacpp", `{"contextSize":8192}`, RetrievalLimits{}},
		{"an engine whose rule is not derived", "vllm", `{"embedding":true,"maxModelLen":8192}`, RetrievalLimits{}},
	} {
		assert.Equal(t, tc.want, ResolveRetrievalLimits(retrievalSpec(tc.backend, tc.config)), tc.name)
	}
	assert.Equal(t, RetrievalLimits{}, ResolveRetrievalLimits(nil))
}

func TestCapabilitiesOfARetrievalLane(t *testing.T) {
	embed := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "bge-large-radeonvii"},
		Spec:       *retrievalSpec("llamacpp", `{"embedding":true,"contextSize":512,"batchSize":2048,"ubatchSize":512}`),
	}
	c := ResolveCapabilities(embed)
	assert.Equal(t, []string{"/v1/embeddings"}, c.ServePaths, "an embedding lane does not serve chat")
	assert.False(t, c.ServePathsDeclared)
	assert.Equal(t, []string{"embedding"}, c.Modalities.Output)
	assert.Equal(t, 512, c.MaxInputTokens)
	assert.Equal(t, 2048, c.MaxBatch)
	assert.True(t, c.Truncate)

	rerank := &aiv1alpha2.Model{Spec: *retrievalSpec("llamacpp", `{"reranking":true,"contextSize":512,"ubatchSize":512}`)}
	c = ResolveCapabilities(rerank)
	assert.Equal(t, []string{"/v1/rerank"}, c.ServePaths)
	assert.Equal(t, 511, c.MaxInputTokens)
	assert.False(t, c.Truncate)

	chat := &aiv1alpha2.Model{Spec: *retrievalSpec("llamacpp", `{"contextSize":8192}`)}
	c = ResolveCapabilities(chat)
	assert.Equal(t, chatPaths, c.ServePaths)
	assert.Zero(t, c.MaxInputTokens)
	assert.Zero(t, c.MaxBatch)
}

// The embedding lanes as deployed: the descriptor's limits are the ones the
// engine was measured at (row gfx906-embed-window-2026-12-01), and gte has a
// context per slot, which is what lets it truncate.
func TestDeployedEmbeddingLanes(t *testing.T) {
	for file, want := range map[string]RetrievalLimits{
		"bge-radeonvii.yaml": {MaxInputTokens: 512, MaxBatch: 2048, Truncate: true},
		// A/B arm K (row gfx906-gte-pyannote-ab2-2026-12-03): a unified pool
		// capped per slot through LLAMA_ARG_KV_UNIFIED_PER_SLOT, which this
		// derivation does not read. The engine's limit is still 1,023.
		"gte-qwen2-1p5b-radeonvii.yaml":     {MaxInputTokens: 4095, MaxBatch: 2048, SharedContext: true},
		"gte-qwen2-1p5b-cpu-5930k.yaml":     {MaxInputTokens: 1023, MaxBatch: 2048, Truncate: true},
		"qwen3-embedding-4b-radeonvii.yaml": {MaxInputTokens: 4095, MaxBatch: 2048, Truncate: true},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "models", file))
		require.NoError(t, err)
		var m aiv1alpha2.Model
		require.NoError(t, yaml.Unmarshal(raw, &m), file)
		assert.Equal(t, want, ResolveRetrievalLimits(&m.Spec), file)
	}
}

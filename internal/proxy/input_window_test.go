package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/modelmeta"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// Lane configs as deployed on the Radeon VII (deploy/models): bge-large is an
// encoder that must fit one ubatch, gte pools the last token and splits.
const (
	bgeLaneConfig      = `{"embedding":true,"contextSize":512,"batchSize":2048,"ubatchSize":512}`
	gteLaneConfig      = `{"embedding":true,"pooling":"last","contextSize":1024,"batchSize":2048,"ubatchSize":512}`
	rerankerLaneConfig = `{"reranking":true,"contextSize":512,"batchSize":2048,"ubatchSize":512}`
	// gte with a context per slot: what its lane needs before it truncates.
	gteSlotLaneConfig = `{"embedding":true,"pooling":"last","contextSize":4096,"batchSize":2048,"ubatchSize":512,"parallel":4}`

	fakeCLS, fakeSEP, fakeEOS = 101, 102, 151643
	fakeRerankTemplateTokens  = 4
)

// fakeLlama stands in for llama-server at b11847: a whitespace tokenizer,
// /tokenize, and /v1/embeddings and /v1/rerank that refuse an over-window
// input with the engine's own status and message.
type fakeLlama struct {
	pooling     string // "last" splits; anything else must fit one ubatch
	ubatch, ctx int

	tokenizeHits atomic.Int32
	embedHits    atomic.Int32
	tokenizeDown atomic.Bool
	drainFor     atomic.Int32
	boom         atomic.Bool
	cutShort     atomic.Bool

	mu   sync.Mutex
	seen []any // the items of the last embeddings request: string or []int
}

// tokenize splits on whitespace. "<s>" is special-token text: one token when
// parsed as such, three ("<", "s", ">") as plain text. The rerank path reads
// it as plain text, as llama-server's does.
func (f *fakeLlama) tokenize(text string, special bool) []int {
	return f.tokenizeAs(text, special, true)
}

func (f *fakeLlama) tokenizeAs(text string, special, parseSpecial bool) []int {
	var ids []int
	for _, word := range strings.Fields(text) {
		if word == "<s>" {
			if parseSpecial {
				ids = append(ids, 1)
			} else {
				ids = append(ids, 30, 31, 32)
			}
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(word))
		ids = append(ids, 1000+int(h.Sum32()%5000))
	}
	if !special {
		return ids
	}
	if f.pooling == "last" {
		return append(ids, fakeEOS)
	}
	return append(append([]int{fakeCLS}, ids...), fakeSEP)
}

// refuse answers an over-window input the way server-context.cpp does.
func (f *fakeLlama) refuse(w http.ResponseWriter, n int) bool {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch {
	case f.pooling == "last" && n >= f.ctx:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":{"code":400,"message":"request (%d tokens) exceeds the available context size (%d tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":%d,"n_ctx":%d}}`, n, f.ctx, n, f.ctx)
	case f.pooling != "last" && n > f.ubatch:
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `{"error":{"code":500,"message":"input (%d tokens) is too large to process. increase the physical batch size (current batch size: %d)","type":"server_error"}}`, n, f.ubatch)
	default:
		return false
	}
	return true
}

func (f *fakeLlama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Content      string `json:"content"`
		AddSpecial   bool   `json:"add_special"`
		ParseSpecial *bool  `json:"parse_special"`
		Input        any    `json:"input"`
		Query        string `json:"query"`
		Documents    []string
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.URL.Path {
	case laneHealthPath:
		w.WriteHeader(http.StatusOK)
	case "/tokenize":
		f.tokenizeHits.Add(1)
		if f.tokenizeDown.Load() {
			http.Error(w, "tokenizer down", http.StatusServiceUnavailable)
			return
		}
		parse := body.ParseSpecial == nil || *body.ParseSpecial
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": f.tokenizeAs(body.Content, body.AddSpecial, parse)})
	case "/v1/embeddings":
		if n := f.embedHits.Add(1); n <= f.drainFor.Load() {
			http.Error(w, strings.TrimSuffix(runtimeDrainBody, "\n"), http.StatusServiceUnavailable)
			return
		}
		if f.boom.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"code":500,"message":"boom","type":"server_error"}}`)
			return
		}
		if f.cutShort.Load() {
			// An over-window refusal whose body ends before its JSON does.
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"code":500,"message":"input (542 tokens) is too large to process. increase the physical batch size (current batch size: 512)","type":"ser`)
			return
		}
		items, ok := body.Input.([]any)
		if !ok {
			items = []any{body.Input}
		} else if len(items) > 0 {
			// Bare numbers make the whole array one prompt.
			if _, bare := items[0].(float64); bare {
				items = []any{body.Input}
			}
		}
		var seen []any
		var data []map[string]any
		for i, item := range items {
			var ids []int
			switch v := item.(type) {
			case string:
				ids = f.tokenize(v, true)
				seen = append(seen, v)
			case []any:
				for _, id := range v {
					ids = append(ids, int(id.(float64)))
				}
				seen = append(seen, ids)
			}
			if f.refuse(w, len(ids)) {
				return
			}
			data = append(data, map[string]any{"index": i, "embedding": []int{len(ids), ids[len(ids)-1]}})
		}
		f.mu.Lock()
		f.seen = seen
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	case "/v1/rerank":
		f.embedHits.Add(1)
		for _, doc := range body.Documents {
			n := len(f.tokenizeAs(body.Query, false, false)) + len(f.tokenizeAs(doc, false, false)) + fakeRerankTemplateTokens
			if f.refuse(w, n) {
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[]}`)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeLlama) lastSeen() []any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

// newWindowFixture is a proxy with one Ready lane named lane, served by a
// fakeLlama through the direct-load fast path.
func newWindowFixture(t *testing.T, lane, backend, config string) (*Proxy, *fakeLlama) {
	t.Helper()
	RegisterMetrics()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))
	m := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: lane, Namespace: "default", UID: "uid-" + "1", Generation: 1},
		Spec: aiv1alpha2.ModelSpec{
			Backend: backend, Source: "HF://test/" + lane,
			Config: &apiextensionsv1.JSON{Raw: []byte(config)},
		},
		Status: aiv1alpha2.ModelStatus{Phase: aiv1alpha2.ModelPhaseReady},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(m).WithStatusSubresource(m).Build()

	var cfg struct {
		Pooling     string `json:"pooling"`
		ContextSize int    `json:"contextSize"`
		UBatchSize  int    `json:"ubatchSize"`
		Parallel    int    `json:"parallel"`
	}
	require.NoError(t, json.Unmarshal([]byte(config), &cfg))
	engine := &fakeLlama{pooling: cfg.Pooling, ubatch: cfg.UBatchSize, ctx: cfg.ContextSize / max(cfg.Parallel, 1)}
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := &Proxy{
		client: k8sClient, namespace: "default", resolver: NewModelResolver(k8sClient, "default"),
		ctx: ctx, cancel: cancel,
	}
	p.directLoadTargets.Store(lane, srv.URL)
	return p, engine
}

func words(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }

func servePost(t *testing.T, p *Proxy, lane, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	p.trackAndServe(rec, req, lane, time.Now())
	return rec
}

type windowErrorBody struct {
	Error struct {
		Message   string  `json:"message"`
		Type      string  `json:"type"`
		Code      string  `json:"code"`
		Param     *string `json:"param"`
		FlexInfer struct {
			Phase       *string                        `json:"phase"`
			InputWindow *validation.InputWindowDetails `json:"input_window"`
		} `json:"flexinfer"`
	} `json:"error"`
}

func decodeWindowError(t *testing.T, rec *httptest.ResponseRecorder) windowErrorBody {
	t.Helper()
	var body windowErrorBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return body
}

func windowCount(lane, outcome string) float64 {
	return testutil.ToFloat64(inputWindowTotal.WithLabelValues(lane, outcome))
}

func TestParseWindowItems(t *testing.T) {
	kinds := func(raw string) (out []windowItemKind, ok bool) {
		items, ok := parseWindowItems(json.RawMessage(raw))
		for _, it := range items {
			out = append(out, it.kind)
		}
		return out, ok
	}
	for raw, want := range map[string][]windowItemKind{
		`"one"`:               {windowText},
		`["a", "b"]`:          {windowText, windowText},
		`[1, 2, 3]`:           {windowTokens},
		`[[1,2],[3]]`:         {windowTokens, windowTokens},
		`["a", [1, 2], "b" ]`: {windowText, windowTokens, windowText},
		`[1, "a", 2]`:         {windowOpaque},
		`[["a", 1]]`:          {windowOpaque},
		`[{"text":"a"}]`:      {windowOpaque},
		`[]`:                  nil,
	} {
		got, ok := kinds(raw)
		assert.True(t, ok, raw)
		assert.Equal(t, want, got, raw)
	}
	for _, raw := range []string{``, `7`, `{"a":1}`, `["a"`} {
		_, ok := kinds(raw)
		assert.False(t, ok, raw)
	}

	items, ok := parseWindowItems(json.RawMessage(` [ "a\"b" , [10, 20, 30] ] `))
	require.True(t, ok)
	assert.Equal(t, `"a\"b"`, string(items[0].raw), "an item is the caller's bytes")
	assert.Equal(t, 3, items[1].tokens)
	whole, ok := parseWindowItems(json.RawMessage(`[5, 6]`))
	require.True(t, ok)
	assert.Equal(t, 2, whole[0].tokens)
	assert.Equal(t, `[5, 6]`, string(whole[0].raw))
}

func TestLlamaCppWindowRefusal(t *testing.T) {
	msg := func(m string) []byte {
		return []byte(`{"error":{"code":500,"message":"` + m + `","type":"server_error"}}`)
	}

	got, ok := llamaCppWindowRefusal(http.StatusInternalServerError,
		msg("input (542 tokens) is too large to process. increase the physical batch size (current batch size: 512)"))
	require.True(t, ok)
	assert.Equal(t, engineRefusal{tokens: 542, max: 512}, got)

	got, ok = llamaCppWindowRefusal(http.StatusBadRequest,
		msg("request (1024 tokens) exceeds the available context size (1024 tokens), try increasing it"))
	require.True(t, ok)
	assert.Equal(t, engineRefusal{tokens: 1024, max: 1023}, got, "a splittable input is refused from n_ctx tokens up")

	got, ok = llamaCppWindowRefusal(http.StatusBadRequest,
		msg("input (600 tokens) is larger than the max context size (512 tokens). skipping"))
	require.True(t, ok)
	assert.Equal(t, engineRefusal{tokens: 600, max: 512}, got)

	_, ok = llamaCppWindowRefusal(http.StatusInternalServerError, msg("boom"))
	assert.False(t, ok)
	_, ok = llamaCppWindowRefusal(http.StatusBadRequest, msg("input (542 tokens) is too large to process. increase the physical batch size (current batch size: 512)"))
	assert.False(t, ok, "the ubatch refusal is a 500")
	_, ok = llamaCppWindowRefusal(http.StatusBadRequest,
		[]byte(`{"error":{"message":"input[0] is 542 tokens; 'bge' accepts at most 512 tokens per input","code":"input_too_long"}}`))
	assert.False(t, ok, "the proxy's own refusal is never read as the engine's")
}

func TestDecodeLaneTokens(t *testing.T) {
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = fmt.Sprint(i + 1)
	}
	got, err := decodeLaneTokens(strings.NewReader(`{"extra":{"a":[1]},"tokens":[`+strings.Join(ids, ",")+`]}`), 3)
	require.NoError(t, err)
	assert.Equal(t, 20, got.n)
	assert.Equal(t, []int{1, 2, 3}, got.head)
	assert.Equal(t, []int{13, 14, 15, 16, 17, 18, 19, 20}, got.tail)

	got, err = decodeLaneTokens(strings.NewReader(`{"tokens":[]}`), 3)
	require.NoError(t, err)
	assert.Equal(t, 0, got.n)

	for _, bad := range []string{``, `[]`, `{"tokens":{"a":1}}`, `{"tokens":[1,"x"]}`, `{"other":1}`, `{"tokens":[1,2`} {
		_, err := decodeLaneTokens(strings.NewReader(bad), 3)
		assert.Error(t, err, bad)
	}
}

func TestCutTokens(t *testing.T) {
	toks := laneTokens{n: 8, head: []int{101, 1, 2, 3, 4}, tail: []int{5, 6, 102}}
	assert.Equal(t, []int{101, 1, 2, 3, 102}, cutTokens(toks, []int{102}, 5), "the closing token survives the cut")
	assert.Equal(t, []int{101, 1, 2, 3, 4}, cutTokens(toks, nil, 5))
	assert.Equal(t, []int{101, 1, 2, 3, 4}, cutTokens(toks, []int{999}, 5), "an input that did not end with the suffix is cut plainly")
	assert.Equal(t, []int{101, 1, 2, 3, 4}, toks.head, "the head is not written through")
}

func TestWantsTruncate(t *testing.T) {
	for body, want := range map[string]bool{
		`{"input":"a"}`:                    false,
		`{"input":"a","truncate":true}`:    true,
		`{"input":"a","truncate":"END"}`:   true,
		`{"input":"a","truncate":false}`:   false,
		`{"input":"a","truncate":"none"}`:  false,
		`{"input":"a","truncate":null}`:    false,
		`{"input":"a","truncate":"START"}`: false,
		`{"input":"a","truncate":3}`:       false,
	} {
		assert.Equal(t, want, wantsTruncate([]byte(body)), body)
	}
}

// A request that fits is forwarded as the caller wrote it and costs no
// tokenizer call.
func TestInputWindowLeavesAFittingBatchAlone(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": []string{words(10), words(510)}})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []any{words(10), words(510)}, engine.lastSeen())
	assert.EqualValues(t, 0, engine.tokenizeHits.Load())
	assert.Empty(t, rec.Header().Get(headerTruncatedInputs))
}

// The 500 that reached callers of bge-large: one input over the ubatch. The
// engine counted it, so naming the only item needs no tokenizer call.
func TestInputWindowTypesTheEncoder500(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	before := windowCount("bge", windowTooLong)
	successes := testutil.ToFloat64(requestsTotal.WithLabelValues("bge", "success"))
	upstreamErrors := testutil.ToFloat64(requestsTotal.WithLabelValues("bge", "upstream_error"))

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": words(540)})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, validation.ErrorTypeInvalidRequest, body.Error.Type)
	require.NotNil(t, body.Error.Param)
	assert.Equal(t, "input", *body.Error.Param, "a lone string is the input, not item 0 of a list")
	assert.Contains(t, body.Error.Message, "input is 542 tokens; 'bge' accepts at most 512 tokens per input")
	assert.Contains(t, body.Error.Message, `"truncate": true`)
	require.NotNil(t, body.Error.FlexInfer.Phase, "the envelope keeps its lane-state block")
	assert.Equal(t, "Ready", *body.Error.FlexInfer.Phase)
	window := body.Error.FlexInfer.InputWindow
	require.NotNil(t, window)
	assert.Equal(t, 512, window.MaxInputTokens)
	assert.Equal(t, 2048, window.MaxBatch)
	assert.True(t, window.Truncate)
	require.NotNil(t, window.Index)
	assert.Equal(t, 0, *window.Index)
	assert.Equal(t, 542, *window.Tokens)

	assert.EqualValues(t, 0, engine.tokenizeHits.Load())
	assert.Equal(t, before+1, windowCount("bge", windowTooLong))

	assert.Equal(t, successes+1, testutil.ToFloat64(requestsTotal.WithLabelValues("bge", "success")))
	assert.Equal(t, upstreamErrors, testutil.ToFloat64(requestsTotal.WithLabelValues("bge", "upstream_error")),
		"an over-window input is the caller's error, not the lane's")

	// A list of one names its item; a bare token array is the input itself.
	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": []string{words(540)}})
	assert.Equal(t, "input[0]", *decodeWindowError(t, rec).Error.Param)
	ids := make([]int, 600)
	for i := range ids {
		ids[i] = 2000 + i
	}
	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": ids})
	body = decodeWindowError(t, rec)
	assert.Equal(t, "input", *body.Error.Param)
	assert.Equal(t, 600, *body.Error.FlexInfer.InputWindow.Tokens)
}

// A mixed batch names the first over-window item and lists them all; the
// short items are never tokenized.
func TestInputWindowNamesTheItemInAMixedBatch(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge",
		"input": []any{"short one", words(510), words(530), "short two", []int{1, 2, 3}, words(700)}})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, "input[2]", *body.Error.Param)
	window := body.Error.FlexInfer.InputWindow
	require.NotNil(t, window)
	assert.Equal(t, 2, *window.Index)
	assert.Equal(t, 532, *window.Tokens)
	assert.Equal(t, []validation.InputWindowItem{{Index: 2, Tokens: 532}, {Index: 5, Tokens: 702}}, window.Over)
	assert.EqualValues(t, 3, engine.tokenizeHits.Load(), "only the three long texts are tokenized")
}

// A last-token pooler refuses with a 400 of its own, from n_ctx tokens up.
func TestInputWindowTypesTheSplittable400(t *testing.T) {
	p, _ := newWindowFixture(t, "gte", "llamacpp", gteLaneConfig)

	rec := servePost(t, p, "gte", "/v1/embeddings", map[string]any{"model": "gte", "input": []string{words(1022), words(1023)}})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, "input[1]", *body.Error.Param)
	window := body.Error.FlexInfer.InputWindow
	assert.Equal(t, 1023, window.MaxInputTokens)
	assert.Equal(t, 1024, *window.Tokens)
	assert.Equal(t, []validation.InputWindowItem{{Index: 1, Tokens: 1024}}, window.Over, "1,023 tokens fit")
}

// truncate answers the engine's refusal by cutting the over-window inputs to
// the engine's limit with the lane's tokenizer and sending the request once
// more; the closing token is kept and every other input is left alone.
func TestInputWindowTruncatesOnRequest(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	before := windowCount("bge", windowTruncated)
	long := words(600)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "truncate": true,
		"input": []any{"short one", long, words(510)}})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "1", rec.Header().Get(headerTruncatedInputs))
	assert.EqualValues(t, 2, engine.embedHits.Load(), "the refused request, then the cut one")
	seen := engine.lastSeen()
	require.Len(t, seen, 3)
	assert.Equal(t, "short one", seen[0])
	assert.Equal(t, words(510), seen[2], "an input that fits is forwarded as text")
	cut, ok := seen[1].([]int)
	require.True(t, ok, "a cut input is forwarded as tokens")
	require.Len(t, cut, 512)
	full := engine.tokenize(long, true)
	assert.Equal(t, full[:511], cut[:511], "the head of the input")
	assert.Equal(t, fakeSEP, cut[511], "closed by the tokenizer's own last token")
	assert.Equal(t, before+1, windowCount("bge", windowTruncated))

	// A single string, on a lane that closes inputs with EOS.
	p, engine = newWindowFixture(t, "gte", "llamacpp", gteSlotLaneConfig)
	rec = servePost(t, p, "gte", "/v1/embeddings", map[string]any{"model": "gte", "truncate": "END", "input": words(2000)})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "1", rec.Header().Get(headerTruncatedInputs))
	seen = engine.lastSeen()
	require.Len(t, seen, 1)
	cut = seen[0].([]int)
	require.Len(t, cut, 1023)
	assert.Equal(t, fakeEOS, cut[1022])

	// Nothing over the window: the header says so, the body is untouched and
	// neither the tokenizer nor a second request is needed.
	hits, tokenized := engine.embedHits.Load(), engine.tokenizeHits.Load()
	rec = servePost(t, p, "gte", "/v1/embeddings", map[string]any{"model": "gte", "truncate": true, "input": []string{words(900), "b"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "0", rec.Header().Get(headerTruncatedInputs))
	assert.Equal(t, []any{words(900), "b"}, engine.lastSeen())
	assert.Equal(t, hits+1, engine.embedHits.Load())
	assert.Equal(t, tokenized, engine.tokenizeHits.Load())

	// A caller's own token array is cut too.
	ids := make([]int, 1500)
	for i := range ids {
		ids[i] = 2000 + i
	}
	rec = servePost(t, p, "gte", "/v1/embeddings", map[string]any{"model": "gte", "truncate": true, "input": [][]int{ids}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	cut = engine.lastSeen()[0].([]int)
	assert.Equal(t, ids[:1023], cut)
}

// The cut follows the engine's limit, not the descriptor's: a lane whose GGUF
// pools the last token without saying so in its config is described by the
// one-ubatch rule (512) but accepts up to its context.
func TestInputWindowTruncatesToTheEnginesLimit(t *testing.T) {
	p, engine := newWindowFixture(t, "baked", "llamacpp", `{"embedding":true,"contextSize":2048,"ubatchSize":512,"parallel":1}`)
	engine.pooling = "last"

	rec := servePost(t, p, "baked", "/v1/embeddings", map[string]any{"model": "baked", "truncate": true,
		"input": []string{words(1500), words(3000)}})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "1", rec.Header().Get(headerTruncatedInputs))
	seen := engine.lastSeen()
	assert.Equal(t, words(1500), seen[0], "1,500 tokens fit the engine and are not cut to the descriptor's 512")
	assert.Len(t, seen[1], 2047)
}

func TestInputWindowRefusesTruncateWhereItCannot(t *testing.T) {
	// Rerank documents are not truncated.
	p, engine := newWindowFixture(t, "reranker", "llamacpp", rerankerLaneConfig)
	rec := servePost(t, p, "reranker", "/v1/rerank", map[string]any{"model": "reranker", "truncate": true, "query": "q", "documents": []string{"d"}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeTruncateUnsupported, body.Error.Code)
	assert.Equal(t, "truncate", *body.Error.Param)
	assert.False(t, body.Error.FlexInfer.InputWindow.Truncate)
	assert.Equal(t, 511, body.Error.FlexInfer.InputWindow.MaxInputTokens)
	assert.EqualValues(t, 0, engine.embedHits.Load(), "the lane never sees the request")

	// A last-token pooler whose slots share one context: two inputs cut to
	// the limit cannot be held together, so nothing is cut.
	p, engine = newWindowFixture(t, "gte", "llamacpp", gteLaneConfig)
	rec = servePost(t, p, "gte", "/v1/embeddings", map[string]any{"model": "gte", "truncate": true, "input": words(2000)})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body = decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeTruncateUnsupported, body.Error.Code)
	assert.Contains(t, body.Error.Message, "share one context of 1024 tokens")
	assert.Equal(t, 1023, body.Error.FlexInfer.InputWindow.MaxInputTokens)
	assert.EqualValues(t, 0, engine.embedHits.Load())

	// A lane whose window the proxy does not know.
	p, engine = newWindowFixture(t, "vllm-embed", "vllm", `{"maxModelLen":8192}`)
	rec = servePost(t, p, "vllm-embed", "/v1/embeddings", map[string]any{"model": "vllm-embed", "truncate": true, "input": "a"})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body = decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeTruncateUnsupported, body.Error.Code)
	assert.Equal(t, 0, body.Error.FlexInfer.InputWindow.MaxInputTokens)
	assert.EqualValues(t, 0, engine.embedHits.Load())

	// The same lane without truncate is not touched at all.
	engine.pooling, engine.ubatch = "", 4
	rec = servePost(t, p, "vllm-embed", "/v1/embeddings", map[string]any{"model": "vllm-embed", "input": words(10)})
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "an engine the proxy does not model answers for itself")

	// A value that is neither on nor off is not the proxy's to judge: the
	// request goes to the lane as before.
	p, engine = newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	for _, value := range []any{"START", 1, "auto"} {
		rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "truncate": value, "input": "a"})
		assert.Equal(t, http.StatusOK, rec.Code, value)
		assert.Empty(t, rec.Header().Get(headerTruncatedInputs))
	}
	assert.EqualValues(t, 3, engine.embedHits.Load())
}

func TestInputWindowBoundsTheBatch(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", `{"embedding":true,"contextSize":512,"ubatchSize":512,"maxBatch":3}`)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": []string{"a", "b", "c", "d"}})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeBatchTooLarge, body.Error.Code)
	assert.Equal(t, "input", *body.Error.Param)
	assert.Equal(t, 3, body.Error.FlexInfer.InputWindow.MaxBatch)
	assert.Equal(t, 4, body.Error.FlexInfer.InputWindow.BatchSize)
	assert.Nil(t, body.Error.FlexInfer.InputWindow.Index)
	assert.EqualValues(t, 0, engine.embedHits.Load())

	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": []string{"a", "b", "c"}})
	assert.Equal(t, http.StatusOK, rec.Code, "max_batch itself is accepted")
}

// Every other engine error, and everything with the switch off, reaches the
// caller as the engine wrote it.
func TestInputWindowPassesOtherErrorsThrough(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	engine.boom.Store(true)
	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": "a"})
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.JSONEq(t, `{"error":{"code":500,"message":"boom","type":"server_error"}}`, rec.Body.String())

	// A refusal whose body was cut short is passed on, not acted on.
	engine.boom.Store(false)
	engine.cutShort.Store(true)
	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "truncate": true, "input": []string{"a", words(540)}})
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.EqualValues(t, 0, engine.tokenizeHits.Load())
	engine.cutShort.Store(false)

	t.Setenv(envInputWindow, "false")
	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "truncate": true, "input": words(540)})
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "off: the engine's 500 as before")
	assert.Contains(t, rec.Body.String(), "too large to process")
}

// An over-window rerank document is the same engine 500; the item is found
// from the engine's own count.
func TestInputWindowTypesTheRerank500(t *testing.T) {
	p, _ := newWindowFixture(t, "reranker", "llamacpp", rerankerLaneConfig)

	rec := servePost(t, p, "reranker", "/v1/rerank", map[string]any{"model": "reranker",
		"query": "what is the weather", "documents": []string{"a short document", words(300), words(600), words(520)}})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, "documents[2]", *body.Error.Param)
	window := body.Error.FlexInfer.InputWindow
	assert.Equal(t, 512, window.MaxInputTokens, "the engine's limit, one above the descriptor's lower bound")
	assert.Equal(t, 2, *window.Index)
	assert.Equal(t, 4+600+fakeRerankTemplateTokens, *window.Tokens)
	assert.Equal(t, []validation.InputWindowItem{{Index: 2, Tokens: 608}, {Index: 3, Tokens: 528}}, window.Over)
	assert.NotContains(t, body.Error.Message, "truncate")

	// Special-token text counts as the engine counts it on this path (plain
	// text), so a document that fits is not named for one that does not.
	fits := words(504)
	refused := words(500) + strings.Repeat(" <s>", 10)
	rec = servePost(t, p, "reranker", "/v1/rerank", map[string]any{"model": "reranker",
		"query": "what is the weather", "documents": []string{fits, refused}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body = decodeWindowError(t, rec)
	assert.Equal(t, "documents[1]", *body.Error.Param)
	assert.Equal(t, []validation.InputWindowItem{{Index: 1, Tokens: 4 + 500 + 30 + fakeRerankTemplateTokens}}, body.Error.FlexInfer.InputWindow.Over)
}

// When the tokenizer does not answer, the refusal is still a typed 400; it
// names no item, and a truncate request is forwarded uncut.
func TestInputWindowWithoutATokenizer(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	engine.tokenizeDown.Store(true)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": []string{"a", words(540)}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, "input", *body.Error.Param)
	assert.Nil(t, body.Error.FlexInfer.InputWindow.Index)
	assert.Contains(t, body.Error.Message, "an input is 542 tokens")

	rec = servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "truncate": true, "input": []string{"a", words(540)}})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body = decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Empty(t, rec.Header().Get(headerTruncatedInputs))
	assert.Contains(t, body.Error.Message, "the lane's tokenizer did not answer")
	assert.NotContains(t, body.Error.Message, `send "truncate"`, "the caller already did")
}

// A request caught in a lane swap is replayed, and the replay's over-window
// refusal is typed like any other.
func TestInputWindowAfterASwapReplay(t *testing.T) {
	p, engine := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)
	t.Setenv(envSwapReplayWait, "400ms")
	engine.drainFor.Store(1)

	rec := servePost(t, p, "bge", "/v1/embeddings", map[string]any{"model": "bge", "input": words(540)})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Equal(t, validation.CodeInputTooLong, decodeWindowError(t, rec).Error.Code)
	assert.Equal(t, "bge->bge", rec.Header().Get(headerSwapReplayed))
	assert.EqualValues(t, 2, engine.embedHits.Load())
}

// The descriptor carries the lane's input contract, and the OpenAI metadata
// agrees with it.
func TestModelDescriptorCarriesTheInputWindow(t *testing.T) {
	p, _ := newWindowFixture(t, "bge", "llamacpp", bgeLaneConfig)

	rec := httptest.NewRecorder()
	p.newServeMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models/bge", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got struct {
		Metadata  map[string]any `json:"metadata"`
		FlexInfer map[string]any `json:"flexinfer"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.EqualValues(t, 512, got.FlexInfer["max_input_tokens"])
	assert.EqualValues(t, 2048, got.FlexInfer["max_batch"])
	assert.Equal(t, true, got.FlexInfer["truncate"])
	assert.Equal(t, []any{"/v1/embeddings"}, got.FlexInfer["serve_paths"])
	assert.EqualValues(t, 512, got.Metadata["max_input_tokens"])

	p, _ = newWindowFixture(t, "gte", "llamacpp", gteLaneConfig)
	rec = httptest.NewRecorder()
	p.newServeMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models/gte", nil))
	got.Metadata, got.FlexInfer = nil, nil
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.EqualValues(t, 1023, got.FlexInfer["max_input_tokens"])
	assert.EqualValues(t, 1023, got.Metadata["max_input_tokens"], "one below the context window")
	assert.EqualValues(t, 1024, got.Metadata["context_window"])
	assert.NotContains(t, got.FlexInfer, "truncate", "no truncation over a shared context")
}

// TestInputWindowAgainstALiveLane runs the proxy's input-window code against a
// real llama-server lane. It is skipped unless the three variables below are
// set, so it never runs in CI:
//
//	E3_LIVE_NAME    the lane's Model name
//	E3_LIVE_URL     its Service, reached from this machine (an ssh -L tunnel)
//	E3_LIVE_CONFIG  its spec.config as JSON
//
// It sends a handful of synthetic inputs, the longest a little over the
// lane's window. Do not point it at a lane whose slots share one context.
func TestInputWindowAgainstALiveLane(t *testing.T) {
	name, url, config := os.Getenv("E3_LIVE_NAME"), os.Getenv("E3_LIVE_URL"), os.Getenv("E3_LIVE_CONFIG")
	if name == "" || url == "" || config == "" {
		t.Skip("E3_LIVE_NAME, E3_LIVE_URL and E3_LIVE_CONFIG are not set")
	}
	p, _ := newWindowFixture(t, name, "llamacpp", config)
	p.directLoadTargets.Store(name, url)
	m := p.peekModel(context.Background(), name)
	require.NotNil(t, m)
	limits := modelmeta.ResolveRetrievalLimits(&m.Spec)
	require.Positive(t, limits.MaxInputTokens)
	require.False(t, limits.SharedContext, "a shared-context lane is not probed near its limit")
	limit := limits.MaxInputTokens

	count := func(text string) int {
		raw, _ := json.Marshal(text)
		toks, err := p.laneTokenize(context.Background(), url, raw, tokenizeOptions{addSpecial: true, parseSpecial: true})
		require.NoError(t, err)
		return toks.n
	}
	const sentence = "The harbour pilot catalogued seven copper kettles beside the mill pond before the rain arrived. "
	textOver := func(target int) string {
		text := sentence
		for count(text) <= target {
			text += sentence
		}
		return strings.TrimSpace(text)
	}
	clientCut := func(text string) string {
		words := strings.Fields(text)
		lo, hi := 1, len(words)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if count(strings.Join(words[:mid], " ")) <= limit {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return strings.Join(words[:lo], " ")
	}
	vectors := func(rec *httptest.ResponseRecorder) [][]float64 {
		var body struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String()[:min(rec.Body.Len(), 300)])
		out := make([][]float64, len(body.Data))
		for _, d := range body.Data {
			out[d.Index] = d.Embedding
		}
		return out
	}
	cosine := func(a, b []float64) float64 {
		var dot, na, nb float64
		for i := range a {
			dot, na, nb = dot+a[i]*b[i], na+a[i]*a[i], nb+b[i]*b[i]
		}
		return dot / math.Sqrt(na*nb)
	}

	over, longer := textOver(limit), textOver(limit+limit/4)
	short := []string{"A short note about the tide tables.", "The ferry captain counted three bolts of sailcloth."}
	batch := []string{short[0], over, short[1], longer}

	// One over-window input: the engine's refusal, typed.
	rec := servePost(t, p, name, "/v1/embeddings", map[string]any{"model": name, "input": over})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body := decodeWindowError(t, rec)
	assert.Equal(t, validation.CodeInputTooLong, body.Error.Code)
	assert.Equal(t, "input", *body.Error.Param)
	assert.Equal(t, limit, body.Error.FlexInfer.InputWindow.MaxInputTokens, "the engine's limit is the descriptor's")
	assert.Equal(t, count(over), *body.Error.FlexInfer.InputWindow.Tokens)

	// A mixed batch: both over-window items, with the lane's own counts.
	rec = servePost(t, p, name, "/v1/embeddings", map[string]any{"model": name, "input": batch})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	body = decodeWindowError(t, rec)
	assert.Equal(t, "input[1]", *body.Error.Param)
	assert.Equal(t, []validation.InputWindowItem{{Index: 1, Tokens: count(over)}, {Index: 3, Tokens: count(longer)}},
		body.Error.FlexInfer.InputWindow.Over)
	t.Logf("%s refusal: %s", name, body.Error.Message)

	// The same batch with truncate, against client-side truncation.
	rec = servePost(t, p, name, "/v1/embeddings", map[string]any{"model": name, "truncate": true, "input": batch})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String()[:min(rec.Body.Len(), 400)])
	assert.Equal(t, "2", rec.Header().Get(headerTruncatedInputs))
	cut := vectors(rec)
	require.Len(t, cut, 4)
	rec = servePost(t, p, name, "/v1/embeddings", map[string]any{"model": name, "input": []string{clientCut(over), clientCut(longer)}})
	require.Equal(t, http.StatusOK, rec.Code)
	client := vectors(rec)
	rec = servePost(t, p, name, "/v1/embeddings", map[string]any{"model": name, "input": short})
	require.Equal(t, http.StatusOK, rec.Code)
	alone := vectors(rec)
	for k, i := range []int{1, 3} {
		c := cosine(cut[i], client[k])
		t.Logf("%s input[%d]: cosine %.6f against client-side truncation", name, i, c)
		assert.GreaterOrEqual(t, c, 0.98)
	}
	for k, i := range []int{0, 2} {
		c := cosine(cut[i], alone[k])
		t.Logf("%s input[%d]: cosine %.6f against the same input without the long ones", name, i, c)
		assert.GreaterOrEqual(t, c, 0.9999)
	}
}

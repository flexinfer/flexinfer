package modelmeta

import (
	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// Retrieval limits of an embedding or rerank lane (brief E3, KT-EMBED-WINDOW,
// validation row gfx906-embed-window-2026-12-01).
//
// Only llama.cpp lanes are derived: llama-server enforces the window per input
// and its rule follows from the flags backend/llamacpp.go renders. At b11847
// (tools/server/server-context.cpp, can_split):
//
//   - --embeddings and --reranking clamp the batch to the ubatch, and an input
//     that cannot be split must fit one ubatch and the slot's context. Over
//     the ubatch the server answers HTTP 500 "input (N tokens) is too large to
//     process", which is how an over-window input reached callers as a 5xx.
//   - --pooling last on a model with a KV cache splits across ubatches, so the
//     limit is the slot's context, exclusive: N tokens need N < n_ctx. A causal
//     reranker splits the same way.
//   - an explicit --parallel N divides the context between N slots; with no
//     --parallel the server runs 4 slots over one unified KV pool and each
//     slot may use the whole context. On a model with a KV cache that pool is
//     shared: inputs in flight together must fit it together, or the server
//     fails every one of them with HTTP 500 "Context size has been exceeded."
//     (seen on gte-qwen2-1p5b-radeonvii with two 1,023-token inputs in one
//     batch). An input alone still fits up to the context, so the limit
//     stands, but the proxy does not truncate on such a lane: inputs cut to
//     exactly the limit are the ones that cannot be held together.
const (
	backendLlamaCpp = "llamacpp"

	// llamaCppDefaultUBatch is llama-server's --ubatch-size default.
	llamaCppDefaultUBatch = 512

	// DefaultRetrievalMaxBatch is the most inputs one embeddings or rerank
	// request may carry when the Model sets no spec.config.maxBatch: the
	// OpenAI embeddings API's own array bound, which OpenAI clients already
	// stay under.
	DefaultRetrievalMaxBatch = 2048
)

// RetrievalLimits is what an embedding or rerank lane accepts per request.
// The zero value means the lane is not a retrieval lane, or its engine's
// limits cannot be derived from the spec.
type RetrievalLimits struct {
	// MaxInputTokens is the most tokens one input may hold, special tokens
	// included. For rerank it bounds the query, one document and the template
	// around them, and is a lower bound of the engine's limit (an encoder
	// reranker takes one token more).
	MaxInputTokens int
	// MaxBatch is the most inputs (documents for rerank) in one request.
	MaxBatch int
	// Truncate is true when the lane accepts "truncate": true on
	// /v1/embeddings: the proxy cuts an over-window input to MaxInputTokens
	// with the lane's own tokenizer.
	Truncate bool
	// Rerank is true for a --reranking lane.
	Rerank bool
	// SharedContext is true when the lane's slots share one KV pool (a
	// --pooling last lane with no spec.config.parallel): MaxInputTokens holds
	// for an input alone, and Truncate is off.
	SharedContext bool
}

// ResolveRetrievalLimits derives a lane's retrieval limits from its spec.
func ResolveRetrievalLimits(spec *aiv1alpha2.ModelSpec) RetrievalLimits {
	if spec == nil || spec.Backend != backendLlamaCpp {
		return RetrievalLimits{}
	}
	embedding := spec.ConfigBool("embedding", false)
	reranking := spec.ConfigBool("reranking", false)
	if !embedding && !reranking {
		return RetrievalLimits{}
	}

	// llama.cpp pads a slot's share up to a multiple of 256, so a context that
	// is not one makes this a lower bound; no lane is deployed that way.
	slotCtx := spec.ConfigInt("contextSize", 0)
	parallel := spec.ConfigInt("parallel", 0)
	if parallel > 1 && slotCtx > 0 {
		slotCtx /= parallel
	}
	ubatch := spec.ConfigInt("ubatchSize", 0)
	if ubatch <= 0 {
		ubatch = llamaCppDefaultUBatch
	}
	if batch := spec.ConfigInt("batchSize", 0); batch > 0 && batch < ubatch {
		ubatch = batch
	}

	limits := RetrievalLimits{Rerank: reranking}
	switch {
	case reranking:
		// Encoder or causal is not in the spec; the smaller of the two rules
		// holds for both.
		limits.MaxInputTokens = ubatch
		if slotCtx > 0 && slotCtx-1 < ubatch {
			limits.MaxInputTokens = slotCtx - 1
		}
	case spec.ConfigString("pooling", "") == "last":
		if slotCtx > 1 {
			limits.MaxInputTokens = slotCtx - 1
		}
		limits.SharedContext = parallel <= 0
	default:
		limits.MaxInputTokens = ubatch
		if slotCtx > 0 && slotCtx < ubatch {
			limits.MaxInputTokens = slotCtx
		}
	}
	if limits.MaxInputTokens <= 0 {
		return RetrievalLimits{}
	}
	limits.MaxBatch = spec.ConfigInt("maxBatch", 0)
	if limits.MaxBatch <= 0 {
		limits.MaxBatch = DefaultRetrievalMaxBatch
	}
	limits.Truncate = !reranking && !limits.SharedContext
	return limits
}

// retrievalServePaths are the paths a llama.cpp retrieval lane answers when
// its Model declares none; nil for every other lane.
func retrievalServePaths(spec *aiv1alpha2.ModelSpec) []string {
	if spec == nil || spec.Backend != backendLlamaCpp {
		return nil
	}
	switch {
	case spec.ConfigBool("reranking", false):
		return []string{"/v1/rerank"}
	case spec.ConfigBool("embedding", false):
		return []string{"/v1/embeddings"}
	}
	return nil
}

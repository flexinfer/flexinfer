package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/k8surl"
	"github.com/flexinfer/flexinfer/pkg/modelmeta"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// Retrieval input window (brief E3 of the December 2026 round, KT-EMBED-WINDOW,
// validation row gfx906-embed-window-2026-12-01).
//
// llama-server refuses an embedding or rerank input that does not fit its
// window, and for an encoder it does so with HTTP 500 ("input (N tokens) is
// too large to process"), failing the whole batch without naming the item.
// On a lane whose window is known (modelmeta.ResolveRetrievalLimits) the proxy:
//
//   - refuses a batch over max_batch with a typed 400 batch_too_large before
//     the lane sees it;
//   - holds back the engine's over-window refusal, finds the item with the
//     lane's own tokenizer and answers a typed 400 input_too_long that names
//     its index and the limit. The engine decides what is too long, so the
//     proxy never refuses an input the lane would have embedded, and a request
//     that fits costs no extra call;
//   - on "truncate": true answers that refusal by cutting each over-window
//     input to the limit the engine named, again with the lane's tokenizer,
//     and sending the request once more with the cut inputs as token arrays.
//     A rerank request, a lane with no known window and a lane whose slots
//     share one context get a typed 400 truncate_unsupported instead.
//
// FLEXINFER_PROXY_INPUT_WINDOW=false turns all of it off.
const (
	envInputWindow = "FLEXINFER_PROXY_INPUT_WINDOW"

	// headerTruncatedInputs is set on the answer to a "truncate": true
	// request: how many of its inputs were cut.
	headerTruncatedInputs = "X-FlexInfer-Truncated-Inputs"

	// inputWindowTokenizeBudget bounds the tokenizer calls made for one
	// request; inputWindowTokenizeParallel is how many run at once.
	inputWindowTokenizeBudget   = 30 * time.Second
	inputWindowTokenizeParallel = 4

	// A text of B bytes holds at most B tokens plus the tokenizer's special
	// tokens and prefix, so a short text is known to fit without a call.
	// inputWindowByteSlack covers those; rerankByteSlack also covers a
	// reranker's prompt template.
	inputWindowByteSlack = 16
	rerankByteSlack      = 256

	// inputWindowTailKeep is how many trailing tokens of a tokenizer answer
	// are kept to recognise the special tokens that close an input.
	inputWindowTailKeep = 8

	maxReportedOverItems = 64

	windowFieldInput     = "input"
	windowFieldDocuments = "documents"
)

// Outcomes for flexinfer_proxy_input_window_total.
const (
	windowTooLong             = "input_too_long"
	windowTruncated           = "truncated"
	windowTruncateUnsupported = "truncate_unsupported"
	windowBatchTooLarge       = "batch_too_large"
)

func inputWindowEnabled() bool {
	v := strings.TrimSpace(os.Getenv(envInputWindow))
	if v == "" {
		return true
	}
	on, err := strconv.ParseBool(v)
	return err != nil || on
}

// inputWindowField names the body field that carries the inputs of a
// retrieval path, "" for every other path.
func inputWindowField(path string) string {
	switch path {
	case "/v1/embeddings":
		return windowFieldInput
	case "/v1/rerank", "/rerank":
		return windowFieldDocuments
	}
	return ""
}

// inputWindowStatus reports whether a status may be the engine's over-window
// refusal: llama-server answers 500 over the ubatch and 400 over the context.
func inputWindowStatus(code int) bool {
	return code == http.StatusBadRequest || code == http.StatusInternalServerError
}

// windowItem is one input of a retrieval request: raw is the item as the
// caller wrote it, a subslice of the body.
type windowItem struct {
	raw  json.RawMessage
	kind windowItemKind
	// tokens is the item's length when kind is windowTokens.
	tokens int
}

type windowItemKind int

const (
	windowText   windowItemKind = iota // a JSON string
	windowTokens                       // an array of token ids
	windowOpaque                       // anything else the engine may accept
)

// parseWindowItems splits a request's input (or documents) value into items:
// a string, an array of token ids, or an array of strings and token arrays.
// ok is false when the value is none of these.
func parseWindowItems(raw json.RawMessage) (items []windowItem, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, false
	}
	switch raw[0] {
	case '"':
		return []windowItem{{raw: raw, kind: windowText}}, true
	case '[':
	default:
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	bare := 0
	for dec.More() {
		var elem json.RawMessage
		if err := dec.Decode(&elem); err != nil {
			return nil, false
		}
		end := int(dec.InputOffset())
		item := windowItem{raw: raw[end-len(elem) : end], kind: windowOpaque}
		switch elem[0] {
		case '"':
			item.kind = windowText
		case '[':
			if n, numeric := tokenArrayLen(item.raw); numeric {
				item.kind, item.tokens = windowTokens, n
			}
		case '{', 't', 'f', 'n':
		default:
			bare++
		}
		items = append(items, item)
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	if bare == 0 {
		return items, true
	}
	// Bare numbers make the whole array one prompt: token ids, or token ids
	// mixed with text.
	whole := windowItem{raw: raw, kind: windowOpaque}
	if bare == len(items) {
		whole.kind, whole.tokens = windowTokens, bare
	}
	return []windowItem{whole}, true
}

// tokenArrayLen reports the length of a JSON array of numbers; numeric is
// false when it holds anything else.
func tokenArrayLen(raw json.RawMessage) (n int, numeric bool) {
	inner := bytes.TrimSpace(raw[1 : len(raw)-1])
	if len(inner) == 0 {
		return 0, true
	}
	if bytes.ContainsAny(inner, `"[{tfn`) {
		return 0, false
	}
	return bytes.Count(inner, []byte{','}) + 1, true
}

// wantsTruncate reads the request's "truncate" field: true or "END" asks for
// truncation. Anything else, like no field at all, does not, and is forwarded
// as the caller wrote it (llama-server ignores the field).
func wantsTruncate(body []byte) bool {
	raw, ok := topLevelValue(body, "truncate")
	if !ok {
		return false
	}
	switch strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`)) {
	case "true", "end":
		return true
	}
	return false
}

type windowCutCtxKey struct{}

// withWindowCut marks a request whose inputs were already cut, so the resend
// is never cut and resent again.
func withWindowCut(ctx context.Context) context.Context {
	return context.WithValue(ctx, windowCutCtxKey{}, true)
}

func windowCutFrom(ctx context.Context) bool {
	v, _ := ctx.Value(windowCutCtxKey{}).(bool)
	return v
}

// inputWindow applies the lane's retrieval input contract to a request about
// to be forwarded. It returns the writer to forward with and a finish func to
// run once forwarding returns; handled is true when it has already answered
// the request. For any other path, or a lane with no known window, it changes
// nothing unless the request asks to truncate.
func (p *Proxy) inputWindow(
	w http.ResponseWriter, r *http.Request, lane string, port int32, body []byte,
) (out http.ResponseWriter, finish func(), handled bool) {
	noop := func() {}
	field := inputWindowField(r.URL.Path)
	if field == "" || r.Method != http.MethodPost || len(body) == 0 || p.client == nil ||
		!strings.Contains(r.Header.Get("Content-Type"), "application/json") || !inputWindowEnabled() {
		return w, noop, false
	}
	ctx := r.Context()
	m := p.peekModel(ctx, lane)
	if m == nil {
		return w, noop, false
	}
	limits := modelmeta.ResolveRetrievalLimits(&m.Spec)
	truncate := wantsTruncate(body) && !windowCutFrom(ctx)

	if limits.MaxInputTokens == 0 {
		if truncate {
			p.refuseInputWindow(w, r, m, limits, windowTruncateUnsupported, validation.CodeTruncateUnsupported, "truncate",
				fmt.Sprintf(`'%s' does not support "truncate": its input window is not known to the proxy. Send the engine's own truncation field instead, or shorten the input.`, m.Name),
				nil)
			return w, noop, true
		}
		return w, noop, false
	}

	raw, _ := topLevelValue(body, field)
	if items, parsed := parseWindowItems(raw); parsed && len(items) > limits.MaxBatch {
		p.refuseInputWindow(w, r, m, limits, windowBatchTooLarge, validation.CodeBatchTooLarge, field,
			fmt.Sprintf("%s has %d items; '%s' accepts at most %d per request", field, len(items), m.Name, limits.MaxBatch),
			func(d *validation.InputWindowDetails) { d.BatchSize = len(items) })
		return w, noop, true
	}

	if truncate && (!limits.Truncate || field != windowFieldInput) {
		message := fmt.Sprintf(`'%s' does not support "truncate" on %s; shorten each document to fit %d tokens with the query`, m.Name, r.URL.Path, limits.MaxInputTokens)
		if limits.SharedContext && field == windowFieldInput {
			message = fmt.Sprintf(`'%s' does not support "truncate": its slots share one context of %d tokens, which cannot hold two inputs cut to the limit at once. Shorten the input to %d tokens.`, m.Name, limits.MaxInputTokens+1, limits.MaxInputTokens)
		}
		p.refuseInputWindow(w, r, m, limits, windowTruncateUnsupported, validation.CodeTruncateUnsupported, "truncate", message, nil)
		return w, noop, true
	}

	iw := &swapCaptureWriter{w: w, header: w.Header().Clone(), hold: inputWindowStatus}
	if truncate {
		// Stands when every input fits; a resend with cut inputs replaces it.
		iw.header.Set(headerTruncatedInputs, "0")
	}
	base := p.laneBaseURL(m.Name, port)
	return iw, func() { p.finishInputWindow(iw, r, m, limits, base, field, body, truncate) }, false
}

// laneBaseURL is where a forward to lane goes: its direct-load target when the
// proxy holds one, else its Service.
func (p *Proxy) laneBaseURL(lane string, port int32) string {
	if dt, ok := p.directLoadTargets.Load(lane); ok {
		return strings.TrimRight(dt, "/")
	}
	return strings.TrimRight(k8surl.ServiceURL(lane, p.namespace, port, true), "/")
}

// refuseInputWindow answers a request that broke the lane's input contract
// with a typed 400 carrying the contract, and counts and logs it.
func (p *Proxy) refuseInputWindow(
	w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, limits modelmeta.RetrievalLimits,
	outcome, code, param, message string, fill func(*validation.InputWindowDetails),
) {
	window := &validation.InputWindowDetails{
		MaxInputTokens: limits.MaxInputTokens,
		MaxBatch:       limits.MaxBatch,
		Truncate:       limits.Truncate,
	}
	if fill != nil {
		fill(window)
	}
	inputWindowTotal.WithLabelValues(m.Name, outcome).Inc()
	attrs := []any{
		"event", "input_window", "model", m.Name, "outcome", outcome, "path", r.URL.Path,
		"max_input_tokens", window.MaxInputTokens,
	}
	if window.Index != nil {
		attrs = append(attrs, "index", *window.Index, "tokens", *window.Tokens, "over", len(window.Over))
	}
	slog.Info("input window", append(attrs, callerIdentityFrom(r).logAttrs()...)...)

	details := p.laneDetails(m, laneError{code: code, retryAfter: -1}, time.Now())
	details.InputWindow = window
	validation.WriteErrorWithDetails(w, http.StatusBadRequest, message, validation.ErrorTypeInvalidRequest, code, param, details)
}

// cutWindowInputs cuts every input of an embeddings request that is over
// limit tokens and returns the body to resend and how many were cut. A cut
// input goes out as a token array; the others stay as the caller wrote them.
func (p *Proxy) cutWindowInputs(
	ctx context.Context, base string, m *aiv1alpha2.Model, body []byte, items []windowItem, limit int,
) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, inputWindowTokenizeBudget)
	defer cancel()
	suffix, err := p.laneSuffixTokens(ctx, base, m)
	if err != nil {
		return nil, 0, err
	}

	replaced := map[int]json.RawMessage{}
	replace := func(i int, toks laneTokens) {
		if toks.n > limit {
			replaced[i], _ = json.Marshal(cutTokens(toks, suffix, limit))
		}
	}
	var texts []int
	for i, it := range items {
		switch {
		case it.kind == windowText && len(it.raw)+inputWindowByteSlack > limit:
			texts = append(texts, i)
		case it.kind == windowTokens && it.tokens > limit:
			var ids []int
			if err := json.Unmarshal(it.raw, &ids); err == nil {
				replace(i, laneTokens{n: len(ids), head: ids[:min(len(ids), limit)], tail: ids[max(0, len(ids)-inputWindowTailKeep):]})
			}
		}
	}
	// Each answer is cut and encoded as it arrives, so the heads of inputs
	// that fit are never held.
	if err := p.laneTokenizeAll(ctx, base, items, texts, tokenizeOptions{addSpecial: true, parseSpecial: true, keep: limit}, replace); err != nil {
		return nil, 0, err
	}
	if len(replaced) == 0 {
		return body, 0, nil
	}
	var input bytes.Buffer
	input.WriteByte('[')
	for i, it := range items {
		if i > 0 {
			input.WriteByte(',')
		}
		if rep, ok := replaced[i]; ok {
			input.Write(rep)
		} else {
			input.Write(it.raw)
		}
	}
	input.WriteByte(']')
	rewritten, ok := setTopLevelField(body, windowFieldInput, input.Bytes())
	if !ok {
		return nil, 0, errors.New("request body is not one JSON object")
	}
	return rewritten, len(replaced), nil
}

// cutTokens shortens an over-window input to limit tokens: its head, closed
// by the special tokens the tokenizer ends every input with (a BERT [SEP], a
// last-token pooler's EOS) when the input ended with them.
func cutTokens(toks laneTokens, suffix []int, limit int) []int {
	head := toks.head[:min(len(toks.head), limit)]
	if n := len(suffix); n > 0 && n < limit && len(toks.tail) >= n && slices.Equal(toks.tail[len(toks.tail)-n:], suffix) {
		return append(slices.Clone(head[:limit-n]), suffix...)
	}
	return head
}

// laneTokens is one tokenizer answer, bounded: the token count, the first
// tokens up to the caller's keep, and the last inputWindowTailKeep.
type laneTokens struct {
	n    int
	head []int
	tail []int
}

// laneSpecials caches the special tokens a lane's tokenizer closes an input
// with, for one generation of its Model.
type laneSpecials struct {
	uid        types.UID
	generation int64
	suffix     []int
}

// laneSuffixTokens returns the special tokens the lane's tokenizer appends to
// every input, learned once per Model generation by tokenizing a probe with
// and without special tokens.
func (p *Proxy) laneSuffixTokens(ctx context.Context, base string, m *aiv1alpha2.Model) ([]int, error) {
	if cached, ok := p.windowSpecials.Load(m.Name); ok && cached.uid == m.UID && cached.generation == m.Generation {
		return cached.suffix, nil
	}
	probe := json.RawMessage(`"a"`)
	with, err := p.laneTokenize(ctx, base, probe, tokenizeOptions{addSpecial: true, parseSpecial: true, keep: inputWindowTailKeep})
	if err != nil {
		return nil, err
	}
	without, err := p.laneTokenize(ctx, base, probe, tokenizeOptions{parseSpecial: true, keep: inputWindowTailKeep})
	if err != nil {
		return nil, err
	}
	var suffix []int
	if n := len(without.head); n > 0 && with.n <= inputWindowTailKeep && without.n <= inputWindowTailKeep {
		for at := 0; at+n <= len(with.head); at++ {
			if slices.Equal(with.head[at:at+n], without.head) {
				suffix = slices.Clone(with.head[at+n:])
				break
			}
		}
	}
	p.windowSpecials.Store(m.Name, laneSpecials{uid: m.UID, generation: m.Generation, suffix: suffix})
	return suffix, nil
}

// tokenizeOptions are one /tokenize call's settings. llama-server tokenizes an
// embeddings input with special tokens added and special-token text parsed;
// a rerank query or document is tokenized bare, as plain text.
type tokenizeOptions struct {
	addSpecial   bool
	parseSpecial bool
	// keep is how many leading tokens of the answer to retain.
	keep int
}

// laneTokenizeAll tokenizes items[i] for each i in which, a few at a time,
// and hands each answer to each, one call at a time. The first failure ends
// the batch.
func (p *Proxy) laneTokenizeAll(
	ctx context.Context, base string, items []windowItem, which []int, opts tokenizeOptions, each func(i int, toks laneTokens),
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
		slots    = make(chan struct{}, inputWindowTokenizeParallel)
	)
	for _, i := range which {
		slots <- struct{}{}
		if ctx.Err() != nil {
			<-slots
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			toks, err := p.laneTokenize(ctx, base, items[i].raw, opts)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				return
			}
			each(i, toks)
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

// laneTokenize asks the lane's llama-server to tokenize content, a JSON
// string, and reads the answer as a stream so an input of any length costs
// opts.keep tokens of memory.
func (p *Proxy) laneTokenize(ctx context.Context, base string, content json.RawMessage, opts tokenizeOptions) (laneTokens, error) {
	var body bytes.Buffer
	body.Grow(len(content) + 64)
	body.WriteString(`{"content":`)
	body.Write(content)
	body.WriteString(`,"add_special":`)
	body.WriteString(strconv.FormatBool(opts.addSpecial))
	body.WriteString(`,"parse_special":`)
	body.WriteString(strconv.FormatBool(opts.parseSpecial))
	body.WriteByte('}')
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/tokenize", &body)
	if err != nil {
		return laneTokens{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return laneTokens{}, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return laneTokens{}, fmt.Errorf("tokenize: HTTP %d", resp.StatusCode)
	}
	return decodeLaneTokens(resp.Body, opts.keep)
}

// decodeLaneTokens reads {"tokens":[id,…]} without holding the array.
func decodeLaneTokens(r io.Reader, keep int) (laneTokens, error) {
	malformed := errors.New("tokenize: malformed answer")
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return laneTokens{}, malformed
	}
	var out laneTokens
	found := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return laneTokens{}, malformed
		}
		if key != "tokens" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return laneTokens{}, malformed
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return laneTokens{}, malformed
		}
		found = true
		for dec.More() {
			tok, err := dec.Token()
			id, isNumber := tok.(float64)
			if err != nil || !isNumber {
				return laneTokens{}, malformed
			}
			out.n++
			if len(out.head) < keep {
				out.head = append(out.head, int(id))
			}
			if len(out.tail) == inputWindowTailKeep {
				copy(out.tail, out.tail[1:])
				out.tail = out.tail[:inputWindowTailKeep-1]
			}
			out.tail = append(out.tail, int(id))
		}
		if _, err := dec.Token(); err != nil {
			return laneTokens{}, malformed
		}
	}
	if !found {
		return laneTokens{}, malformed
	}
	return out, nil
}

// engineRefusal is llama-server's over-window refusal: the refused input's
// token count and the most the engine would have accepted.
type engineRefusal struct {
	tokens int
	max    int
}

// llama-server's over-window messages at b11847 (server-context.cpp): an
// input that cannot be split and is over the ubatch (HTTP 500) or over the
// slot's context (HTTP 400), and one that can be split but leaves no room in
// the context (HTTP 400, refused from n_ctx tokens up). Unchanged at b13034.
// The context-overflow reroute reads the two 400s too (isContextLengthError):
// a chat or completion prompt can be split, so it gets the third.
var (
	reOverUBatch   = regexp.MustCompile(`input \((\d+) tokens\) is too large to process\. increase the physical batch size \(current batch size: (\d+)\)`)
	reOverContext  = regexp.MustCompile(`input \((\d+) tokens\) is larger than the max context size \((\d+) tokens\)`)
	reFillsContext = regexp.MustCompile(`request \((\d+) tokens\) exceeds the available context size \((\d+) tokens\)`)
)

// llamaCppWindowRefusal reads a held-back answer as llama-server's over-window
// refusal; ok is false for every other error.
func llamaCppWindowRefusal(status int, body []byte) (engineRefusal, bool) {
	msg := runtimeErrorMessage(body)
	pick := func(re *regexp.Regexp, exclusive bool) (engineRefusal, bool) {
		match := re.FindStringSubmatch(msg)
		if match == nil {
			return engineRefusal{}, false
		}
		tokens, _ := strconv.Atoi(match[1])
		limit, _ := strconv.Atoi(match[2])
		if exclusive {
			limit--
		}
		return engineRefusal{tokens: tokens, max: limit}, tokens > 0 && limit > 0
	}
	if status == http.StatusInternalServerError {
		return pick(reOverUBatch, false)
	}
	if refusal, ok := pick(reOverContext, false); ok {
		return refusal, true
	}
	return pick(reFillsContext, true)
}

// finishInputWindow releases a held-back answer. The engine's over-window
// refusal is answered by cutting the inputs and sending the request once more
// when the caller asked to truncate, else by a typed 400 input_too_long;
// anything else reaches the caller unchanged. body is the request as it was
// forwarded.
func (p *Proxy) finishInputWindow(
	iw *swapCaptureWriter, r *http.Request, m *aiv1alpha2.Model, limits modelmeta.RetrievalLimits,
	base, field string, body []byte, truncate bool,
) {
	if !iw.captured() {
		return
	}
	ctx := r.Context()
	// A body cut short by a dying upstream is not a refusal to act on.
	refusal, over := llamaCppWindowRefusal(iw.status, iw.buf.Bytes())
	if !over || !json.Valid(iw.buf.Bytes()) || ctx.Err() != nil {
		_ = iw.flushCaptured()
		return
	}
	if refusal.max != limits.MaxInputTokens {
		// The engine's number is the one an input has to fit. A rerank
		// lane's descriptor is a lower bound by design; anywhere else a
		// difference means retrieval.go no longer matches the engine.
		if !limits.Rerank {
			slog.Warn("input window: the engine's limit differs from the lane's descriptor",
				"model", m.Name, "engine_max_input_tokens", refusal.max, "descriptor_max_input_tokens", limits.MaxInputTokens)
		}
		limits.MaxInputTokens = refusal.max
	}
	raw, _ := topLevelValue(body, field)
	raw = bytes.TrimSpace(raw)
	items, parsed := parseWindowItems(raw)

	cutFailed := false
	if truncate && parsed {
		cutBody, cut, err := p.cutWindowInputs(ctx, base, m, body, items, refusal.max)
		switch {
		case err != nil:
			cutFailed = true
			slog.Warn("input window: the lane's tokenizer did not answer; the inputs were not cut", "model", m.Name, "error", err)
		case cut > 0:
			// The refusal is dropped and the cut request sent once.
			iw.capture = false
			iw.buf.Reset()
			iw.w.Header().Set(headerTruncatedInputs, strconv.Itoa(cut))
			inputWindowTotal.WithLabelValues(m.Name, windowTruncated).Inc()
			slog.Info("input window", append([]any{
				"event", "input_window", "model", m.Name, "outcome", windowTruncated, "path", r.URL.Path,
				"max_input_tokens", refusal.max, "truncated", cut, "batch", len(items),
			}, callerIdentityFrom(r).logAttrs()...)...)
			resend := r.Clone(withWindowCut(ctx))
			resend.Body = io.NopCloser(bytes.NewReader(cutBody))
			resend.ContentLength = int64(len(cutBody))
			p.serveProxy(iw.w, resend, m.Name)
			return
		}
	}

	var found []validation.InputWindowItem
	if parsed {
		found = p.locateOverWindow(ctx, base, field, body, items, refusal)
	}
	// A lone string or token array is the input itself, not item 0 of a list.
	lone := parsed && len(items) == 1 && bytes.Equal(items[0].raw, raw)
	param, what, tokens := field, "an input", refusal.tokens
	switch {
	case lone:
		what = field
	case len(found) > 0:
		param = fmt.Sprintf("%s[%d]", field, found[0].Index)
		what, tokens = param, found[0].Tokens
	}
	message := fmt.Sprintf("%s is %d tokens; '%s' accepts at most %d tokens per input", what, tokens, m.Name, limits.MaxInputTokens)
	switch {
	case field == windowFieldDocuments:
		message += " (the query, one document and the rerank template together). Shorten the document."
	case cutFailed:
		message += `. "truncate" was asked for, but the lane's tokenizer did not answer; retry, or shorten it.`
	case limits.Truncate && !wantsTruncate(body):
		message += `. Shorten it, or send "truncate": true.`
	default:
		message += ". Shorten it."
	}

	iw.capture = false
	iw.buf.Reset()
	iw.copyHeader()
	iw.w.Header().Del("Content-Length")
	iw.w.Header().Del(headerTruncatedInputs)
	p.refuseInputWindow(iw.w, r, m, limits, windowTooLong, validation.CodeInputTooLong, param, message,
		func(d *validation.InputWindowDetails) {
			if len(found) == 0 {
				return
			}
			d.Index, d.Tokens = &found[0].Index, &found[0].Tokens
			d.Over = found[:min(len(found), maxReportedOverItems)]
		})
}

// locateOverWindow finds the over-window items of a refused request with the
// lane's tokenizer, in input order. It returns nil when it cannot tell (the
// tokenizer did not answer, or the input is in a shape it does not split).
func (p *Proxy) locateOverWindow(
	ctx context.Context, base, field string, body []byte, items []windowItem, refusal engineRefusal,
) []validation.InputWindowItem {
	switch len(items) {
	case 0:
		return nil
	case 1:
		// The engine counted the only item itself.
		return []validation.InputWindowItem{{Index: 0, Tokens: refusal.tokens}}
	}
	ctx, cancel := context.WithTimeout(ctx, inputWindowTokenizeBudget)
	defer cancel()
	if field == windowFieldDocuments {
		return p.locateOverWindowDocuments(ctx, base, body, items, refusal)
	}

	counts := map[int]int{}
	var texts []int
	for i, it := range items {
		switch {
		case it.kind == windowTokens:
			counts[i] = it.tokens
		case it.kind == windowText && len(it.raw)+inputWindowByteSlack > refusal.max:
			texts = append(texts, i)
		}
	}
	err := p.laneTokenizeAll(ctx, base, items, texts, tokenizeOptions{addSpecial: true, parseSpecial: true},
		func(i int, toks laneTokens) { counts[i] = toks.n })
	if err != nil {
		slog.Warn("input window: the lane's tokenizer did not answer; the refusal names no item", "error", err)
		return nil
	}
	var found []validation.InputWindowItem
	for i := range items {
		if n := counts[i]; n > refusal.max {
			found = append(found, validation.InputWindowItem{Index: i, Tokens: n})
		}
	}
	return found
}

// locateOverWindowDocuments estimates which documents of a refused rerank
// request are over the window. The engine counts the query, a document and
// its rerank template together and reports that total for one refused
// document. The proxy counts the query and each document as the engine
// tokenizes them (bare, special-token text as plain text) and takes the
// template's share from the document whose own count comes closest to the
// reported total from below. On a lane that renders a chat template around
// the pair a count can differ by a token at a boundary, so the totals of the
// other documents are estimates.
func (p *Proxy) locateOverWindowDocuments(
	ctx context.Context, base string, body []byte, items []windowItem, refusal engineRefusal,
) []validation.InputWindowItem {
	query, ok := topLevelValue(body, "query")
	if !ok || len(query) == 0 || query[0] != '"' {
		return nil
	}
	bare := tokenizeOptions{}
	queryTokens, err := p.laneTokenize(ctx, base, query, bare)
	if err != nil {
		return nil
	}
	counts := map[int]int{}
	var texts []int
	for i, it := range items {
		if it.kind == windowText && len(query)+len(it.raw)+rerankByteSlack > refusal.max {
			texts = append(texts, i)
		}
	}
	if err := p.laneTokenizeAll(ctx, base, items, texts, bare, func(i int, toks laneTokens) { counts[i] = toks.n }); err != nil {
		return nil
	}
	overhead := -1
	for _, i := range texts {
		if own := queryTokens.n + counts[i]; own <= refusal.tokens && (overhead < 0 || refusal.tokens-own < overhead) {
			overhead = refusal.tokens - own
		}
	}
	if overhead < 0 {
		return nil
	}
	var found []validation.InputWindowItem
	for _, i := range texts {
		if total := queryTokens.n + counts[i] + overhead; total > refusal.max {
			found = append(found, validation.InputWindowItem{Index: i, Tokens: total})
		}
	}
	return found
}

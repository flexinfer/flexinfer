// Package validation provides OpenAI-compatible error handling and request validation.
package validation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

// OpenAI error types
const (
	// ErrorTypeInvalidRequest indicates a malformed or invalid request.
	ErrorTypeInvalidRequest = "invalid_request_error"

	// ErrorTypeNotFound indicates a requested resource was not found.
	ErrorTypeNotFound = "not_found_error"

	// ErrorTypeRateLimit indicates rate limiting has been exceeded.
	ErrorTypeRateLimit = "rate_limit_error"

	// ErrorTypeServer indicates an internal server error.
	ErrorTypeServer = "server_error"

	// ErrorTypeServiceUnavailable indicates the service is temporarily unavailable.
	ErrorTypeServiceUnavailable = "service_unavailable_error"

	// ErrorTypeTimeout indicates a request timeout.
	ErrorTypeTimeout = "timeout_error"
)

// OpenAI error codes
const (
	CodeInvalidRequestError  = "invalid_request_error"
	CodeModelNotFound        = "model_not_found"
	CodeInvalidModel         = "invalid_model"
	CodeInvalidAPIKey        = "invalid_api_key"
	CodeRateLimitExceeded    = "rate_limit_exceeded"
	CodeServerError          = "server_error"
	CodeServiceUnavailable   = "service_unavailable"
	CodeTimeout              = "timeout"
	CodeQueueFull            = "queue_full"
	CodeActivationFailed     = "activation_failed"
	CodeMethodNotAllowed     = "method_not_allowed"
	CodeMissingRequiredField = "missing_required_field"
	CodeInvalidFieldValue    = "invalid_field_value"
	CodeValidationError      = "validation_error"
	// CodeUnsupportedParameter: the target cannot honour a request field at
	// all (OpenAI's code for it). The proxy and the whispercpp runtime ingress
	// answer it for a transcription field whisper-server does not read
	// (`hotwords`) or this lane lacks the model for (`vad_filter`), instead of
	// forwarding a field the server would silently ignore.
	CodeUnsupportedParameter = "unsupported_parameter"
)

// Codes of the flexinfer state envelope (docs/specs/proxy-api.md, "Error
// envelope"). Every error the proxy itself originates carries one of these
// plus the FlexInferDetails block, so a caller decides from code and
// retry_after_seconds instead of matching message text. CodeQueueFull above is
// the queue_full member of the set.
const (
	// CodeModelColdStarting: the lane is not Ready and nothing blocks it from
	// starting (scaled to zero, Pending or Loading). Retrying works.
	CodeModelColdStarting = "model_cold_starting"
	// CodeModelParked: the lane is parked, behind a warm primary it can never
	// outrank (503) or de-advertised with spec.litellm.enabled=false (404).
	CodeModelParked = "model_parked"
	// CodeModelPreempted: the lane lost its shared GPU to a peer and waits for
	// the election to give it back.
	CodeModelPreempted = "model_preempted"
	// CodeModelFailed: the lane is in Phase Failed; retrying cannot help until
	// the operator or the controller recovers it.
	CodeModelFailed = "model_failed"
	// CodeLaneUnresponsive: the lane breaker is open after silent requests.
	CodeLaneUnresponsive = "lane_unresponsive"
	// CodeContextOverflow: the prompt is over the lane's context and its
	// overflow lane (flexinfer.ai/context-overflow-to) cannot take it now.
	CodeContextOverflow = "context_overflow"
	// CodeAdmissionRejected: the proxy's admission filter refused the request
	// before forwarding it (flexinfer.ai/admission, 413).
	CodeAdmissionRejected = "admission_rejected"
	// CodeStalledLoad: the lane's weight load stopped making progress.
	CodeStalledLoad = "stalled_load"
	// CodeDiarizationNotCertified: a transcription asked for speakers
	// (diarize=true) but the ASR lane has no diarization lane whose GPUProfile
	// certifies the pyannote backend (D5-a). The model's descriptor (GET
	// /v1/models/{name}, flexinfer.diarization) carries the same code and
	// reason; retrying cannot help until the profile is certified.
	CodeDiarizationNotCertified = "diarization_not_certified"
	// CodeInputTooLong: one input of an embeddings or rerank request holds
	// more tokens than the lane accepts. The error's param names the item
	// ("input[3]", "documents[3]") and flexinfer.input_window carries its
	// index, its token count and the lane's max_input_tokens. Shorten the
	// item, or send "truncate": true where the lane's descriptor allows it.
	CodeInputTooLong = "input_too_long"
	// CodeBatchTooLarge: an embeddings or rerank request carries more inputs
	// than the lane's max_batch (flexinfer.input_window.max_batch).
	CodeBatchTooLarge = "batch_too_large"
	// CodeTruncateUnsupported: the request set "truncate": true on a lane or
	// path that cannot truncate (its descriptor has no "truncate": true).
	CodeTruncateUnsupported = "truncate_unsupported"
)

// DefaultRetryAfterSeconds is the Retry-After a 503 carries when its writer
// names none. Every 503 has one, so a client never has to guess a backoff.
const DefaultRetryAfterSeconds = 5

// OpenAIError represents an error in OpenAI API format.
//
// FlexInfer is the flexinfer extension carried by errors the proxy originates
// for a lane: what state the lane is in, how long until it can serve and when
// to retry. It is omitempty so errors that are not about a lane keep the plain
// OpenAI shape.
type OpenAIError struct {
	Message   string            `json:"message"`
	Type      string            `json:"type"`
	Param     *string           `json:"param,omitempty"`
	Code      string            `json:"code"`
	FlexInfer *FlexInferDetails `json:"flexinfer,omitempty"`
}

// FlexInferDetails is the lane state attached to a proxy-originated error. All
// six keys are always present; a value the proxy does not know is null rather
// than absent, so clients can rely on the shape.
type FlexInferDetails struct {
	// Phase is the Model's status.phase (Idle, Pending, Loading, Ready,
	// Preempted, Failed) when the error was written.
	Phase *string `json:"phase"`
	// LoadingSubstage is status.loadingSubstage (ImagePulling, Initializing,
	// LoadingWeights, Compiling, HealthCheckPending, Preempted).
	LoadingSubstage *string `json:"loading_substage"`
	// ETASeconds estimates how long until the lane is Ready: the lane's
	// cold-start p50 minus the time its current load has run. Null when the
	// proxy has no load history for the lane or readiness does not depend on
	// time (Failed, parked, preempted).
	ETASeconds *int `json:"eta_seconds"`
	// RetryAfterSeconds equals the Retry-After header when one is sent.
	RetryAfterSeconds *int `json:"retry_after_seconds"`
	// RerouteTo names an equivalent lane the caller may use instead
	// (flexinfer.ai/unavailable-reroute-to, or the context-overflow lane).
	RerouteTo *string `json:"reroute_to"`
	// QueuePosition is the caller's 1-based place in the lane's QoS queue on
	// a queue_full refusal from a lane that enforces QoS classes; null
	// otherwise.
	QueuePosition *int `json:"queue_position"`
	// InputWindow is set on input_too_long, batch_too_large and
	// truncate_unsupported: the lane's input contract and the offending
	// items. Omitted on every other error.
	InputWindow *InputWindowDetails `json:"input_window,omitempty"`
}

// InputWindowDetails is the input contract a retrieval request broke.
type InputWindowDetails struct {
	// MaxInputTokens is the most tokens one input may hold on this lane, 0
	// when the lane's window is not known to the proxy.
	MaxInputTokens int `json:"max_input_tokens"`
	// MaxBatch is the most inputs one request may carry, 0 when not bounded.
	MaxBatch int `json:"max_batch"`
	// Truncate is true when the lane accepts "truncate": true.
	Truncate bool `json:"truncate"`
	// Index is the first over-window item of the request's input (or
	// documents) array; null on other codes, and when the engine refused the
	// request but the proxy could not tell which item it was.
	Index *int `json:"index"`
	// Tokens is that item's token count as the lane's tokenizer counts it,
	// special tokens included; null when Index is.
	Tokens *int `json:"tokens"`
	// Over lists every over-window item, the first 64 at most.
	Over []InputWindowItem `json:"over,omitempty"`
	// BatchSize is the request's input count on batch_too_large.
	BatchSize int `json:"batch_size,omitempty"`
}

// InputWindowItem is one over-window input.
type InputWindowItem struct {
	Index  int `json:"index"`
	Tokens int `json:"tokens"`
}

// OpenAIErrorResponse is the top-level error response structure.
//
// Admission is a flexinfer extension populated on 413 admission rejections so
// clients can render a structured affordance ("your prompt is N tokens over
// budget — truncate to M?") instead of a generic error. The field is
// omitempty so existing clients that only parse `error` see no shape change.
// See docs/planning/context-bounded-admission-spec.md and the F4 brainstorm
// (F4-413-as-feature).
type OpenAIErrorResponse struct {
	Error     OpenAIError       `json:"error"`
	Admission *AdmissionDetails `json:"admission,omitempty"`
}

// AdmissionDetails is the structured payload attached to a 413 admission
// rejection. All token counts are estimator outputs from the proxy admission
// filter; clients should treat them as conservative upper bounds, not exact
// runtime tokenizer results.
type AdmissionDetails struct {
	// Model is the lane the request targeted.
	Model string `json:"model"`

	// TokensBudget is the effective ceiling (raw context window with the
	// configured safety margin applied) the request was compared against.
	TokensBudget int `json:"tokens_budget"`

	// TokensSubmitted is estimated_prompt_tokens + max_tokens — the total
	// budget the request asked for.
	TokensSubmitted int `json:"tokens_submitted"`

	// TokensOver is TokensSubmitted - TokensBudget. Always positive on a
	// rejection.
	TokensOver int `json:"tokens_over"`

	// SuggestTruncateTo is the largest prompt size (in estimated tokens) that
	// would have fit given the current max_tokens reservation. Zero when
	// max_tokens alone meets or exceeds the budget — in that case the client
	// should reduce max_tokens, not the prompt.
	SuggestTruncateTo int `json:"suggest_truncate_to"`

	// ContextWindow is the lane's raw declared context window before the
	// safety margin was applied. Surfaced so clients can show "X of Y" rather
	// than just the post-margin budget.
	ContextWindow int `json:"context_window"`
}

// NewError creates a new OpenAI error with the given parameters.
func NewError(message, errorType, code string) *OpenAIErrorResponse {
	return &OpenAIErrorResponse{
		Error: OpenAIError{
			Message: message,
			Type:    errorType,
			Code:    code,
		},
	}
}

// NewErrorWithParam creates a new OpenAI error with a parameter field.
func NewErrorWithParam(message, errorType, code, param string) *OpenAIErrorResponse {
	return &OpenAIErrorResponse{
		Error: OpenAIError{
			Message: message,
			Type:    errorType,
			Param:   &param,
			Code:    code,
		},
	}
}

// WriteError writes an OpenAI-format error response to the http.ResponseWriter.
func WriteError(w http.ResponseWriter, statusCode int, message, errorType, code string) {
	resp := NewError(message, errorType, code)
	writeJSONError(w, statusCode, resp)
}

// WriteErrorWithParam writes an OpenAI-format error response with a param field.
func WriteErrorWithParam(w http.ResponseWriter, statusCode int, message, errorType, code, param string) {
	resp := NewErrorWithParam(message, errorType, code, param)
	writeJSONError(w, statusCode, resp)
}

// WriteErrorWithDetails writes an OpenAI-format error carrying the flexinfer
// lane-state block. param is omitted when empty. On a 503 the Retry-After
// header and details.RetryAfterSeconds are kept equal (see writeJSONError).
func WriteErrorWithDetails(w http.ResponseWriter, statusCode int, message, errorType, code, param string, details *FlexInferDetails) {
	resp := NewError(message, errorType, code)
	if param != "" {
		resp.Error.Param = &param
	}
	resp.Error.FlexInfer = details
	writeJSONError(w, statusCode, resp)
}

// WriteAdmissionError writes a 413 Payload Too Large response with the
// OpenAI-format error body AND the flexinfer-specific admission extension
// populated. The status code and error type are fixed because this helper
// exists solely for the context-bounded admission filter; flexinfer is the
// lane-state block, nil to omit it.
func WriteAdmissionError(w http.ResponseWriter, message, code string, details AdmissionDetails, flexinfer *FlexInferDetails) {
	resp := &OpenAIErrorResponse{
		Error: OpenAIError{
			Message:   message,
			Type:      ErrorTypeInvalidRequest,
			Code:      code,
			FlexInfer: flexinfer,
		},
		Admission: &details,
	}
	writeJSONError(w, http.StatusRequestEntityTooLarge, resp)
}

// writeJSONError marshals and writes the error response. Every 503 leaves with
// a Retry-After header: the one the writer set, else the details block's
// retry_after_seconds, else DefaultRetryAfterSeconds; the block then mirrors
// the header.
func writeJSONError(w http.ResponseWriter, statusCode int, resp *OpenAIErrorResponse) {
	if statusCode == http.StatusServiceUnavailable {
		ensureRetryAfter(w, resp)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	// Best-effort: if we can't write the error response, the client likely disconnected.
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		// Nothing else to do here; headers are already written.
		return
	}
}

func ensureRetryAfter(w http.ResponseWriter, resp *OpenAIErrorResponse) {
	details := resp.Error.FlexInfer
	secs := 0
	if v, err := strconv.Atoi(w.Header().Get("Retry-After")); err == nil && v > 0 {
		secs = v
	} else if details != nil && details.RetryAfterSeconds != nil && *details.RetryAfterSeconds > 0 {
		secs = *details.RetryAfterSeconds
	} else {
		secs = DefaultRetryAfterSeconds
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	if details != nil {
		details.RetryAfterSeconds = &secs
	}
}

// Common error responses as convenience functions

// errorClass bundles the fixed (status, type, code) triple that a convenience
// writer emits. Declaring the triples as a table keeps the OpenAI error
// contract — the exact status/type/code each helper produces — auditable in
// one place and removes the per-helper repetition of the WriteError call.
type errorClass struct {
	status  int
	errType string
	code    string
}

// write emits the class's fixed status/type/code with the given message.
func (c errorClass) write(w http.ResponseWriter, message string) {
	WriteError(w, c.status, message, c.errType, c.code)
}

// writeParam is write with an OpenAI `param` field attached.
func (c errorClass) writeParam(w http.ResponseWriter, message, param string) {
	WriteErrorWithParam(w, c.status, message, c.errType, c.code, param)
}

// The set of error classes the convenience writers map onto. Each entry is the
// (status, type, code) contract for a category of failure.
var (
	classBadRequest         = errorClass{http.StatusBadRequest, ErrorTypeInvalidRequest, CodeInvalidRequestError}
	classMissingField       = errorClass{http.StatusBadRequest, ErrorTypeInvalidRequest, CodeMissingRequiredField}
	classInvalidFieldValue  = errorClass{http.StatusBadRequest, ErrorTypeInvalidRequest, CodeInvalidFieldValue}
	classUnsupportedParam   = errorClass{http.StatusBadRequest, ErrorTypeInvalidRequest, CodeUnsupportedParameter}
	classNotFound           = errorClass{http.StatusNotFound, ErrorTypeNotFound, CodeModelNotFound}
	classMethodNotAllowed   = errorClass{http.StatusMethodNotAllowed, ErrorTypeInvalidRequest, CodeMethodNotAllowed}
	classInternal           = errorClass{http.StatusInternalServerError, ErrorTypeServer, CodeServerError}
	classServiceUnavailable = errorClass{http.StatusServiceUnavailable, ErrorTypeServiceUnavailable, CodeServiceUnavailable}
	classQueueFull          = errorClass{http.StatusServiceUnavailable, ErrorTypeServiceUnavailable, CodeQueueFull}
	classActivationFailed   = errorClass{http.StatusServiceUnavailable, ErrorTypeServiceUnavailable, CodeActivationFailed}
	classTimeout            = errorClass{http.StatusGatewayTimeout, ErrorTypeTimeout, CodeTimeout}
	classRateLimit          = errorClass{http.StatusTooManyRequests, ErrorTypeRateLimit, CodeRateLimitExceeded}
	classUnauthorized       = errorClass{http.StatusUnauthorized, ErrorTypeInvalidRequest, CodeInvalidAPIKey}
)

// WriteBadRequest writes a 400 Bad Request error.
func WriteBadRequest(w http.ResponseWriter, message string) {
	classBadRequest.write(w, message)
}

// WriteBadRequestWithCode writes a 400 Bad Request error with a specific code.
func WriteBadRequestWithCode(w http.ResponseWriter, message, code string) {
	WriteError(w, classBadRequest.status, message, classBadRequest.errType, code)
}

// WriteMissingField writes a 400 Bad Request error for a missing required field.
func WriteMissingField(w http.ResponseWriter, fieldName string) {
	classMissingField.writeParam(w, "Missing required field: "+fieldName, fieldName)
}

// WriteInvalidFieldValue writes a 400 Bad Request error for an invalid field value.
func WriteInvalidFieldValue(w http.ResponseWriter, fieldName, reason string) {
	classInvalidFieldValue.writeParam(w, "Invalid value for field '"+fieldName+"': "+reason, fieldName)
}

// WriteUnsupportedParameter writes a 400 Bad Request error for a field the
// target cannot honour.
func WriteUnsupportedParameter(w http.ResponseWriter, fieldName, reason string) {
	classUnsupportedParam.writeParam(w, "Unsupported field '"+fieldName+"': "+reason, fieldName)
}

// WriteNotFound writes a 404 Not Found error.
func WriteNotFound(w http.ResponseWriter, message string) {
	classNotFound.write(w, message)
}

// WriteModelNotFound writes a 404 Not Found error for a missing model.
func WriteModelNotFound(w http.ResponseWriter, modelName string) {
	classNotFound.writeParam(w, "Model '"+modelName+"' not found", "model")
}

// WriteMethodNotAllowed writes a 405 Method Not Allowed error.
func WriteMethodNotAllowed(w http.ResponseWriter, method string) {
	classMethodNotAllowed.write(w, "Method "+method+" not allowed")
}

// WriteInternalError writes a 500 Internal Server Error.
func WriteInternalError(w http.ResponseWriter, message string) {
	classInternal.write(w, message)
}

// WriteServiceUnavailable writes a 503 Service Unavailable error.
func WriteServiceUnavailable(w http.ResponseWriter, message string) {
	classServiceUnavailable.write(w, message)
}

// WriteQueueFull writes a 503 Service Unavailable error for queue overflow.
func WriteQueueFull(w http.ResponseWriter) {
	classQueueFull.write(w, "Service overloaded, please retry")
}

// WriteActivationFailed writes a 503 Service Unavailable error for failed model activation.
func WriteActivationFailed(w http.ResponseWriter, message string) {
	classActivationFailed.write(w, message)
}

// WriteTimeout writes a 504 Gateway Timeout error.
func WriteTimeout(w http.ResponseWriter, message string) {
	classTimeout.write(w, message)
}

// WriteColdStartTimeout writes a 504 Gateway Timeout error for cold start timeout.
func WriteColdStartTimeout(w http.ResponseWriter, waitedDuration string) {
	classTimeout.write(w, "Timeout waiting for model to become ready (waited "+waitedDuration+")")
}

// WriteGPUGroupTimeout writes a 504 Gateway Timeout error for GPUGroup activation timeout.
func WriteGPUGroupTimeout(w http.ResponseWriter, waitedDuration string) {
	classTimeout.write(w, "Timeout waiting for model to become active (waited "+waitedDuration+")")
}

// WriteRateLimited writes a 429 Too Many Requests error with Retry-After header.
func WriteRateLimited(w http.ResponseWriter, retryAfterSeconds int) {
	w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds))
	classRateLimit.write(w, "Rate limit exceeded, please retry later")
}

// WriteStalledLoad writes a 503 Service Unavailable for a model whose cold-start
// load has stopped making progress. Sets Retry-After so clients back off instead
// of retrying into a queue that is about to keep building.
func WriteStalledLoad(w http.ResponseWriter, message string, retryAfterSeconds int) {
	if retryAfterSeconds > 0 {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSeconds))
	}
	WriteError(w, http.StatusServiceUnavailable, message, ErrorTypeServiceUnavailable, CodeStalledLoad)
}

// WriteUnauthorized writes a 401 Unauthorized error.
func WriteUnauthorized(w http.ResponseWriter, message string) {
	classUnauthorized.write(w, message)
}

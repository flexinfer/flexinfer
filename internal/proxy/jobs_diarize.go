package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync/atomic"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
	"github.com/flexinfer/flexinfer/pkg/transcript"
	"github.com/flexinfer/flexinfer/pkg/validation"
	"k8s.io/apimachinery/pkg/api/meta"
)

// Diarize jobs: the meeting pipeline of D5-a
// (.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md §6.5).
// A transcription that asks for speakers (diarize=true, or "speaker" in
// timestamp_granularities[]) is always a job, background or not: its runner
// sends the audio to the ASR lane for verbose_json words, then to the ASR
// lane's diarization lane (a pyannote Model, flexinfer.ai/diarization-model)
// for speaker turns, labels each word with a speaker (pkg/transcript) and
// stores the result through the job store. Each step is an ordinary forward
// through this proxy's handler, with the lane's cold start, budget, breaker
// and retries; a retry resumes at the step that failed. A transcription
// without those fields never reaches this file.

const (
	pathAudioTranscriptions = "/v1/audio/transcriptions"
	// pathAudioDiarizations is backend.PyannoteDiarizationPath.
	pathAudioDiarizations = "/v1/audio/diarizations"
	backendPyannote       = "pyannote"

	jobAnnotationPipeline         = "flexinfer.ai/job-pipeline"
	jobAnnotationDiarizationModel = "flexinfer.ai/job-diarization-model"
	jobPipelineDiarize            = "diarize"

	formDiarize              = "diarize"
	formDiarizationModel     = "diarization_model"
	formTimestampGranularity = "timestamp_granularities[]"

	// codeTranscriptUnusable is the runner-recorded error of a diarize job
	// whose ASR answer carries no word timings to attribute.
	codeTranscriptUnusable = "transcript_unusable"

	// jobProgressTranscribed is a diarize job's progress once its
	// transcription is done and the diarization lane is next.
	jobProgressTranscribed = 60
)

// diarizeSpeakerFields are the pyannote speaker-count fields a diarize job
// passes to the diarization lane and keeps from the ASR lane.
var diarizeSpeakerFields = []string{"num_speakers", "min_speakers", "max_speakers"}

// diarizeFormats are the response_format values a diarize job accepts. It
// always answers a diarized verbose_json document.
var diarizeFormats = map[string]bool{"": true, "json": true, "verbose_json": true, "diarized_json": true}

// multipartFields reads the non-file fields of a multipart body. File parts
// are read past, not held.
func multipartFields(body io.Reader, boundary string) (map[string][]string, error) {
	reader := multipart.NewReader(body, boundary)
	fields := map[string][]string{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return fields, nil
		}
		if err != nil {
			return nil, err
		}
		if part.FileName() != "" {
			continue
		}
		value, err := io.ReadAll(io.LimitReader(part, 64<<10))
		if err != nil {
			return nil, err
		}
		fields[part.FormName()] = append(fields[part.FormName()], strings.TrimSpace(string(value)))
	}
}

func firstField(fields map[string][]string, name string) string {
	if v := fields[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// wantsDiarization reports diarize=true, or "speaker" among the timestamp
// granularities.
func wantsDiarization(fields map[string][]string) bool {
	switch strings.ToLower(firstField(fields, formDiarize)) {
	case "true", "1":
		return true
	}
	for _, name := range []string{formTimestampGranularity, "timestamp_granularities"} {
		for _, g := range fields[name] {
			if strings.EqualFold(g, "speaker") {
				return true
			}
		}
	}
	return false
}

// rewriteMultipart re-encodes a multipart body of size bytes with the same
// boundary, keeping the parts keep accepts byte for byte and appending extra
// fields. The result is allocated once: it is never longer than the body plus
// the extra fields.
func rewriteMultipart(body io.Reader, size int64, boundary string, keep func(name string) bool, extra [][2]string) ([]byte, error) {
	// Allocated here, not with Buffer.Grow: Grow appends a made slice, which a
	// race-instrumented build allocates twice.
	out := bytes.NewBuffer(make([]byte, 0, rewriteRoom(size, boundary, extra)))
	if err := rewriteMultipartTo(out, body, boundary, keep, extra); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// rewriteRoom bounds the length of a multipart body of size bytes re-encoded
// by rewriteMultipart with extra fields.
func rewriteRoom(size int64, boundary string, extra [][2]string) int64 {
	room := size + int64(len(boundary)) + 64
	for _, field := range extra {
		room += int64(len(boundary)+len(field[0])+len(field[1])) + 128
	}
	return room
}

// rewriteMultipartTo is rewriteMultipart writing to out as it reads: a spool
// file for an input that is not held in memory (jobs_spool.go).
func rewriteMultipartTo(out io.Writer, body io.Reader, boundary string, keep func(name string) bool, extra [][2]string) error {
	reader := multipart.NewReader(body, boundary)
	writer := multipart.NewWriter(out)
	if err := writer.SetBoundary(boundary); err != nil {
		return err
	}
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading multipart body: %w", err)
		}
		if !keep(part.FormName()) {
			continue
		}
		pw, err := writer.CreatePart(textproto.MIMEHeader(part.Header))
		if err != nil {
			return err
		}
		if _, err := io.Copy(pw, part); err != nil {
			return err
		}
	}
	for _, field := range extra {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return err
		}
	}
	return writer.Close()
}

// ── submission ───────────────────────────────────────────────────

// maybeDiarizeJob answers a transcription that asks for speakers with a
// diarize job, or with the reason it cannot have one, and reports whether it
// answered. Any other request finds r.Body exactly as it arrived. up is the
// upload when the job middleware spooled it (jobs_spool.go), nil when it is
// read here into memory.
func (p *Proxy) maybeDiarizeJob(w http.ResponseWriter, r *http.Request, up *spoolFile) bool {
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if mediaType != "multipart/form-data" || boundary == "" {
		return false
	}
	var raw []byte
	var fields map[string][]string
	var err error
	if up != nil {
		fields, err = spoolMultipartFields(up, boundary)
	} else {
		var over bool
		raw, over, err = bufferRequestBodyUpTo(r, maxJobSubmitBytes)
		if err != nil || over {
			return false
		}
		fields, err = multipartFields(bytes.NewReader(raw), boundary)
	}
	if err != nil || !wantsDiarization(fields) {
		return false
	}

	if !p.jobsGate(w, r) {
		return true
	}
	model := r.Header.Get("X-Model-ID")
	if model == "" {
		model = firstField(fields, "model")
	}
	if model == "" {
		validation.WriteBadRequestWithCode(w, "X-Model-ID header or 'model' field required", validation.CodeMissingRequiredField)
		return true
	}
	if v := strings.ToLower(firstField(fields, "stream")); v == "true" || v == "1" {
		validation.WriteInvalidFieldValue(w, "stream", "diarize=true runs as a job and cannot stream; read the job's content")
		return true
	}
	if !diarizeFormats[firstField(fields, "response_format")] {
		validation.WriteInvalidFieldValue(w, "response_format", "diarize=true answers diarized verbose_json; use json, verbose_json or diarized_json")
		return true
	}
	if !p.checkJobTarget(w, r, model, pathAudioTranscriptions) {
		return true
	}
	asr := p.jobLaneModel(r.Context(), model)
	// Refused here, not when the job's transcription step meets the lane.
	if p.refuseTranscriptionFields(w, asr, diarizeASRFields(fields)) {
		return true
	}
	name, lane, reason := p.diarizationLane(r.Context(), asr, firstField(fields, formDiarizationModel))
	if reason != "" {
		p.writeDiarizationNotCertified(w, model, lane, reason)
		return true
	}
	// The upload is stored as it arrived, not re-encoded into a second copy:
	// each step of the run builds its own body from it and drops the fields
	// its lane does not take (diarizeRun.attempt).
	sub := jobSubmission{
		model: model, path: pathAudioTranscriptions, body: raw, upload: up, contentType: r.Header.Get("Content-Type"),
		idempotencyKey: r.Header.Get(headerIdempotencyKey), qosClass: r.Header.Get(headerQoS),
		annotations: map[string]string{jobAnnotationPipeline: jobPipelineDiarize, jobAnnotationDiarizationModel: name},
	}
	if u := r.Header.Get(headerJobWebhookURL); u != "" {
		sub.webhook = &jobWebhookIn{URL: u, Secret: r.Header.Get(headerJobWebhookSecret)}
	}
	p.submitJob(w, r, sub)
	return true
}

// diarizationLane resolves the diarization lane of asr (the request's
// diarization_model, else asr's flexinfer.ai/diarization-model) and returns
// why a diarize job may not use it, or "" when it may: a pyannote Model that
// serves the diarization path by name and whose GPUProfile certifies it
// (condition BackendCertificate=True, set by the controller's gate).
func (p *Proxy) diarizationLane(ctx context.Context, asr *aiv1alpha2.Model, override string) (string, *aiv1alpha2.Model, string) {
	name := strings.TrimSpace(override)
	if name == "" && asr != nil {
		name = strings.TrimSpace(asr.Annotations[constants.AnnotationDiarizationModel])
	}
	if name == "" {
		return "", nil, "the ASR lane names no diarization lane (" + constants.AnnotationDiarizationModel + ") and the request sets no " + formDiarizationModel
	}
	lane := p.jobLaneModel(ctx, name)
	switch {
	case lane == nil:
		return name, nil, fmt.Sprintf("diarization lane %q does not exist", name)
	case lane.Spec.Backend != backendPyannote:
		return name, lane, fmt.Sprintf("diarization lane %q runs backend %q, not %s", name, lane.Spec.Backend, backendPyannote)
	case litellmExplicitlyDisabled(lane):
		return name, lane, fmt.Sprintf("diarization lane %q is parked and not served by name", name)
	case !modelServesPath(lane, pathAudioDiarizations):
		return name, lane, fmt.Sprintf("diarization lane %q does not serve %s", name, pathAudioDiarizations)
	}
	cond := meta.FindStatusCondition(lane.Status.Conditions, aiv1alpha2.ConditionBackendCertificate)
	if cond == nil || cond.Status != "True" {
		why := "the controller has not certified it on this GPU profile"
		if cond != nil && cond.Message != "" {
			why = cond.Message
		}
		return name, lane, fmt.Sprintf("diarization lane %q is not certified: %s", name, why)
	}
	return name, lane, ""
}

// writeDiarizationNotCertified is the 501 for a diarize request that has no
// certified diarization lane. The lane block describes the diarization lane
// when there is one.
func (p *Proxy) writeDiarizationNotCertified(w http.ResponseWriter, model string, lane *aiv1alpha2.Model, reason string) {
	p.writeLaneError(w, lane, laneError{
		status:  http.StatusNotImplemented,
		errType: validation.ErrorTypeInvalidRequest,
		code:    validation.CodeDiarizationNotCertified,
		message: fmt.Sprintf("diarize=true is not available for '%s': %s; GET /v1/models/%s shows flexinfer.diarization",
			model, reason, model),
		param:      formDiarize,
		retryAfter: -1,
	})
}

// DiarizationDescriptor is the "diarization" block of an ASR or diarization
// lane's cold capability descriptor: whether diarize=true is accepted now,
// through which lane, and the error code and reason a diarize request would
// get otherwise. Every key is always present.
type DiarizationDescriptor struct {
	Available bool    `json:"available"`
	Model     *string `json:"model"`
	Code      *string `json:"code"`
	Reason    *string `json:"reason"`
}

// diarizationDescriptor describes m's diarization: for a lane that serves
// transcriptions, the lane a diarize job on it would call; for a pyannote lane,
// its own certificate. Other lanes get none.
func (p *Proxy) diarizationDescriptor(ctx context.Context, m *aiv1alpha2.Model) *DiarizationDescriptor {
	if m == nil {
		return nil
	}
	var name, reason string
	switch {
	case m.Spec.Backend == backendPyannote:
		name, _, reason = p.diarizationLane(ctx, nil, m.Name)
	case servesTranscriptions(m):
		name, _, reason = p.diarizationLane(ctx, m, "")
	default:
		return nil
	}
	d := &DiarizationDescriptor{Available: reason == "", Model: strPtrOrNil(name)}
	if reason != "" {
		code := validation.CodeDiarizationNotCertified
		d.Code, d.Reason = &code, &reason
	}
	return d
}

// servesTranscriptions reports a lane that answers /v1/audio/transcriptions by
// declaration (serve-paths) or by backend.
func servesTranscriptions(m *aiv1alpha2.Model) bool {
	if strings.TrimSpace(m.Annotations[constants.AnnotationServePaths]) != "" {
		return modelServesPath(m, pathAudioTranscriptions)
	}
	return m.Spec.Backend == "whispercpp"
}

// ── runner ───────────────────────────────────────────────────────

func isDiarizeJob(j *aiv1alpha2.InferenceJob) bool {
	return j.Annotations[jobAnnotationPipeline] == jobPipelineDiarize
}

// diarizeRun is one diarize job's pipeline state across attempts: the
// transcription, then the turns, each kept once it succeeded so a retry
// resumes at the step that failed.
//
// The request is the upload, and it is large (a 30-minute 16 kHz WAV is
// 57.6 MB). Each step builds its own body from the stored upload and drops
// the fields its lane does not take. Over the spool threshold the step's body
// is written to a spool file and streamed (jobs_spool.go): nothing of the
// upload is in memory. At or under it, the body is built in memory and held
// for the length of one forward, while the runner's input budget has room
// (jobRunner.holdInput). The run that held the upload and one re-encoded copy
// per step, with the two more the handler read, took a 256Mi proxy past its
// limit on 2026-12-01.
type diarizeRun struct {
	r    *jobRunner
	lane string

	contentType string
	boundary    string

	transcript []byte
	turns      *diarizationResult
}

// diarizationResult is the diarization lane's answer (build/server-pyannote.py).
type diarizationResult struct {
	Model       string            `json:"model"`
	NumSpeakers int               `json:"num_speakers"`
	Segments    []transcript.Turn `json:"segments"`
}

func newDiarizeRun(r *jobRunner, j *aiv1alpha2.InferenceJob) *diarizeRun {
	return &diarizeRun{r: r, lane: j.Annotations[jobAnnotationDiarizationModel]}
}

// requestContentType is the content type j's request is forwarded with.
func requestContentType(j *aiv1alpha2.InferenceJob) string {
	if j.Spec.Request != nil && len(j.Spec.Request.Raw) > 0 {
		return "application/json"
	}
	if in := storedBodyInput(j); in != nil && in.ContentType != "" {
		return in.ContentType
	}
	if j.Spec.ContentType != "" {
		return j.Spec.ContentType
	}
	return "application/json"
}

// forwardStep sends one step: the stored request re-encoded with the parts
// keep accepts and the extra fields, addressed to model.
func (d *diarizeRun) forwardStep(ctx context.Context, j *aiv1alpha2.InferenceJob, progress *atomic.Int32,
	f jobForward, model string, keep func(field string) bool, extra [][2]string) (*jobAttempt, error) {
	f.contentType = d.contentType
	if d.r.streamsInput(j) {
		size := storedBodyInput(j).Bytes
		file, encodeErr, err := d.r.spoolStoredInput(ctx, j, "step", rewriteRoom(size, d.boundary, extra),
			func(dst io.Writer, src io.Reader) error { return rewriteMultipartTo(dst, src, d.boundary, keep, extra) })
		if err != nil {
			return &jobAttempt{}, err
		}
		if encodeErr != nil {
			return unusable("%v", encodeErr), nil
		}
		defer file.remove()
		body, err := file.body()
		if err != nil {
			return &jobAttempt{}, err
		}
		f.body, f.model = body, model
		return d.r.forward(ctx, j, f, progress)
	}
	size := storedInputBytes(j)
	release, err := d.r.holdInput(ctx, size)
	if err != nil {
		return &jobAttempt{}, err
	}
	defer release()
	stored, _, err := d.r.requestBody(ctx, j)
	if err != nil {
		return &jobAttempt{}, err
	}
	defer func() { _ = stored.Close() }()
	body, err := rewriteMultipart(stored, size, d.boundary, keep, extra)
	if err != nil {
		return unusable("%v", err), nil
	}
	f.body = newBufferedBody(body)
	return d.r.forward(ctx, j, f, progress)
}

// unusable is a terminal attempt: retrying the same lanes cannot fix it.
func unusable(format string, args ...any) *jobAttempt {
	return &jobAttempt{status: http.StatusUnprocessableEntity, code: codeTranscriptUnusable, message: fmt.Sprintf(format, args...)}
}

// attempt runs the steps that have not succeeded yet.
func (d *diarizeRun) attempt(ctx context.Context, j *aiv1alpha2.InferenceJob, progress *atomic.Int32) (*jobAttempt, error) {
	if d.boundary == "" {
		contentType := requestContentType(j)
		mediaType, params, _ := mime.ParseMediaType(contentType)
		if mediaType != "multipart/form-data" || params["boundary"] == "" {
			return unusable("a diarize job needs a multipart transcription request, got %q", contentType), nil
		}
		d.contentType, d.boundary = contentType, params["boundary"]
	}

	if d.transcript == nil {
		a, err := d.forwardStep(ctx, j, progress, jobForward{path: j.Spec.Path, firstByte: jobProgressLaneReady, step: "asr"},
			j.Spec.Model, diarizeASRField, [][2]string{{"response_format", "verbose_json"}, {formTimestampGranularity, "word"}, {formTimestampGranularity, "segment"}})
		if err != nil || a.status/100 != 2 {
			return a, err
		}
		body, err := a.spool.contents()
		a.close()
		if err != nil {
			return unusable("reading the transcription: %v", err), nil
		}
		d.transcript = body
		raiseProgress(progress, jobProgressTranscribed)
	}

	if d.turns == nil {
		a, err := d.forwardStep(ctx, j, progress, jobForward{path: pathAudioDiarizations, firstByte: jobProgressFirstByte, step: "diarize"},
			d.lane, func(field string) bool {
				if field == "file" {
					return true
				}
				for _, f := range diarizeSpeakerFields {
					if field == f {
						return true
					}
				}
				return false
			}, [][2]string{{"model", d.lane}})
		if a != nil {
			a.lane = d.lane
		}
		if err != nil || a.status/100 != 2 {
			return a, err
		}
		body, err := a.spool.contents()
		a.close()
		var turns diarizationResult
		if err == nil {
			err = json.Unmarshal(body, &turns)
		}
		if err != nil {
			return unusable("the diarization lane %s answered no speaker turns: %v", d.lane, err), nil
		}
		d.turns = &turns
	}

	out, stats, err := transcript.Diarize(d.transcript, transcript.DiarizationBlock{
		Model: d.lane, Pipeline: d.turns.Model, NumSpeakers: d.turns.NumSpeakers, Segments: d.turns.Segments,
	}, transcript.DefaultSpeakerGap)
	if err != nil {
		return unusable("%v", err), nil
	}
	slog.Info("diarize job merged", "job", j.Name, "asr", j.Spec.Model, "diarization", d.lane,
		"words", stats.Words, "labelled", stats.Labelled, "speakers", d.turns.NumSpeakers, "turns", len(d.turns.Segments))
	spool, err := newJobSpoolWriter(d.r.cfg.SpoolDir, d.r.cfg.MaxOutputBytes, nil)
	if err != nil {
		return &jobAttempt{}, err
	}
	spool.Header().Set("Content-Type", "application/json")
	spool.WriteHeader(http.StatusOK)
	if _, err := spool.Write(out); err != nil {
		spool.discard()
		return &jobAttempt{}, err
	}
	return &jobAttempt{status: http.StatusOK, header: spool.header, spool: spool}, nil
}

func raiseProgress(progress *atomic.Int32, to int32) {
	for {
		cur := progress.Load()
		if cur >= to || progress.CompareAndSwap(cur, to) {
			return
		}
	}
}

package runtime

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"

	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// maxWhisperCppRequestBytes bounds the upload the ingress holds to check and
// rewrite its fields: 1 GiB is about nine hours of 16 kHz mono WAV, past the
// lane's first-byte budget. A larger body is forwarded as it arrives; the
// proxy has checked the fields of every request it forwards.
const maxWhisperCppRequestBytes = 1 << 30

// maxWhisperCppFieldBytes bounds one form field's value; `prompt` is the
// long one and whisper keeps at most 224 tokens of it.
const maxWhisperCppFieldBytes = 64 << 10

// ingressRequestAdapter returns the ingress request hook a backend's API
// contract needs, or nil. The hook reports whether the request goes on to
// the backend; when it does not, the hook has written the answer.
func ingressRequestAdapter(name string, args []string) func(http.ResponseWriter, *http.Request) bool {
	if name != backend.NameWhisperCpp {
		return nil
	}
	caps := whisperCppCapsFromArgs(args)
	return func(w http.ResponseWriter, r *http.Request) bool {
		return adaptWhisperCppRequest(w, r, caps)
	}
}

// whisperCppCapsFromArgs reads what this whisper-server can do from its
// command line: VAD needs --vad-model to name a file that exists in this
// image, whatever the Model's config says.
func whisperCppCapsFromArgs(args []string) backend.WhisperCppFieldCaps {
	for n := 0; n+1 < len(args); n++ {
		if args[n] == "--vad-model" {
			info, err := os.Stat(args[n+1])
			return backend.WhisperCppFieldCaps{VAD: err == nil && !info.IsDir()}
		}
	}
	return backend.WhisperCppFieldCaps{}
}

// adaptWhisperCppRequest applies the lane's field contract
// (backend.CheckWhisperCppFields) to a transcription upload: a field
// whisper-server would ignore or misread is refused with a typed 400, and an
// accepted field the server knows under another name or spelling is rewritten
// (vad_filter as vad). Any other request, and a body it cannot parse, goes to
// whisper-server unchanged.
func adaptWhisperCppRequest(w http.ResponseWriter, r *http.Request, caps backend.WhisperCppFieldCaps) bool {
	if r.Method != http.MethodPost || r.URL.Path != backend.WhisperCppInferencePath || r.Body == nil {
		return true
	}
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	boundary := params["boundary"]
	if mediaType != "multipart/form-data" || boundary == "" || r.ContentLength > maxWhisperCppRequestBytes {
		return true
	}
	original := r.Body
	body, err := io.ReadAll(io.LimitReader(original, maxWhisperCppRequestBytes+1))
	if err != nil {
		validation.WriteBadRequest(w, "reading the request body: "+err.Error())
		return false
	}
	if len(body) > maxWhisperCppRequestBytes {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), original), original}
		return true
	}
	_ = original.Close()
	setWhisperCppBody(r, body)

	fields, err := whisperCppFormFields(body, boundary)
	if err != nil {
		return true
	}
	rewrites, refused := backend.CheckWhisperCppFields(fields, caps)
	if refused != nil {
		if refused.Unsupported {
			validation.WriteUnsupportedParameter(w, refused.Field, refused.Reason)
		} else {
			validation.WriteInvalidFieldValue(w, refused.Field, refused.Reason)
		}
		return false
	}
	if len(rewrites) == 0 {
		return true
	}
	rewritten, contentType, err := rewriteWhisperCppForm(body, boundary, rewrites)
	if err != nil {
		validation.WriteBadRequest(w, "rewriting the multipart body: "+err.Error())
		return false
	}
	setWhisperCppBody(r, rewritten)
	r.Header.Set("Content-Type", contentType)
	return true
}

func setWhisperCppBody(r *http.Request, body []byte) {
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
}

// whisperCppFormFields reads every part but the audio as a field. whisper-server
// reads a field's value whether or not the part carries a filename.
func whisperCppFormFields(body []byte, boundary string) (map[string][]string, error) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	fields := map[string][]string{}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return fields, nil
		}
		if err != nil {
			return nil, err
		}
		name := part.FormName()
		if name == "file" {
			continue
		}
		value, err := io.ReadAll(io.LimitReader(part, maxWhisperCppFieldBytes))
		if err != nil {
			return nil, err
		}
		fields[name] = append(fields[name], string(value))
	}
}

// rewriteWhisperCppForm re-encodes body with the rewritten fields under their
// new name and value; every other part keeps its header and bytes.
func rewriteWhisperCppForm(body []byte, boundary string, rewrites map[string]backend.WhisperCppFieldRewrite) ([]byte, string, error) {
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	out := bytes.NewBuffer(make([]byte, 0, len(body)+256))
	writer := multipart.NewWriter(out)
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", err
		}
		if to, ok := rewrites[part.FormName()]; ok && part.FormName() != "file" {
			if err := writer.WriteField(to.Name, to.Value); err != nil {
				return nil, "", err
			}
			continue
		}
		pw, err := writer.CreatePart(part.Header)
		if err != nil {
			return nil, "", err
		}
		if _, err := io.Copy(pw, part); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return out.Bytes(), writer.FormDataContentType(), nil
}

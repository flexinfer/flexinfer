package backend

import (
	"testing"
)

func TestCheckWhisperCppFieldsAccepts(t *testing.T) {
	vad := WhisperCppFieldCaps{VAD: true}
	tests := []struct {
		name   string
		fields map[string][]string
		caps   WhisperCppFieldCaps
		want   map[string]WhisperCppFieldRewrite
	}{
		{name: "nothing but the lane", fields: map[string][]string{"model": {"asr"}}},
		{
			name: "what ICC sends",
			fields: map[string][]string{
				"model": {"asr"}, "response_format": {"verbose_json"}, "timestamp_granularities[]": {"word"},
			},
		},
		{
			name: "what the faster-whisper callers send, minus hotwords",
			caps: vad,
			fields: map[string][]string{
				"model": {"asr"}, "language": {"en"}, "response_format": {"verbose_json"},
				"timestamp_granularities[]": {"segment", "word"}, "vad_filter": {"true"},
				"prompt": {"Interview call. Terms: Kubernetes, FHIR."}, "temperature": {"0.2"},
			},
			want: map[string]WhisperCppFieldRewrite{"vad_filter": {Name: "vad", Value: "true"}},
		},
		{
			name:   "vad_filter=false needs no VAD model and still reaches the server as vad",
			fields: map[string][]string{"vad_filter": {"False"}},
			want:   map[string]WhisperCppFieldRewrite{"vad_filter": {Name: "vad", Value: "false"}},
		},
		{
			name:   "a true the server would read as false is respelled",
			caps:   vad,
			fields: map[string][]string{"vad": {"True"}, "carry_initial_prompt": {"YES"}, "translate": {"1"}, "split_on_word": {"False"}},
			want: map[string]WhisperCppFieldRewrite{
				"vad":                  {Name: "vad", Value: "true"},
				"carry_initial_prompt": {Name: "carry_initial_prompt", Value: "true"},
			},
		},
		{
			name: "server-native tuning",
			caps: vad,
			fields: map[string][]string{
				"beam_size": {"5"}, "best_of": {"5"}, "no_speech_thold": {"0.5"}, "max_len": {"0"},
				"vad": {"true"}, "vad_threshold": {"0.4"}, "vad_speech_pad_ms": {"60"}, "language": {""},
			},
		},
		{
			name:   "diarize job fields select nothing without diarize",
			fields: map[string][]string{"diarize": {"false"}, "diarization_model": {"pyannote"}, "num_speakers": {"2"}, "background": {"false"}, "stream": {"false"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ferr := CheckWhisperCppFields(tt.fields, tt.caps)
			if ferr != nil {
				t.Fatalf("refused: %v", ferr)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("rewrites = %v, want %v", got, tt.want)
			}
			for field, want := range tt.want {
				if got[field] != want {
					t.Errorf("rewrite of %s = %+v, want %+v", field, got[field], want)
				}
			}
		})
	}
}

func TestCheckWhisperCppFieldsRefuses(t *testing.T) {
	vad := WhisperCppFieldCaps{VAD: true}
	tests := []struct {
		name        string
		fields      map[string][]string
		caps        WhisperCppFieldCaps
		field       string
		unsupported bool
	}{
		{name: "hotwords", caps: vad, fields: map[string][]string{"hotwords": {"Kubernetes FHIR"}}, field: "hotwords", unsupported: true},
		{name: "a field no server reads", fields: map[string][]string{"batch_size": {"8"}}, field: "batch_size", unsupported: true},
		{name: "chunking_strategy", fields: map[string][]string{"chunking_strategy": {"auto"}}, field: "chunking_strategy", unsupported: true},
		{name: "debug_mode is not exposed", fields: map[string][]string{"debug_mode": {"true"}}, field: "debug_mode", unsupported: true},
		{name: "vad_filter on a lane without a VAD model", fields: map[string][]string{"vad_filter": {"true"}}, field: "vad_filter", unsupported: true},
		{name: "vad on a lane without a VAD model", fields: map[string][]string{"vad": {"1"}}, field: "vad", unsupported: true},
		{name: "vad tuning on a lane without a VAD model", fields: map[string][]string{"vad_threshold": {"0.4"}}, field: "vad_threshold", unsupported: true},
		{name: "vad and vad_filter", caps: vad, fields: map[string][]string{"vad": {"true"}, "vad_filter": {"true"}}, field: "vad_filter"},
		{name: "vad_filter that is no boolean", caps: vad, fields: map[string][]string{"vad_filter": {"silero"}}, field: "vad_filter"},
		{name: "temperature list", fields: map[string][]string{"temperature": {"0.0,0.2,0.4"}}, field: "temperature"},
		{name: "temperature out of range", fields: map[string][]string{"temperature": {"1.5"}}, field: "temperature"},
		{name: "a number std::stoi would throw on", fields: map[string][]string{"beam_size": {"five"}}, field: "beam_size"},
		{name: "response_format the server falls back from", fields: map[string][]string{"response_format": {"diarized_json"}}, field: "response_format"},
		{name: "stream", fields: map[string][]string{"stream": {"true"}}, field: "stream"},
		{name: "diarize past the job path", fields: map[string][]string{"diarize": {"true"}}, field: "diarize"},
		{
			name:   "word timestamps without verbose_json",
			fields: map[string][]string{"response_format": {"json"}, "timestamp_granularities[]": {"word"}}, field: "timestamp_granularities[]",
		},
		{
			name:   "speaker granularity past the job path",
			fields: map[string][]string{"response_format": {"verbose_json"}, "timestamp_granularities[]": {"speaker"}}, field: "timestamp_granularities[]",
		},
		{name: "a field sent twice", fields: map[string][]string{"prompt": {"a", "b"}}, field: "prompt"},
		{name: "first refused field in name order", fields: map[string][]string{"zeta": {"1"}, "hotwords": {"x"}}, field: "hotwords", unsupported: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ferr := CheckWhisperCppFields(tt.fields, tt.caps)
			if ferr == nil {
				t.Fatalf("accepted with rewrites %v", got)
			}
			if ferr.Field != tt.field || ferr.Unsupported != tt.unsupported || ferr.Reason == "" {
				t.Errorf("refusal = %+v, want field %q unsupported %v with a reason", ferr, tt.field, tt.unsupported)
			}
		})
	}
}

func TestWhisperCppFieldCapsFromConfig(t *testing.T) {
	if WhisperCppFieldCapsFromConfig(nil).VAD || WhisperCppFieldCapsFromConfig(map[string]interface{}{"vadModel": " "}).VAD {
		t.Error("a lane without config.vadModel has no VAD")
	}
	if !WhisperCppFieldCapsFromConfig(map[string]interface{}{"vadModel": WhisperCppBundledVADModel}).VAD {
		t.Error("config.vadModel gives the lane VAD")
	}
}

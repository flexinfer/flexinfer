package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
	"github.com/flexinfer/flexinfer/pkg/k8surl"
)

func reasoningCompat(value string) map[string]string {
	return map[string]string{constants.AnnotationReasoningEffortCompat: value}
}

func compatPolicy(value string) reasoningCompatPolicy {
	return reasoningCompatPolicyFor(rerouteModel("lane", 1, aiv1alpha2.ModelPhaseReady, reasoningCompat(value)))
}

func TestNormalizeReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lane   string // the annotation; "true" when empty
		body   string
		want   string // the body itself when empty: no rule applies
		header string
	}{
		// effort_none
		{name: "none", body: `{"model":"m","reasoning_effort":"none","seed":1}`,
			want: `{"model":"m","seed":1}`, header: "effort_none"},
		{name: "off", body: `{"model":"m","reasoning_effort":"off"}`, want: `{"model":"m"}`, header: "effort_none"},
		{name: "disabled, any case", body: `{"reasoning_effort":" Disabled ","model":"m"}`, want: `{"model":"m"}`, header: "effort_none"},
		{name: "none with thinking off", body: `{"reasoning_effort":"none","chat_template_kwargs":{"enable_thinking":false}}`,
			want: `{"chat_template_kwargs":{"enable_thinking":false}}`, header: "effort_none"},
		{name: "none, repeated key", body: `{"reasoning_effort":"low","model":"m","reasoning_effort":"none"}`,
			want: `{"model":"m"}`, header: "effort_none"},

		// thinking_off_wins
		{name: "nested false", body: `{"chat_template_kwargs":{"a":1.50,"enable_thinking":false}, "reasoning_effort" : "low" , "n":1}`,
			want: `{"chat_template_kwargs":{"a":1.50,"enable_thinking":false}, "n":1}`, header: "thinking_off_wins"},
		{name: "top-level false", body: `{"enable_thinking":false,"reasoning_effort":"high"}`,
			want: `{"enable_thinking":false}`, header: "thinking_off_wins"},
		{name: "nested false beats top-level true", body: `{"enable_thinking":true,"chat_template_kwargs":{"enable_thinking":false},"reasoning_effort":"high"}`,
			want: `{"enable_thinking":true,"chat_template_kwargs":{"enable_thinking":false}}`, header: "thinking_off_wins"},

		// effort_enables_thinking
		{name: "effort alone", body: `{"model":"m","reasoning_effort":"low"}`,
			want:   `{"model":"m","reasoning_effort":"low","chat_template_kwargs":{"enable_thinking":true}}`,
			header: "effort_enables_thinking"},
		{name: "existing kwargs and unknown fields keep their bytes",
			body:   `{ "big": 12345678901234567890, "f": 1.10, "chat_template_kwargs": {"z":1e3, "a":"<&>"}, "reasoning_effort":"high", "x":{"b":1,"a":2} }`,
			want:   `{ "big": 12345678901234567890, "f": 1.10, "chat_template_kwargs": {"z":1e3, "a":"<&>","enable_thinking":true}, "reasoning_effort":"high", "x":{"b":1,"a":2} }`,
			header: "effort_enables_thinking"},
		{name: "null kwargs", body: `{"chat_template_kwargs":null,"reasoning_effort":"low"}`,
			want: `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`, header: "effort_enables_thinking"},
		{name: "null switch", body: `{"chat_template_kwargs":{"enable_thinking":null},"reasoning_effort":"low"}`,
			want: `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`, header: "effort_enables_thinking"},
		{name: "top-level true reaches the template", body: `{"enable_thinking":true,"reasoning_effort":"low"}`,
			want:   `{"enable_thinking":true,"reasoning_effort":"low","chat_template_kwargs":{"enable_thinking":true}}`,
			header: "effort_enables_thinking"},
		{name: "nested true beats top-level false", body: `{"enable_thinking":false,"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`},
		{name: "every effort kept without a list", body: `{"reasoning_effort":"medium"}`,
			want: `{"reasoning_effort":"medium","chat_template_kwargs":{"enable_thinking":true}}`, header: "effort_enables_thinking"},

		// A lane that lists the efforts its template takes.
		{name: "listed effort", lane: "low,high,xhigh", body: `{"reasoning_effort":"high"}`,
			want: `{"reasoning_effort":"high","chat_template_kwargs":{"enable_thinking":true}}`, header: "effort_enables_thinking"},
		{name: "unlisted effort, tie goes lower", lane: "low,high,xhigh", body: `{"reasoning_effort":"medium"}`,
			want:   `{"reasoning_effort":"low","chat_template_kwargs":{"enable_thinking":true}}`,
			header: "effort_enables_thinking;effort=medium->low"},
		{name: "unlisted effort, thinking already on", lane: "low,high,xhigh",
			body:   `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"max"}`,
			want:   `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"xhigh"}`,
			header: "effort_mapped;effort=max->xhigh"},
		{name: "unknown effort is the engine's to judge", lane: "low,high", body: `{"reasoning_effort":"ultra"}`,
			want: `{"reasoning_effort":"ultra","chat_template_kwargs":{"enable_thinking":true}}`, header: "effort_enables_thinking"},

		// Untouched.
		{name: "no reasoning field", body: `{"model":"m"}`},
		{name: "thinking on, no effort", body: `{"chat_template_kwargs":{"enable_thinking":true}}`},
		{name: "thinking off, no effort", body: `{"chat_template_kwargs":{"enable_thinking":false}}`},
		{name: "thinking on with effort", body: `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`},
		{name: "thinking on with a listed effort", lane: "low", body: `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`},
		{name: "thinking on with none", body: `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"none"}`},
		{name: "numeric effort", body: `{"reasoning_effort":3}`},
		{name: "object effort", body: `{"reasoning_effort":{"level":"low"}}`},
		{name: "null effort", body: `{"reasoning_effort":null}`},
		{name: "empty effort", body: `{"reasoning_effort":""}`},
		{name: "kwargs not an object", body: `{"reasoning_effort":"low","chat_template_kwargs":"x"}`},
		{name: "string switch", body: `{"reasoning_effort":"low","chat_template_kwargs":{"enable_thinking":"false"}}`},
		{name: "string switch at top level", body: `{"reasoning_effort":"low","enable_thinking":"yes"}`},
		{name: "field only in the prompt", body: `{"messages":[{"role":"user","content":"x","reasoning_effort":"low"}]}`},
		{name: "malformed", body: `{"reasoning_effort":"low",`},
		{name: "trailing data", body: `{"reasoning_effort":"low"} {}`},
		{name: "not an object", body: `["reasoning_effort"]`},
		{name: "empty", body: ``},
		{name: "lane not opted in", lane: "false", body: `{"reasoning_effort":"low"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lane := tc.lane
			if lane == "" {
				lane = "true"
			}
			in := []byte(tc.body)
			out, edit := normalizeReasoningEffort(in, compatPolicy(lane))

			assert.Equal(t, tc.body, string(in), "the input is shared and must not be modified")
			assert.Equal(t, tc.header, edit.header())
			want := tc.want
			if want == "" {
				want = tc.body
				if len(in) > 0 {
					assert.Same(t, &in[0], &out[0], "an untouched body is not copied")
				}
			} else {
				assert.True(t, json.Valid(out))
			}
			assert.Equal(t, want, string(out))
		})
	}
}

func TestReasoningCompatPolicy(t *testing.T) {
	assert.False(t, reasoningCompatPolicyFor(nil).enabled)
	for _, off := range []string{"", " ", "false", "yes", "1", "none", "lowish"} {
		assert.False(t, compatPolicy(off).enabled, off)
	}
	assert.Equal(t, reasoningCompatPolicy{enabled: true}, compatPolicy(" True "))

	p := compatPolicy("xhigh, low,HIGH,bogus")
	require.True(t, p.enabled)
	for sent, want := range map[string]string{
		"minimal": "low", "low": "low", "medium": "low", "high": "high",
		"xhigh": "xhigh", "max": "xhigh", "Low": "low", "other": "other",
	} {
		assert.Equal(t, want, p.effortFor(sent), sent)
	}
}

func effortReq(path, contentType, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	return req
}

const homeEffort = `{"model":"home","reasoning_effort":"low","max_tokens":7}`

func compatCount(lane, rule string) float64 {
	return testutil.ToFloat64(reasoningCompatTotal.WithLabelValues(lane, rule))
}

func TestReasoningCompatOnTheRequestPath(t *testing.T) {
	const chat = "/v1/chat/completions"
	forwarded := func(rest string) string { return `{"model":"home-served",` + rest + `}` }
	untouched := forwarded(`"reasoning_effort":"low","max_tokens":7`)
	for _, tc := range []struct {
		name, path string
		ann        map[string]string
		want, rule string
	}{
		{"opted in", chat, reasoningCompat("true"),
			forwarded(`"reasoning_effort":"low","max_tokens":7,"chat_template_kwargs":{"enable_thinking":true}`), "effort_enables_thinking"},
		{"no annotation", chat, nil, untouched, ""},
		{"not a chat completion", "/v1/completions", reasoningCompat("true"), untouched, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, tc.ann))
			before := compatCount("home", reasoningRuleEnablesThinking)

			rec := f.serve(t, effortReq(tc.path, "application/json", homeEffort))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, tc.want, f.bodies["home"])
			assert.Equal(t, tc.rule, rec.Header().Get(headerReasoningCompat))
			delta := 0.0
			if tc.rule != "" {
				delta = 1
			}
			assert.Equal(t, before+delta, compatCount("home", reasoningRuleEnablesThinking))
		})
	}
}

// A request that moves is edited for the lane that serves it, from the
// caller's own body, whichever of the two lanes opted in.
func TestReasoningCompatFollowsTheServingLane(t *testing.T) {
	const (
		plain  = `"reasoning_effort":"low","max_tokens":7}`
		edited = `"reasoning_effort":"low","max_tokens":7,"chat_template_kwargs":{"enable_thinking":true}}`
	)
	for _, tc := range []struct {
		name             string
		homeOn, twinOn   bool
		twinStatus       int // the overflow target fails and home serves
		served, body     string
		wantHeader       bool
		homeOps, twinOps float64
	}{
		{name: "only the target opted in", twinOn: true, served: "twin", body: edited, wantHeader: true, twinOps: 1},
		{name: "only the source opted in", homeOn: true, served: "twin", body: plain},
		{name: "target fails, only it opted in", twinOn: true, twinStatus: 500, served: "home", body: plain, twinOps: 1},
		{name: "target fails, only the source opted in", homeOn: true, twinStatus: 500, served: "home", body: edited, wantHeader: true, homeOps: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homeAnn, twinAnn := overflowTo("twin"), map[string]string{}
			if tc.homeOn {
				homeAnn[constants.AnnotationReasoningEffortCompat] = "true"
			}
			if tc.twinOn {
				twinAnn[constants.AnnotationReasoningEffortCompat] = "true"
			}
			f := newSpillFixture(t,
				classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, homeAnn),
				classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, twinAnn))
			inFlight(f.p, "home", 2)
			f.status["twin"] = tc.twinStatus
			homeBefore := compatCount("home", reasoningRuleEnablesThinking)
			twinBefore := compatCount("twin", reasoningRuleEnablesThinking)

			rec := f.serve(t, effortReq("/v1/chat/completions", "application/json", homeEffort))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, tc.served, rec.Header().Get(headerServedBy))
			assert.Equal(t, `{"model":"`+tc.served+`-served",`+tc.body, f.bodies[tc.served])
			assert.Equal(t, tc.wantHeader, rec.Header().Get(headerReasoningCompat) != "")
			assert.Equal(t, homeBefore+tc.homeOps, compatCount("home", reasoningRuleEnablesThinking))
			assert.Equal(t, twinBefore+tc.twinOps, compatCount("twin", reasoningRuleEnablesThinking))
		})
	}
}

// The context-overflow replay leaves no trace of the first lane's rule.
func TestReasoningCompatHeaderIsClearedOnReplay(t *testing.T) {
	f := newSpillFixture(t, classModel("plain", aiv1alpha2.ModelPhaseReady, 65536, 2, nil))
	rec := httptest.NewRecorder()
	rec.Header().Set(headerReasoningCompat, reasoningRuleEnablesThinking)
	body := []byte(homeEffort)
	out := f.p.applyReasoningCompat(rec, effortReq("/v1/chat/completions", "application/json", homeEffort), "plain", body)
	assert.Equal(t, homeEffort, string(out))
	assert.Empty(t, rec.Header().Get(headerReasoningCompat))
}

// The retry after a refused dial sends the edited body, and the edit is
// counted once.
func TestReasoningCompatBodyIsReplayedOnRetry(t *testing.T) {
	f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, reasoningCompat("true")))
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	f.p.directLoadTargets.Store("home", dead.URL)

	var got string
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer live.Close()
	// The retry goes to the lane's Service, whose name resolves only in a
	// cluster: dial the live server for it.
	port := f.p.getBackendPort(context.Background(), "home")
	rp, ok := f.p.loadOrCreateProxy(k8surl.ServiceURL("home", "default", port, true))
	require.True(t, ok)
	rp.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, live.Listener.Addr().String())
	}}
	before := compatCount("home", reasoningRuleEnablesThinking)

	rec := f.serve(t, effortReq("/v1/chat/completions", "application/json", homeEffort))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, `{"model":"home-served","reasoning_effort":"low","max_tokens":7,"chat_template_kwargs":{"enable_thinking":true}}`, got)
	assert.Equal(t, before+1, compatCount("home", reasoningRuleEnablesThinking))
}

package proxy

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// reasoning_effort on a lane that serves with thinking off.
//
// Some chat templates raise an exception when a request carries a reasoning
// effort while thinking is off, and llama-server answers that with HTTP 500.
// A standard client sends only the OpenAI field, reasoning_effort, and has no
// way to say enable_thinking, so on such a lane every effort it picks fails.
// A Model annotated flexinfer.ai/reasoning-effort-compat has its chat
// completions edited so the effort does what the caller asked for:
//
//	thinking switch   reasoning_effort         edit                                    rule
//	not true          none, off, disabled      drop reasoning_effort                   effort_none
//	false             any other string         drop reasoning_effort                   thinking_off_wins
//	unset             any other string         set the kwarg enable_thinking: true     effort_enables_thinking
//	true, top level   any other string         set the kwarg enable_thinking: true     effort_enables_thinking
//	true, kwarg       not one the lane takes   replace it with the nearest one         effort_mapped
//	anything else                              none, the body is forwarded as sent
//
// The thinking switch is chat_template_kwargs.enable_thinking, else a
// top-level enable_thinking. llama-server hands the template the kwarg only, so
// the kwarg wins when both are set and a top-level true is copied into it.
//
// "The efforts the lane takes" is the annotation's value: a template may know
// low, high and xhigh and refuse medium even with thinking on. With the value
// "true" no effort is ever replaced. With a list, effort_enables_thinking
// replaces an unlisted effort too.
//
// The edits splice single fields (body_fields.go); every other byte of the
// body, and the whole body when no rule applies, is forwarded as sent.

// headerReasoningCompat names the rule that edited the request, followed by
// ";effort=<sent>-><forwarded>" when the effort was replaced.
const headerReasoningCompat = "X-FlexInfer-Reasoning-Compat"

// Rules, the rule label of flexinfer_proxy_reasoning_compat_total.
const (
	reasoningRuleEffortNone      = "effort_none"
	reasoningRuleThinkingOffWins = "thinking_off_wins"
	reasoningRuleEnablesThinking = "effort_enables_thinking"
	reasoningRuleEffortMapped    = "effort_mapped"
)

const (
	fieldReasoningEffort    = "reasoning_effort"
	fieldChatTemplateKwargs = "chat_template_kwargs"
	fieldEnableThinking     = "enable_thinking"
)

// reasoningEfforts are the known efforts, least first.
var reasoningEfforts = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// reasoningCompatPolicy is a lane's parsed annotation.
type reasoningCompatPolicy struct {
	enabled bool
	// efforts are indexes into reasoningEfforts, ascending; empty means the
	// lane takes every effort.
	efforts []int
}

// reasoningCompatPolicyFor parses the annotation: "true", or a comma list of
// the efforts the lane's template takes. Anything else is off.
func reasoningCompatPolicyFor(m *aiv1alpha2.Model) reasoningCompatPolicy {
	if m == nil {
		return reasoningCompatPolicy{}
	}
	v := strings.ToLower(strings.TrimSpace(m.Annotations[constants.AnnotationReasoningEffortCompat]))
	if v == "true" {
		return reasoningCompatPolicy{enabled: true}
	}
	var policy reasoningCompatPolicy
	for _, e := range strings.Split(v, ",") {
		if i := slices.Index(reasoningEfforts, strings.TrimSpace(e)); i >= 0 {
			policy.efforts = append(policy.efforts, i)
		}
	}
	slices.Sort(policy.efforts)
	policy.enabled = len(policy.efforts) > 0
	return policy
}

// effortFor returns the effort to forward for the one sent: the nearest the
// lane takes, the lower of two equally near. An effort the proxy does not
// know has no nearest and is forwarded as sent, for the engine to judge.
func (c reasoningCompatPolicy) effortFor(sent string) string {
	i := slices.Index(reasoningEfforts, strings.ToLower(strings.TrimSpace(sent)))
	if i < 0 || len(c.efforts) == 0 {
		return sent
	}
	best := c.efforts[0]
	for _, e := range c.efforts[1:] {
		if max(e-i, i-e) < max(best-i, i-best) {
			best = e
		}
	}
	return reasoningEfforts[best]
}

// reasoningEdit is what a rule did; the zero value means no rule applied.
type reasoningEdit struct {
	rule     string
	sent, to string // the effort, when it was replaced
}

func (e reasoningEdit) header() string {
	if e.sent == e.to {
		return e.rule
	}
	return e.rule + ";effort=" + e.sent + "->" + e.to
}

// thinkingSwitch reads enable_thinking from a JSON object. ok is false when
// the field is present and neither a boolean nor null.
func thinkingSwitch(object []byte) (value, set, ok bool) {
	raw, found := topLevelValue(object, fieldEnableThinking)
	if !found || isJSONNull(raw) {
		return false, false, true
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, false, false
	}
	return value, true, true
}

// normalizeReasoningEffort applies the rules above to a chat completion body.
// The input is never modified; when no rule applies it is returned as is.
func normalizeReasoningEffort(body []byte, policy reasoningCompatPolicy) ([]byte, reasoningEdit) {
	var none reasoningEdit
	// Most bodies never name the field; do not parse a long prompt to learn it.
	if !policy.enabled || !bytes.Contains(body, []byte(`"`+fieldReasoningEffort+`"`)) {
		return body, none
	}
	rawEffort, found := topLevelValue(body, fieldReasoningEffort)
	if !found {
		return body, none
	}
	// A null, empty or non-string effort asks for nothing the proxy can name.
	var effort string
	if err := json.Unmarshal(rawEffort, &effort); err != nil || strings.TrimSpace(effort) == "" {
		return body, none
	}

	kwargs, found := topLevelValue(body, fieldChatTemplateKwargs)
	if !found || isJSONNull(kwargs) {
		kwargs = json.RawMessage(`{}`)
	} else if kwargs[0] != '{' {
		return body, none
	}
	kwargOn, kwargSet, ok := thinkingSwitch(kwargs)
	if !ok {
		return body, none
	}
	on, set := kwargOn, kwargSet
	if !kwargSet {
		if on, set, ok = thinkingSwitch(body); !ok {
			return body, none
		}
	}

	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "none", "off", "disabled":
		if on {
			return body, none // a contradiction; the engine answers it
		}
		return deleteTopLevelField(body, fieldReasoningEffort), reasoningEdit{rule: reasoningRuleEffortNone}
	}
	if set && !on {
		return deleteTopLevelField(body, fieldReasoningEffort), reasoningEdit{rule: reasoningRuleThinkingOffWins}
	}

	out, edit := body, none
	if !kwargSet {
		kwargs, _ = setTopLevelField(kwargs, fieldEnableThinking, []byte("true"))
		out, _ = setTopLevelField(out, fieldChatTemplateKwargs, kwargs)
		edit.rule = reasoningRuleEnablesThinking
	}
	if to := policy.effortFor(effort); to != effort {
		out, _ = setTopLevelField(out, fieldReasoningEffort, []byte(`"`+to+`"`))
		edit.sent, edit.to = strings.ToLower(strings.TrimSpace(effort)), to
		if edit.rule == "" {
			edit.rule = reasoningRuleEffortMapped
		}
	}
	return out, edit
}

// applyReasoningCompat edits a chat completion for the lane that is about to
// serve it, and names the rule on w. serveProxy calls it for every lane a
// request reaches, always with the caller's own body, so a request that moves
// between lanes is edited for each of them separately.
func (p *Proxy) applyReasoningCompat(w http.ResponseWriter, r *http.Request, lane string, body []byte) []byte {
	// A lane this request was replayed from may have named its own rule.
	w.Header().Del(headerReasoningCompat)
	if !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") ||
		!bytes.Contains(body, []byte(`"`+fieldReasoningEffort+`"`)) {
		return body
	}
	out, edit := normalizeReasoningEffort(body, reasoningCompatPolicyFor(p.peekModel(r.Context(), lane)))
	if edit.rule == "" {
		return body
	}
	w.Header().Set(headerReasoningCompat, edit.header())
	reasoningCompatTotal.WithLabelValues(lane, edit.rule).Inc()
	slog.Info("reasoning effort normalized",
		append([]any{
			"event", "reasoning_compat",
			"model", lane,
			"rule", edit.header(),
		}, callerIdentityFrom(r).logAttrs()...)...)
	return out
}

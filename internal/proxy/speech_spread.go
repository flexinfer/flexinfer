package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/benchmarkconfig"
)

// Segment placement over a service label's copies.
//
// A speech request names its token lane once, but each segment is its own
// /v1/completions forward with its own prompt (voice and text) and nothing
// carried over from the segment before: no KV cache, no seed, no previous
// tokens. Any copy that serves the same weights with the same voices can
// therefore generate any segment, and the queue a segment's frames go into,
// not the lane that made them, fixes where they play.
//
// When the request's model is a service label that has a standby copy
// (flexinfer.ai/standby-for, standby.go), the label is one the operator has
// asked to be picked by free seats, and the pipeline does that per segment:
//
//   - Segment 0 goes to the member the request was resolved to (speechLane),
//     which already took the label's pick.
//   - Every later segment is placed when its parallel slot frees, by the
//     same seat-aware pick (pickElastic) over the label's speech members that
//     offer the request's voice and name the same decode lane. The pipeline's
//     own segments in flight count against a lane's seats: each is a forward
//     through handleRequest and trackAndServe, so it holds a connection on
//     its lane, and the pick's reservation covers the moment between the
//     pick and that connection. A group whose Ready members are all at their
//     seats stamps demand on its standby, unless the request is the
//     proxy-internal background workload.
//   - A segment whose lane fails before the segment has one audio frame (no
//     response, a 429 or 5xx, or a 200 stream that broke or reported an error
//     before its first frame) is generated once more on another Ready
//     member, chosen by the same pick. Nothing of it has been played, so
//     the audio is unchanged. A failure after its first frame, a 4xx, or a
//     second failure is the request's error as before.
//
// A token model named directly, by an alias, or by a label without a
// standby keeps every segment on the lane the request was resolved to, as it
// always did: those labels are picked once per request by the configured
// strategy, which knows nothing of seats.
//
// The forward of a segment names its lane in the body, so the served-model
// rewrite, the lane's first-byte budget and breaker (rejectLane), its QoS
// seat and its request counters are that lane's own.

// speechSegmentAttempts bounds how many lanes one segment is tried on.
const speechSegmentAttempts = 2

// speechGroup is the service label a speech request named, with its members;
// empty when the request named a Model or an alias.
type speechGroup struct {
	label   string
	members []string
}

// speechPlacement is where a request's segments may go. nil keeps every
// segment on the request's lane.
type speechPlacement struct {
	label string
	// members are the label's speech lanes that can take a segment of this
	// request, the request's lane among them.
	members []string
	// background marks the proxy-internal workload, which never wakes a
	// standby.
	background bool
}

// speechBackground reports whether r is the proxy-internal background
// workload. Unlike isBackgroundRequest it leaves the header in place: the
// pipeline's forwards are clones of r and must carry it to handleRequest.
func speechBackground(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get(benchmarkconfig.HeaderInternalWorkloadClass)),
		benchmarkconfig.WorkloadClassBackground)
}

// speechSpread decides whether the segments of a request on lane may be
// placed over group, and on which members: only when group's label has a
// standby, and only on members that are the same speech lane for this
// request (the pipeline, the voice and the decode lane).
func (p *Proxy) speechSpread(r *http.Request, group speechGroup, lane *aiv1alpha2.Model, desc *SpeechDescriptor, voice string) *speechPlacement {
	if group.label == "" || len(group.members) == 0 {
		return nil
	}
	ctx := r.Context()
	if len(p.standbysFor(ctx, group.label)) == 0 {
		return nil
	}
	members := []string{lane.Name}
	for _, n := range group.members {
		if n == lane.Name {
			continue
		}
		m, err := p.getModel(ctx, n)
		if err != nil {
			continue
		}
		d := speechDescriptor(m)
		if d == nil || d.DecodeModel != desc.DecodeModel || !containsString(d.Voices, voice) {
			slog.Debug("speech segments skip a label member that is not the same speech lane",
				"label", group.label, "member", n, "lane", lane.Name)
			continue
		}
		members = append(members, n)
	}
	return &speechPlacement{label: group.label, members: members, background: speechBackground(r)}
}

// place picks the lane for a segment from the members not in tried. ok is
// false when none of them is Ready: the caller then keeps the lane it has.
// Each placement is one flexinfer_proxy_label_group_route_decisions_total
// increment, as a request's pick is.
func (s *speechRun) place(ctx context.Context, tried []string) (string, bool) {
	sp := s.spread
	if sp == nil {
		return "", false
	}
	candidates := make([]string, 0, len(sp.members))
	for _, n := range sp.members {
		if !containsString(tried, n) {
			candidates = append(candidates, n)
		}
	}
	if len(candidates) == 0 {
		return "", false
	}
	if sp.background {
		ctx = withoutStandbyWake(ctx)
	}
	name, outcome, ok := s.p.pickElastic(ctx, sp.label, candidates)
	if !ok {
		return "", false
	}
	strategy := s.p.labelGroupRouting
	if strategy == labelGroupRoutingRR {
		strategy = "round-robin"
	}
	return observeLabelGroupPick(sp.label, strategy, outcome, name), true
}

// segmentLane is the lane segment index starts on.
func (s *speechRun) segmentLane(ctx context.Context, index int) string {
	if index == 0 || s.spread == nil {
		return s.lane
	}
	if lane, ok := s.place(ctx, nil); ok {
		return lane
	}
	return s.lane
}

// retryable reports whether the forward this sink received failed before the
// segment had any audio, in a way another copy of the lane may not.
func (k *speechTokenSink) retryable(ctx context.Context, panicked bool) bool {
	if ctx.Err() != nil || k.q.frameCount() > 0 {
		return false
	}
	switch {
	case k.status == 0:
		return true
	case k.status == http.StatusOK:
		return panicked || k.streamErr != ""
	default:
		return k.status == http.StatusTooManyRequests || k.status >= http.StatusInternalServerError
	}
}

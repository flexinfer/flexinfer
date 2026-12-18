/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/constants"
	"github.com/flexinfer/flexinfer/pkg/modelmeta"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
)

// The 2026-10-30 gfx1100 placement layout
// (.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md §6):
// cblevins-5930k always holds the workhorse; cblevins-7900xtx is the flex
// card, with the Mills warm lane as its idle tenant and the creative lanes on
// demand above it. These tests run the shared-group election over the real
// deploy/models manifests, so a later priority or warm-policy edit that
// breaks the layout fails here instead of on the cards.

const (
	layoutGFX1100BudgetMB = 24576 // deploy/gpuprofiles/gfx1100.yaml vramMB
	// layoutWorkhorse is the 5930k's always-on workhorse: the Qwen4 lane since
	// the swap MR (C0 of row gfx1100-5930k-workhorse-qwen4-2026-12-15), the
	// Qwen3.8-27B lane before it.
	layoutWorkhorse = "qwen4-35b-a3b-workhorse"
	// layout5930kParkedWorkhorse is the Qwen3.8-27B workhorse C0 parked: kept
	// with its Model and Local cache as the rollback.
	layout5930kParkedWorkhorse = "qwen38-27b-autoround-workhorse"
	// layoutWarmLane is the XTX's always-on text tenant: the Qwen4 lane since
	// the 2026-12-15 swap (row xtx-qwen4-tenant-swap-2026-12-15), the 128K
	// Qwen3.8-27B lane before it.
	layoutWarmLane = "qwen4-35b-a3b-xtx"
	layout128KLane = "qwen38-27b-xtx-warm-canary"
)

var layout5930kMembers = []string{
	layoutWorkhorse,
	layout5930kParkedWorkhorse,
	"qwen36-27b-autoround-workhorse",
	"qwen36-27b-fable-gptq",
	"muse-glimmer-30b-tools",
	"qwen35-9b-ablit-rp-5930k",
	"qwen36-35b-mtp-uncensored-5930k",
}

var layoutXTXCreative = []string{
	"qwen-image-21-gfx1100",
	"wan21-t2v-1p3b-gfx1100",
	"wan21-vace-1p3b-i2v-gfx1100",
	"stable-audio-open-gfx1100",
}

// layoutXTXParked are the XTX members that must stay below the idle tenant:
// a demand on any of them preempting the 23 GB warm lane would cost ~3 min of
// swap per TTS decode or probe.
var layoutXTXParked = []string{
	"snac-decode-gfx1100",
	"orpheus-3b-7900xtx",
	"whisper-large-v3-turbo",
}

// layoutXTXOnDemandText are the XTX text lanes that sit between the idle
// tenant (300) and the creative tier (500): a request addressed to one takes
// the card from the 128K lane, a render takes it from them, and the 128K lane
// returns once they scale to zero. They claim none of the workhorse labels, so
// only a caller that names one can start a swap. The 128K lane moved here in
// the 2026-12-15 tenant swap; the Qwen4 lane left it.
var layoutXTXOnDemandText = []string{
	layout128KLane,
}

// layoutXTXRuntimeLanes are the XTX lanes the 7900xtx runtime DaemonSet
// serves in-pod (D1 step 3, research next-differentiators-2026-10-31 §6.1),
// one MR per lane: the warm lane first, then the creative lanes once the
// runtime image carries what they need.
//
// The warm lane left the list on 2026-11-21: it became the 128K lane
// (fp8 segmented attention + embeddings in host memory on runtime@51afd0d3,
// row xtx-128k-fp8-segmented-s7-2026-11-21), and the XTX runtime image
// carries neither patch, so it is a dedicated Deployment again.
var layoutXTXRuntimeLanes = []string{
	"qwen-image-21-gfx1100",
	"wan21-t2v-1p3b-gfx1100",
	"wan21-vace-1p3b-i2v-gfx1100",
	"stable-audio-open-gfx1100",
}

func loadLayoutGroup(t *testing.T, names ...string) map[string]*aiv1alpha2.Model {
	t.Helper()
	out := make(map[string]*aiv1alpha2.Model, len(names))
	for _, name := range names {
		out[name] = loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", name+".yaml"))
	}
	return out
}

func layoutMembers(models map[string]*aiv1alpha2.Model) []*aiv1alpha2.Model {
	out := make([]*aiv1alpha2.Model, 0, len(models))
	for _, m := range models {
		out = append(out, m)
	}
	return out
}

func layoutReady(m *aiv1alpha2.Model, lastDemand *time.Time) {
	m.Status.Phase = aiv1alpha2.ModelPhaseReady
	m.Status.SharedGroup = &aiv1alpha2.SharedGroupStatus{GroupName: m.Spec.GPU.Shared, State: "Active"}
	if lastDemand != nil {
		m.Status.LastActiveTime = &metav1.Time{Time: *lastDemand}
	}
}

func layoutDemanded(m *aiv1alpha2.Model, at time.Time) {
	m.Status.Phase = aiv1alpha2.ModelPhasePreempted
	m.Status.SharedGroup = &aiv1alpha2.SharedGroupStatus{GroupName: m.Spec.GPU.Shared, State: "Queued"}
	m.Status.LastActiveTime = &metav1.Time{Time: at}
}

func layoutNames(models []*aiv1alpha2.Model) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Name)
	}
	return out
}

func TestPlacementLayoutManifestsMatchTheirCards(t *testing.T) {
	cases := map[string]struct {
		group, host string
		names       []string
	}{
		"5930k": {"5930k-textgen", "cblevins-5930k", layout5930kMembers},
		"xtx": {"7900xtx-textgen", "cblevins-7900xtx",
			append(append(append([]string{layoutWarmLane, "qwen35-9b-ablit-rp"}, layoutXTXCreative...), layoutXTXParked...), layoutXTXOnDemandText...)},
	}
	for card, tc := range cases {
		for name, m := range loadLayoutGroup(t, tc.names...) {
			if got := m.Spec.GPU.Shared; got != tc.group {
				t.Errorf("%s/%s: gpu.shared = %q, want %q", card, name, got, tc.group)
			}
			if got := m.Spec.NodeSelector["kubernetes.io/hostname"]; got != tc.host {
				t.Errorf("%s/%s: nodeSelector hostname = %q, want %q", card, name, got, tc.host)
			}
			// The XTX advertises amd.com/gpu=2 (dGPU + Raphael iGPU): a dedicated
			// pod that claims one slot can be handed the iGPU.
			if card == "xtx" && m.Spec.GetConfigMap()["dedicatedDeployment"] == true {
				if m.Spec.GPU.Count == nil || *m.Spec.GPU.Count != 2 {
					t.Errorf("xtx/%s: dedicated lane must claim gpu.count 2", name)
				}
			}
		}
	}
}

func TestPlacementLayout5930kWorkhorseIsNeverPreempted(t *testing.T) {
	now := time.Now()
	group := loadLayoutGroup(t, layout5930kMembers...)
	workhorse := group[layoutWorkhorse]
	if !isWarmPinnedSharedModel(workhorse) || !isWarmPrimaryModel(workhorse) {
		t.Fatalf("%s must be minReplicas>=1 and warmPolicy primary", layoutWorkhorse)
	}
	for name := range group {
		if name == layoutWorkhorse {
			continue
		}
		t.Run(name, func(t *testing.T) {
			group := loadLayoutGroup(t, layout5930kMembers...)
			layoutReady(group[layoutWorkhorse], nil)
			layoutDemanded(group[name], now)
			members := layoutMembers(group)

			active := chooseSharedGroupLeaders(members, now, true, layoutGFX1100BudgetMB, false)
			if got := layoutNames(active); len(got) != 1 || got[0] != layoutWorkhorse {
				t.Fatalf("demand on %s changed the Active set to %v, want [%s]", name, got, layoutWorkhorse)
			}
			// Statically parked: the proxy fast-fails instead of starting a
			// cold load the election would kill.
			if !staticallyParkedInGroup(group[name], active[0], active, true, layoutGFX1100BudgetMB) {
				t.Fatalf("%s is not statically parked behind %s", name, layoutWorkhorse)
			}
		})
	}
}

// The C0 cutover on the 5930k (row gfx1100-5930k-workhorse-qwen4-2026-12-15),
// run on the real manifests from the state C0 merges into: the Qwen3.8-27B
// lane Ready and Active, the Qwen4 lane staged (cache ready, no pod).
//   - While the Qwen3.8-27B lane has demand inside the 2-minute window it
//     keeps the card: nothing is cut mid-request by the warm-primary reclaim.
//   - A request that names the Qwen4 lane swaps at once: a demanded member of
//     higher priority preempts a Ready one, busy or not.
//   - Once the Qwen3.8-27B lane has been idle 2 minutes the Qwen4 primary
//     reclaims the card with no demand of its own.
//   - The two never share the card (23,300 + 22,000 MiB is over the budget).
//   - If the Qwen4 lane cannot run (Failed), the parked lane is the member the
//     election falls back to, and it is not statically parked.
//   - A revert of C0's role fields brings the Qwen3.8-27B lane back by itself
//     once the Qwen4 lane has been idle 2 minutes.
func TestPlacementLayout5930kQwen4SwapCutover(t *testing.T) {
	now := time.Now()
	elect := func(group map[string]*aiv1alpha2.Model) []*aiv1alpha2.Model {
		return chooseSharedGroupLeaders(layoutMembers(group), now, true, layoutGFX1100BudgetMB, false)
	}
	staged := func(m *aiv1alpha2.Model) {
		m.Status.Phase = aiv1alpha2.ModelPhaseIdle
		m.Status.Cache = &aiv1alpha2.CacheStatus{Ready: true}
		m.Status.SharedGroup = &aiv1alpha2.SharedGroupStatus{GroupName: m.Spec.GPU.Shared, State: "Queued"}
	}

	// Busy incumbent, nobody names the Qwen4 lane: the incumbent keeps the
	// card, and the Qwen4 lane is not statically parked behind it.
	busy := loadLayoutGroup(t, layout5930kMembers...)
	last := now.Add(-30 * time.Second)
	layoutReady(busy[layout5930kParkedWorkhorse], &last)
	staged(busy[layoutWorkhorse])
	active := elect(busy)
	if got := layoutNames(active); len(got) != 1 || got[0] != layout5930kParkedWorkhorse {
		t.Fatalf("busy incumbent: Active set %v, want [%s]", got, layout5930kParkedWorkhorse)
	}
	if staticallyParkedInGroup(busy[layoutWorkhorse], active[0], active, true, layoutGFX1100BudgetMB) {
		t.Fatalf("%s is statically parked behind the busy incumbent: a request naming it could not start the swap", layoutWorkhorse)
	}

	// A request names the Qwen4 lane while the incumbent is busy: swap now.
	named := loadLayoutGroup(t, layout5930kMembers...)
	layoutReady(named[layout5930kParkedWorkhorse], &last)
	layoutDemanded(named[layoutWorkhorse], now)
	named[layoutWorkhorse].Status.Cache = &aiv1alpha2.CacheStatus{Ready: true}
	if got := layoutNames(elect(named)); len(got) != 1 || got[0] != layoutWorkhorse {
		t.Fatalf("demand on %s: Active set %v, want [%s]", layoutWorkhorse, got, layoutWorkhorse)
	}

	// Incumbent idle past the 2-minute window: the primary reclaims the card.
	idle := loadLayoutGroup(t, layout5930kMembers...)
	last = now.Add(-3 * time.Minute)
	layoutReady(idle[layout5930kParkedWorkhorse], &last)
	staged(idle[layoutWorkhorse])
	active = elect(idle)
	if got := layoutNames(active); len(got) != 1 || got[0] != layoutWorkhorse {
		t.Fatalf("idle incumbent: Active set %v, want [%s] alone", got, layoutWorkhorse)
	}
	if !staticallyParkedInGroup(idle[layout5930kParkedWorkhorse], active[0], active, true, layoutGFX1100BudgetMB) {
		t.Fatalf("%s is not statically parked behind %s after the swap", layout5930kParkedWorkhorse, layoutWorkhorse)
	}

	// The Qwen4 lane Failed: the parked lane is elected and can be named.
	failed := loadLayoutGroup(t, layout5930kMembers...)
	failed[layoutWorkhorse].Status.Phase = aiv1alpha2.ModelPhaseFailed
	failed[layout5930kParkedWorkhorse].Status.Phase = aiv1alpha2.ModelPhasePreempted
	failed[layout5930kParkedWorkhorse].Status.Cache = &aiv1alpha2.CacheStatus{Ready: true}
	if got := layoutNames(elect(failed)); len(got) == 0 || got[0] != layout5930kParkedWorkhorse {
		t.Fatalf("with %s Failed the election chose %v, want %s first", layoutWorkhorse, got, layout5930kParkedWorkhorse)
	}

	// Revert: the pre-C0 role fields on both lanes, the Qwen4 lane Ready and
	// idle 3 minutes (its labels left with the revert).
	revert := loadLayoutGroup(t, layout5930kMembers...)
	setRoles := func(m *aiv1alpha2.Model, priority, minReplicas int32, policy string) {
		m.Spec.GPU.Priority = &priority
		m.Spec.Serverless.MinReplicas = &minReplicas
		cfg := map[string]any{}
		for k, v := range m.Spec.GetConfigMap() {
			cfg[k] = v
		}
		cfg["warmPolicy"] = policy
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatalf("encode config: %v", err)
		}
		m.Spec.Config = &apiextensionsv1.JSON{Raw: raw}
	}
	setRoles(revert[layout5930kParkedWorkhorse], 900, 1, "primary")
	setRoles(revert[layoutWorkhorse], 850, 0, "ondemand")
	layoutReady(revert[layoutWorkhorse], &last)
	staged(revert[layout5930kParkedWorkhorse])
	if got := layoutNames(elect(revert)); len(got) != 1 || got[0] != layout5930kParkedWorkhorse {
		t.Fatalf("after a revert of C0 the Active set is %v, want [%s]", got, layout5930kParkedWorkhorse)
	}
}

func TestPlacementLayoutXTXCreativeTakesTheCardOnDemand(t *testing.T) {
	now := time.Now()
	for _, name := range layoutXTXCreative {
		t.Run(name, func(t *testing.T) {
			group := loadLayoutGroup(t, append([]string{layoutWarmLane}, layoutXTXCreative...)...)
			layoutReady(group[layoutWarmLane], nil)
			layoutDemanded(group[name], now)
			members := layoutMembers(group)

			if staticallyParkedInGroup(group[name], group[layoutWarmLane], []*aiv1alpha2.Model{group[layoutWarmLane]}, true, layoutGFX1100BudgetMB) {
				t.Fatalf("%s is statically parked behind the idle tenant", name)
			}
			active := chooseSharedGroupLeaders(members, now, true, layoutGFX1100BudgetMB, false)
			if len(active) == 0 || active[0].Name != name {
				t.Fatalf("demand on %s elected %v, want it first", name, layoutNames(active))
			}
		})
	}
}

func TestPlacementLayoutXTXParkedLanesNeverPreemptTheWarmLane(t *testing.T) {
	now := time.Now()
	for _, name := range layoutXTXParked {
		t.Run(name, func(t *testing.T) {
			group := loadLayoutGroup(t, append([]string{layoutWarmLane}, layoutXTXParked...)...)
			layoutReady(group[layoutWarmLane], nil)
			layoutDemanded(group[name], now)

			active := chooseSharedGroupLeaders(layoutMembers(group), now, true, layoutGFX1100BudgetMB, false)
			if got := layoutNames(active); len(got) != 1 || got[0] != layoutWarmLane {
				t.Fatalf("demand on %s changed the Active set to %v, want [%s]", name, got, layoutWarmLane)
			}
		})
	}
}

func TestPlacementLayoutXTXCreativeLanesQueueFirstComeFirstServed(t *testing.T) {
	now := time.Now()
	load := func() map[string]*aiv1alpha2.Model {
		return loadLayoutGroup(t, append([]string{layoutWarmLane}, layoutXTXCreative...)...)
	}
	const holder, next = "qwen-image-21-gfx1100", "wan21-vace-1p3b-i2v-gfx1100"

	// Holder busy (in-flight requests keep its demand fresh): no mid-render kill.
	busy := load()
	last := now.Add(-30 * time.Second)
	layoutReady(busy[holder], &last)
	layoutDemanded(busy[next], now)
	busy[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
	if got := chooseSharedGroupLeaders(layoutMembers(busy), now, true, layoutGFX1100BudgetMB, false); got[0].Name != holder {
		t.Fatalf("busy %s lost the card to %s: %v", holder, next, layoutNames(got))
	}

	// Holder idle past the 2 min demand window: the queued lane gets the card.
	idle := load()
	last = now.Add(-3 * time.Minute)
	layoutReady(idle[holder], &last)
	layoutDemanded(idle[next], now)
	idle[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
	if got := chooseSharedGroupLeaders(layoutMembers(idle), now, true, layoutGFX1100BudgetMB, false); got[0].Name != next {
		t.Fatalf("idle %s kept the card from %s: %v", holder, next, layoutNames(got))
	}
}

func TestPlacementLayoutXTXWarmLaneReturnsWhenCreativeIdlesOut(t *testing.T) {
	now := time.Now()
	const creative = "qwen-image-21-gfx1100"
	load := func() map[string]*aiv1alpha2.Model {
		return loadLayoutGroup(t, layoutWarmLane, creative, "snac-decode-gfx1100")
	}

	// Creative Ready and quiet for 3 min, Mills demand on the warm lane: an
	// ondemand idle tenant does not reclaim inside the creative idleTimeout.
	held := load()
	last := now.Add(-3 * time.Minute)
	layoutReady(held[creative], &last)
	layoutDemanded(held[layoutWarmLane], now)
	if got := chooseSharedGroupLeaders(layoutMembers(held), now, true, layoutGFX1100BudgetMB, false); got[0].Name != creative {
		t.Fatalf("warm lane reclaimed inside the creative idle window: %v", layoutNames(got))
	}

	// Creative scaled to zero after its idleTimeout: the warm-pinned tenant wins
	// with or without its own demand.
	for _, warmDemand := range []bool{false, true} {
		back := load()
		back[creative].Status.Phase = aiv1alpha2.ModelPhaseIdle
		back[creative].Status.LastActiveTime = &metav1.Time{Time: now.Add(-20 * time.Minute)}
		back[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
		if warmDemand {
			back[layoutWarmLane].Status.LastActiveTime = &metav1.Time{Time: now}
		}
		if got := chooseSharedGroupLeaders(layoutMembers(back), now, true, layoutGFX1100BudgetMB, false); got[0].Name != layoutWarmLane {
			t.Fatalf("warmDemand=%v: idle tenant did not return: %v", warmDemand, layoutNames(got))
		}
	}

	// A creative lane leaves room for SNAC decode beside it (multiModel).
	shared := load()
	last = now.Add(-10 * time.Second)
	layoutReady(shared[creative], &last)
	layoutDemanded(shared["snac-decode-gfx1100"], now)
	shared[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
	got := layoutNames(chooseSharedGroupLeaders(layoutMembers(shared), now, true, layoutGFX1100BudgetMB, false))
	if len(got) != 2 || got[0] != creative || got[1] != "snac-decode-gfx1100" {
		t.Fatalf("snac should co-reside with %s, got %v", creative, got)
	}
}

func TestPlacementLayoutXTXOnDemandTextSitsBetweenIdleTenantAndCreative(t *testing.T) {
	now := time.Now()
	const creative = "qwen-image-21-gfx1100"
	for _, name := range layoutXTXOnDemandText {
		t.Run(name, func(t *testing.T) {
			load := func() map[string]*aiv1alpha2.Model {
				return loadLayoutGroup(t, append([]string{layoutWarmLane, creative, name}, layoutXTXParked...)...)
			}
			elect := func(group map[string]*aiv1alpha2.Model) []string {
				return layoutNames(chooseSharedGroupLeaders(layoutMembers(group), now, true, layoutGFX1100BudgetMB, false))
			}

			// A request addressed to the lane takes the card from the idle tenant.
			asked := load()
			layoutReady(asked[layoutWarmLane], nil)
			layoutDemanded(asked[name], now)
			if staticallyParkedInGroup(asked[name], asked[layoutWarmLane], []*aiv1alpha2.Model{asked[layoutWarmLane]}, true, layoutGFX1100BudgetMB) {
				t.Fatalf("%s is statically parked behind the idle tenant", name)
			}
			if got := elect(asked); len(got) == 0 || got[0] != name {
				t.Fatalf("demand on %s elected %v, want it first", name, got)
			}

			// Mills demand on the idle tenant does not take the card back while
			// the lane is inside its idleTimeout.
			last := now.Add(-3 * time.Minute)
			held := load()
			layoutReady(held[name], &last)
			layoutDemanded(held[layoutWarmLane], now)
			if got := elect(held); got[0] != name {
				t.Fatalf("idle tenant reclaimed inside the %s idle window: %v", name, got)
			}

			// A render takes the card from the lane.
			render := load()
			layoutReady(render[name], &last)
			render[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
			layoutDemanded(render[creative], now)
			if got := elect(render); got[0] != creative {
				t.Fatalf("demand on %s while %s held the card elected %v", creative, name, got)
			}

			// The parked voice lanes never take it.
			for _, parked := range layoutXTXParked {
				voice := load()
				layoutReady(voice[name], &last)
				voice[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
				layoutDemanded(voice[parked], now)
				if got := elect(voice); got[0] != name {
					t.Fatalf("demand on %s moved the card from %s: %v", parked, name, got)
				}
			}

			// Scaled to zero after its idleTimeout: the idle tenant returns.
			back := load()
			back[name].Status.Phase = aiv1alpha2.ModelPhaseIdle
			back[name].Status.LastActiveTime = &metav1.Time{Time: now.Add(-20 * time.Minute)}
			back[layoutWarmLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
			if got := elect(back); got[0] != layoutWarmLane {
				t.Fatalf("idle tenant did not return after %s scaled to zero: %v", name, got)
			}

			// The lane claims no label the workhorse lanes serve, so no shared
			// route can start a swap.
			claimed := map[string]bool{}
			for _, l := range back[layoutWarmLane].Spec.ServiceLabels {
				claimed[l] = true
			}
			for _, l := range back[name].Spec.ServiceLabels {
				if claimed[l] {
					t.Fatalf("%s claims the idle tenant's label %q", name, l)
				}
			}
		})
	}
}

// The Qwen4 lane loads only with the n-gram table kept off the card: the
// layer weights are 18.7 GiB and the table another 10.7 GiB. The typed keys
// must reach llama-server, and no command wrapper may stand in for them.
func TestPlacementLayoutXTXQwen4LaneRendersItsLoadFlags(t *testing.T) {
	model := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", "qwen4-35b-a3b-xtx.yaml"))
	if _, wrapped := modelConfigMapForTest(t, model)["command"]; wrapped {
		t.Fatalf("the lane must use the typed llama.cpp keys, not a command wrapper")
	}
	// The MTP opt-in renders only against a profile that certifies it: the
	// shipped gfx1100 profile.
	deployment := renderDedicatedFlagDeployment(t, model, loadGfx1100GPUProfile(t))
	if n := len(deployment.Spec.Template.Spec.Containers); n == 0 {
		t.Fatalf("rendered Deployment has no container")
	}
	args := strings.Join(deployment.Spec.Template.Spec.Containers[0].Args, " ")
	for _, want := range []string{
		"--override-tensor per_layer_token_embd=CPU",
		"--load-mode mmap",
		"--lazy-mode on",
		// Unified spec (row xtx-qwen4-tenant-unified-2026-12-15): thinking off
		// by default, callers opt in per request; the budget caps an opt-in.
		"--reasoning off",
		"--reasoning-budget 8192",
		"--ctx-size 131072",
		"--ubatch-size 512",
		"--parallel 1",
		"--cache-type-k q8_0",
		"--cache-type-v q8_0",
		// The MTP draft head as certified (row xtx-qwen4-mtp-fit64-2026-12-17).
		"--spec-type draft-mtp",
		"--spec-draft-n-max 2",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("rendered args miss %q:\n%s", want, args)
		}
	}
	// The certificate is draft-mtp-draft2-min0: an explicit draftMin, or the
	// pre-b8955 spelling that aborts b13335, must not appear.
	for _, unwanted := range []string{"--spec-draft-n-min", "--draft-max", "--draft-min"} {
		if strings.Contains(args, unwanted) {
			t.Fatalf("rendered args carry %q, outside the certified draft-mtp-draft2-min0 spec:\n%s", unwanted, args)
		}
	}
	env := map[string]string{}
	for _, e := range deployment.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	// One slot owns the whole context, so there is no pool to unify; the
	// two-slot spec's env must not linger.
	if v, ok := env["LLAMA_ARG_KV_UNIFIED"]; ok {
		t.Fatalf("LLAMA_ARG_KV_UNIFIED = %q in the rendered container; the one-slot spec does not set it", v)
	}
	// The draft context's settings have no typed key. The micro-batch is
	// what fits the card: at the default (512) and at 256 the spec failed on
	// card memory, at 64 it passed (rows xtx-qwen4-mtp-fit-2026-12-16 and
	// xtx-qwen4-mtp-fit64-2026-12-17).
	for name, want := range map[string]string{
		"LLAMA_ARG_SPEC_DRAFT_CACHE_TYPE_K": "q8_0",
		"LLAMA_ARG_SPEC_DRAFT_CACHE_TYPE_V": "q8_0",
		"LLAMA_ARG_SPEC_DRAFT_P_MIN":        "0",
		"LLAMA_ARG_SPEC_DRAFT_N_UBATCH":     "64",
	} {
		if got, ok := env[name]; !ok || got != want {
			t.Fatalf("%s = %q (set %v) in the rendered container, want %q", name, got, ok, want)
		}
	}
	// No server-wide effort (KT-QWEN4-TENANT-THINK C2): llama.cpp (b13034 and
	// b13335) adds it to every request's template kwargs, and the template
	// then raises on a request with enable_thinking=false, which Mills sends.
	// The template's own default effort is high.
	if v, ok := env["LLAMA_ARG_REASONING_EFFORT"]; ok {
		t.Fatalf("LLAMA_ARG_REASONING_EFFORT = %q in the rendered container; a server-wide effort breaks enable_thinking=false requests", v)
	}
}

// The 5930k workhorse (the Qwen4 lane since C0; staged before it) renders the
// one spec the owner chose for both 7900 XTX cards on 2026-12-15 and row
// xtx-qwen4-mtp-fit64-2026-12-17 certifies: the XTX tenant's load flags, one
// slot of 131,072 tokens with q8_0 KV for the main and the draft context, the
// MTP draft head with a window of 2, p-min 0 and a draft micro-batch of 64,
// and thinking off (row gfx1100-5930k-workhorse-qwen4-2026-12-15). C0 moved
// only its role fields, so the pod it starts is this spec.
func TestPlacementLayout5930kQwen4WorkhorseRendersItsLoadFlags(t *testing.T) {
	model := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", layoutWorkhorse+".yaml"))
	if _, wrapped := modelConfigMapForTest(t, model)["command"]; wrapped {
		t.Fatalf("the lane must use the typed llama.cpp keys, not a command wrapper")
	}
	if model.Spec.GPU.Count == nil || *model.Spec.GPU.Count != 1 {
		t.Fatalf("gpu.count must be 1: cblevins-5930k advertises one amd.com/gpu")
	}
	// The repository's gfx1100 GPUProfile: with specType set, ensureDeployment
	// checks its draft-mtp certificate against the lane's image.
	deployment := renderDedicatedFlagDeployment(t, model, loadGfx1100GPUProfile(t))
	if n := len(deployment.Spec.Template.Spec.Containers); n == 0 {
		t.Fatalf("rendered Deployment has no container")
	}
	container := deployment.Spec.Template.Spec.Containers[0]
	if container.Image != model.Spec.Image {
		t.Fatalf("rendered image %q, want spec.image %q", container.Image, model.Spec.Image)
	}
	args := " " + strings.Join(container.Args, " ") + " "
	for _, want := range []string{
		"--override-tensor per_layer_token_embd=CPU",
		"--load-mode mmap",
		"--lazy-mode on",
		"--reasoning off",
		"--reasoning-budget 8192",
		"--ctx-size 131072",
		"--parallel 1",
		"--cache-type-k q8_0",
		"--cache-type-v q8_0",
		"--batch-size 2048",
		"--ubatch-size 512",
		"--spec-type draft-mtp",
		"--spec-draft-n-max 2",
	} {
		if !strings.Contains(args, " "+want+" ") {
			t.Fatalf("rendered args miss %q:\n%s", want, args)
		}
	}
	// No draftMin: the certified capability is draft-mtp-draft2-min0. The
	// pre-b8955 spellings abort llama-server at startup.
	for _, unwanted := range []string{"--spec-draft-n-min", "--draft-max", "--draft-min"} {
		if strings.Contains(args, " "+unwanted+" ") {
			t.Fatalf("rendered args carry %q:\n%s", unwanted, args)
		}
	}
	// The draft context's settings are env only (no typed key renders them).
	// The micro-batch is what row xtx-qwen4-mtp-fit64-2026-12-17 certified:
	// at 512 and 256 the same spec failed on card memory.
	wantEnv := map[string]string{
		"LLAMA_ARG_SPEC_DRAFT_CACHE_TYPE_K": "q8_0",
		"LLAMA_ARG_SPEC_DRAFT_CACHE_TYPE_V": "q8_0",
		"LLAMA_ARG_SPEC_DRAFT_P_MIN":        "0",
		"LLAMA_ARG_SPEC_DRAFT_N_UBATCH":     "64",
	}
	for _, e := range container.Env {
		switch e.Name {
		case "LLAMA_ARG_KV_UNIFIED":
			t.Fatalf("LLAMA_ARG_KV_UNIFIED = %q: the one-slot spec has no pool to share", e.Value)
		case "LLAMA_ARG_REASONING_EFFORT":
			t.Fatalf("LLAMA_ARG_REASONING_EFFORT = %q: a server-wide effort breaks enable_thinking=false requests", e.Value)
		}
		if want, ok := wantEnv[e.Name]; ok {
			if e.Value != want {
				t.Fatalf("%s = %q, want %q", e.Name, e.Value, want)
			}
			delete(wantEnv, e.Name)
		}
	}
	if len(wantEnv) != 0 {
		t.Fatalf("rendered container env misses %v", wantEnv)
	}
	gpus := container.Resources.Limits[corev1.ResourceName("amd.com/gpu")]
	if gpus.Value() != 1 {
		t.Fatalf("container claims %s amd.com/gpu, want 1", gpus.String())
	}
}

// The Qwen4 workhorse passes the controller's two admission checks that a spec
// edit can break, against the GPUProfile in this repository: the llama.cpp
// draft-mtp certificate for its image digest (else the Model goes Failed), and
// the VRAM estimate ceiling of 95 % of the profile's vramMB for one card (also
// Failed). cblevins-5930k resolves to the same gfx1100 profile as the XTX.
func TestPlacementLayout5930kQwen4WorkhorseIsAdmitted(t *testing.T) {
	model := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", layoutWorkhorse+".yaml"))
	profile := loadGfx1100GPUProfile(t)
	arch := gpuArchFromNodeSelector(model.Spec.NodeSelector)
	if arch != profile.Spec.Architecture {
		t.Fatalf("nodeSelector resolves to %q, want the %q GPUProfile", arch, profile.Spec.Architecture)
	}
	if err := validateLlamaCppFeatureCertificates(model, profile, arch, model.Spec.Image); err != nil {
		t.Fatalf("certificate check: %v", err)
	}
	if model.Spec.GPU.VRAMEstimateMB == nil {
		t.Fatalf("gpu.vramEstimateMB is unset")
	}
	if est, ceiling := *model.Spec.GPU.VRAMEstimateMB, profile.Spec.VRAMMB*95/100; est > ceiling {
		t.Fatalf("gpu.vramEstimateMB %d is above the controller's ceiling %d (95 %% of vramMB %d)", est, ceiling, profile.Spec.VRAMMB)
	}
}

// workhorseRouteNames are the names the 5930k workhorse answers besides its
// served name: its serviceLabels, which the controller also advertises to
// LiteLLM as aliases (controllers/model_litellm.go litellmAliases).
var workhorseRouteNames = []string{"workhorse", "loom-workhorse", "reasoning"}

// C0 of row gfx1100-5930k-workhorse-qwen4-2026-12-15 moved every workhorse
// route to the Qwen4 lane. It replaces the staging MR's test that the
// candidate claimed none of them. The parked Qwen3.8-27B lane must claim no
// label, alias or route-priority at all: the LiteLLM manager gives an alias to
// the first Deployment in name order that claims it, whatever its replicas,
// and qwen38-27b-autoround-workhorse sorts before qwen4-35b-a3b-workhorse, so
// a kept alias would hold its callers on a parked lane.
func TestPlacementLayout5930kQwen4WorkhorseTakesTheWorkhorseRoutes(t *testing.T) {
	lanes := loadLayoutGroup(t, layoutWorkhorse, layout5930kParkedWorkhorse)
	wh, parked := lanes[layoutWorkhorse], lanes[layout5930kParkedWorkhorse]

	labels := map[string]bool{}
	for _, l := range wh.Spec.ServiceLabels {
		labels[l] = true
	}
	if !litellmEnabled(wh) {
		t.Fatalf("%s must advertise to LiteLLM", layoutWorkhorse)
	}
	aliases := map[string]bool{}
	for _, a := range litellmAliases(wh, litellmServedModel(wh)) {
		aliases[a] = true
	}
	for _, name := range workhorseRouteNames {
		if !labels[name] {
			t.Errorf("%s does not claim serviceLabel %q", layoutWorkhorse, name)
		}
		if !aliases[name] {
			t.Errorf("%s does not advertise LiteLLM alias %q", layoutWorkhorse, name)
		}
	}
	if got := modelRoutePriorityForTest(wh); got != 100 {
		t.Errorf("%s route-priority = %d, want 100 (the incumbent's)", layoutWorkhorse, got)
	}

	if len(parked.Spec.ServiceLabels) != 0 {
		t.Errorf("%s still claims serviceLabels %v", layout5930kParkedWorkhorse, parked.Spec.ServiceLabels)
	}
	if litellmEnabled(parked) {
		if got := litellmAliases(parked, litellmServedModel(parked)); len(got) != 0 {
			t.Errorf("%s still advertises LiteLLM aliases %v", layout5930kParkedWorkhorse, got)
		}
	}
	for _, key := range []string{constants.AnnotationRoutePriority, "flexinfer.ai/context-overflow-to", "flexinfer.ai/overflow-to"} {
		if v, ok := parked.Annotations[key]; ok {
			t.Errorf("%s keeps %s %q while parked", layout5930kParkedWorkhorse, key, v)
		}
	}
}

// No LiteLLM alias is advertised by two Deployments on the 5930k, and every
// workhorse name, wherever else it is claimed (the XTX tenant claims the
// labels as failover), goes to the Qwen4 workhorse under the LiteLLM
// manager's first-in-name-order rule.
func TestPlacementLayoutWorkhorseAliasesResolveToTheQwen4Workhorse(t *testing.T) {
	claims := map[string][]string{}
	for name, m := range loadLayoutGroup(t, layout5930kMembers...) {
		if !litellmEnabled(m) {
			continue
		}
		for _, a := range litellmAliases(m, litellmServedModel(m)) {
			claims[a] = append(claims[a], name)
		}
	}
	for alias, owners := range claims {
		if len(owners) > 1 {
			t.Errorf("LiteLLM alias %q is advertised by %v on the 5930k", alias, owners)
		}
	}

	all := append(append(append(append([]string{}, layout5930kMembers...), layoutWarmLane, layout128KLane, "qwen35-9b-ablit-rp"), layoutXTXCreative...), layoutXTXParked...)
	lanes := loadLayoutGroup(t, all...)
	for _, alias := range workhorseRouteNames {
		var owners []string
		for name, m := range lanes {
			if !litellmEnabled(m) {
				continue
			}
			for _, a := range litellmAliases(m, litellmServedModel(m)) {
				if a == alias {
					owners = append(owners, name)
				}
			}
		}
		sort.Strings(owners)
		if len(owners) == 0 || owners[0] != layoutWorkhorse {
			t.Errorf("LiteLLM alias %q: claimants in name order %v, want %s first", alias, owners, layoutWorkhorse)
		}
	}
}

// The lane's draft-mtp opt-in is admitted only because the shipped gfx1100
// GPUProfile certifies draft-mtp-draft2-min0 for exactly this image (row
// xtx-qwen4-mtp-fit64-2026-12-17). A digest bump without a new certificate
// would put the tenant in phase Failed.
func TestPlacementLayoutXTXQwen4LaneIsCertifiedForMTP(t *testing.T) {
	model := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", "qwen4-35b-a3b-xtx.yaml"))
	profiles := &GPUProfileReconciler{}
	profiles.Prime(loadGfx1100GPUProfile(t))
	r := gpuTestReconciler(func(r *ModelReconciler) { r.GPUProfiles = profiles })
	if err := r.validateBackendGPUCompatibility(model, &fakeGPUBackend{name: backend.NameLlamaCpp}, backend.GPUVendorAMD, "gfx1100"); err != nil {
		t.Fatalf("the shipped gfx1100 GPUProfile does not admit the lane's MTP spec: %v", err)
	}
}

func modelConfigMapForTest(t *testing.T, model *aiv1alpha2.Model) map[string]any {
	t.Helper()
	cfg := map[string]any{}
	if model.Spec.Config == nil || len(model.Spec.Config.Raw) == 0 {
		return cfg
	}
	if err := json.Unmarshal(model.Spec.Config.Raw, &cfg); err != nil {
		t.Fatalf("decode spec.config: %v", err)
	}
	return cfg
}

func TestPlacementLayoutWorkhorseLabelsFailOverAcrossCards(t *testing.T) {
	lanes := loadLayoutGroup(t, layoutWorkhorse, layoutWarmLane)
	shared := map[string]bool{}
	for _, l := range lanes[layoutWorkhorse].Spec.ServiceLabels {
		shared[l] = true
	}
	for _, want := range []string{"workhorse", "loom-workhorse", "reasoning"} {
		if !shared[want] {
			t.Fatalf("%s lost serviceLabel %q", layoutWorkhorse, want)
		}
		found := false
		for _, l := range lanes[layoutWarmLane].Spec.ServiceLabels {
			found = found || l == want
		}
		if !found {
			t.Errorf("%s must also claim %q so the proxy can fail the label over", layoutWarmLane, want)
		}
	}
	// `qwen38-27b` names the Qwen3.8-27B model, which neither Qwen4 lane is
	// (the 2026-12-15 tenant swap, then C0 of the 5930k swap): nothing claims
	// it, and a request for it is not found.
	for _, lane := range []string{layoutWorkhorse, layoutWarmLane} {
		for _, l := range lanes[lane].Spec.ServiceLabels {
			if l == "qwen38-27b" {
				t.Errorf("%s must not claim %q: it serves another model", lane, l)
			}
		}
	}
	// The tenant's explicit aliases do not include the workhorse names. Its
	// failover labels are still advertised to LiteLLM, where the 5930k lane
	// wins them by name (TestPlacementLayoutWorkhorseAliasesResolveToTheQwen4Workhorse).
	for _, a := range lanes[layoutWarmLane].Spec.LiteLLM.Aliases {
		if shared[a] {
			t.Errorf("%s must not take litellm alias %q (alias claims are first-wins)", layoutWarmLane, a)
		}
	}
	whPrio := modelRoutePriorityForTest(lanes[layoutWorkhorse])
	warmPrio := modelRoutePriorityForTest(lanes[layoutWarmLane])
	if whPrio <= warmPrio {
		t.Fatalf("route-priority: %s=%d must exceed %s=%d so the 5930k lane is preferred while Ready",
			layoutWorkhorse, whPrio, layoutWarmLane, warmPrio)
	}
}

func modelRoutePriorityForTest(m *aiv1alpha2.Model) int {
	raw := m.Annotations[constants.AnnotationRoutePriority]
	if raw == "" {
		return 0
	}
	var v int
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return 0
	}
	return v
}

// Since C0 the 5930k workhorse holds the same window as the XTX tenant
// (131,072, one slot each), so neither 5930k lane sets
// flexinfer.ai/context-overflow-to: a replay to an equal window gets the same
// prompt-length 400. Before C0 the Qwen3.8-27B workhorse (65,536) replayed
// longer prompts to the tenant; this test replaces the one that pinned that.
func TestPlacementLayoutWorkhorseNeedsNoContextOverflow(t *testing.T) {
	lanes := loadLayoutGroup(t, layoutWorkhorse, layout5930kParkedWorkhorse, layoutWarmLane)
	for _, name := range []string{layoutWorkhorse, layout5930kParkedWorkhorse} {
		if v, ok := lanes[name].Annotations["flexinfer.ai/context-overflow-to"]; ok {
			t.Errorf("%s sets context-overflow-to %q", name, v)
		}
	}
	from, to := layoutWindow(lanes[layoutWorkhorse]), layoutWindow(lanes[layoutWarmLane])
	if from == 0 || from != to {
		t.Fatalf("windows: %s %d, %s %d; the unified spec holds the same window on both cards", layoutWorkhorse, from, layoutWarmLane, to)
	}
}

// layoutWindow is a lane's configured context window: vLLM maxModelLen or
// llama.cpp contextSize.
func layoutWindow(m *aiv1alpha2.Model) int {
	cfg := m.Spec.GetConfigMap()
	for _, k := range []string{"maxModelLen", "contextSize"} {
		if v, ok := cfg[k].(float64); ok {
			return int(v)
		}
	}
	return 0
}

// The 5930k workhorse has one slot, so it spills a second request at once to
// the XTX tenant (flexinfer.ai/overflow-to, internal/proxy/overflow_route.go).
// The proxy moves a request only when the source declares seats and the
// target can take it: Ready, serving the path, a window at least the
// source's, and a free seat (class_route.go detourStayReason). The target
// here is the warm-pinned tenant on the other card, never a lane that shares
// the workhorse's card, and it sets no overflow of its own (a request moves
// at most once). Depends on prerequisite (5) of row
// gfx1100-5930k-workhorse-qwen4-2026-12-15.
func TestPlacementLayoutWorkhorseOverflowsToTheTenant(t *testing.T) {
	lanes := loadLayoutGroup(t, layoutWorkhorse, layoutWarmLane)
	wh, tenant := lanes[layoutWorkhorse], lanes[layoutWarmLane]
	if got := wh.Annotations["flexinfer.ai/overflow-to"]; got != layoutWarmLane {
		t.Fatalf("%s overflow-to = %q, want the tenant %q", layoutWorkhorse, got, layoutWarmLane)
	}
	seats := func(m *aiv1alpha2.Model) int {
		for _, k := range []string{"maxNumSeqs", "parallel"} {
			if n := m.Spec.ConfigInt(k, 0); n > 0 {
				return n
			}
		}
		return 0
	}
	if seats(wh) != 1 {
		t.Fatalf("%s declares %d seats; a lane with no seats never overflows, and the spec is one slot", layoutWorkhorse, seats(wh))
	}
	if seats(tenant) < 1 {
		t.Fatalf("overflow target %s declares no seat", layoutWarmLane)
	}
	if !isWarmPinnedSharedModel(tenant) {
		t.Fatalf("overflow target %s is not warm-pinned (minReplicas >= 1)", layoutWarmLane)
	}
	if tenant.Spec.GPU.Shared == wh.Spec.GPU.Shared {
		t.Fatalf("overflow target %s shares the workhorse's card (%s)", layoutWarmLane, wh.Spec.GPU.Shared)
	}
	from := modelmeta.ResolveTokenLimits(&wh.Spec).ContextWindow
	to := modelmeta.ResolveTokenLimits(&tenant.Spec).ContextWindow
	if from == 0 || to < from {
		t.Fatalf("overflow window %d -> %d: the target must hold the source's window", from, to)
	}
	if paths := tenant.Annotations[constants.AnnotationServePaths]; paths != "" && !strings.Contains(paths, "/v1/chat/completions") {
		t.Fatalf("overflow target %s does not serve chat completions (serve-paths %q)", layoutWarmLane, paths)
	}
	if v := tenant.Annotations["flexinfer.ai/overflow-to"]; v != "" {
		t.Fatalf("overflow target %s overflows again to %q", layoutWarmLane, v)
	}
}

// TestPlacementLayoutDoesNotRestartTheWarmLanes proves the layout edits to the
// two Ready 27B lanes (priority, minReplicas, warmPolicy, serviceLabels,
// route-priority) leave their pod templates byte-identical, so applying the
// layout does not restart either lane. For the Qwen3.8-27B workhorse the
// "before" is the state C0 of the Qwen4 swap changes (900, primary,
// minReplicas 1, four labels and aliases, route-priority and a
// context-overflow target): C0 must not roll its pod while it still serves,
// and a revert of C0 boots the same pod (the 2026-10-30 layout edit to this
// lane, from 500 / ondemand / minReplicas 0, was the same kind of change).
func TestPlacementLayoutDoesNotRestartTheWarmLanes(t *testing.T) {
	cases := map[string]struct {
		priority    int32
		minReplicas int32
		warmPolicy  string
		labels      []string
		annotations map[string]string
	}{
		layout5930kParkedWorkhorse: {900, 1, "primary", []string{"qwen38-27b", "workhorse", "loom-workhorse", "reasoning"},
			map[string]string{constants.AnnotationRoutePriority: "100", "flexinfer.ai/context-overflow-to": layoutWarmLane}},
		layout128KLane: {470, 1, "primary", []string{"mills-warm", "mills-council", "xtx-warm"}, nil},
	}
	for name, before := range cases {
		t.Run(name, func(t *testing.T) {
			after := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", name+".yaml"))
			prior := after.DeepCopy()
			prior.Spec.GPU.Priority = &before.priority
			prior.Spec.Serverless.MinReplicas = &before.minReplicas
			prior.Spec.ServiceLabels = before.labels
			if prior.Spec.LiteLLM != nil {
				prior.Spec.LiteLLM.Aliases = before.labels
			}
			delete(prior.Annotations, constants.AnnotationRoutePriority)
			for k, v := range before.annotations {
				prior.Annotations[k] = v
			}
			cfg := map[string]any{}
			for k, v := range after.Spec.GetConfigMap() {
				cfg[k] = v
			}
			cfg["warmPolicy"] = before.warmPolicy
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatalf("encode config: %v", err)
			}
			prior.Spec.Config = &apiextensionsv1.JSON{Raw: raw}

			got := renderDedicatedFlagDeployment(t, after)
			want := renderDedicatedFlagDeployment(t, prior)
			if !equality.Semantic.DeepEqual(got.Spec.Template, want.Spec.Template) {
				t.Fatalf("layout edit changed the pod template of %s:\nafter:  %s\nbefore: %s",
					name, dedicatedFlagJSON(t, got.Spec.Template), dedicatedFlagJSON(t, want.Spec.Template))
			}
		})
	}
}

// TestPlacementLayoutXTXRuntimeLanesLoadInPod: a lane moved onto the runtime
// path is one the controller and the proxy will load into the 7900xtx runtime
// pod, keeps its kernels in the shared compile cache that pod mounts, and
// carries every launch setting in the load payload (no wrapper to drop).
func TestPlacementLayoutXTXRuntimeLanesLoadInPod(t *testing.T) {
	gpuProfile := loadGfx1100GPUProfile(t)
	var xtxRuntime *runtimePinProfile
	values := loadRuntimePinValues(t)
	for i, p := range values.Runtime.Profiles {
		if p.GPUArch == "gfx1100" && !p.Parked && p.NodeSelector["kubernetes.io/hostname"] == "cblevins-7900xtx" {
			xtxRuntime = &values.Runtime.Profiles[i]
		}
	}
	if xtxRuntime == nil {
		t.Fatalf("no unparked gfx1100 runtime profile on cblevins-7900xtx")
	}
	if len(layoutXTXRuntimeLanes) > 0 && !xtxRuntime.SharedCompileCache {
		t.Fatalf("runtime profile %s hosts in-pod lanes but does not mount the shared compile cache", xtxRuntime.Name)
	}

	for _, name := range layoutXTXRuntimeLanes {
		t.Run(name, func(t *testing.T) {
			model := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", name+".yaml"))
			staged := model.DeepCopy()
			staged.Status.Cache = &aiv1alpha2.CacheStatus{Ready: true}
			if ok, reason := pkgrt.DirectRuntimeLoadEligibility(staged, model.Spec.Backend, &gpuProfile.Spec); !ok {
				t.Fatalf("not runtime-eligible: %s", reason)
			}
			if got := model.Spec.NodeSelector["kubernetes.io/hostname"]; got != "cblevins-7900xtx" {
				t.Fatalf("nodeSelector hostname = %q, want cblevins-7900xtx", got)
			}
			// The runtime pod mounts only the default compile-cache base and the
			// image-scoped directory; a per-Model hostPath does not exist there.
			cc := model.Spec.Cache.CompilationCache
			if cc == nil || cc.Scope != aiv1alpha2.CompilationCacheScopeImage {
				t.Fatalf("compilationCache.scope must be Image for an in-pod lane")
			}
			if cc.HostPath != "" && cc.HostPath != pkgrt.DefaultCompilationCacheHostPath {
				t.Fatalf("compilationCache.hostPath %q is not mounted in the runtime pod", cc.HostPath)
			}

			b, ok := backend.Get(model.Spec.Backend)
			if !ok {
				t.Fatalf("backend %q not registered", model.Spec.Backend)
			}
			payload, err := pkgrt.NewLoadPayloadForModel(staged, b, pkgrt.BuildLoadOptions{
				ModelBasePath: pkgrt.RuntimeModelBasePath,
				GPUVendor:     pkgrt.ModelGPUVendor(model),
				GPUProfile:    &gpuProfile.Spec,
			})
			if err != nil {
				t.Fatalf("render load payload: %v", err)
			}
			env := map[string]string{}
			for _, e := range payload.Env {
				env[e.Name] = e.Value
			}
			if env[pkgrt.CompilationCacheScopeEnv] != aiv1alpha2.CompilationCacheScopeImage {
				t.Fatalf("payload env lacks %s=Image", pkgrt.CompilationCacheScopeEnv)
			}
			// An MTP lane needs its head policy in spec.config.env: the payload
			// carries no command, so a wrapper's export would be dropped.
			if spec := model.Spec.ConfigString("speculativeConfig", ""); spec != "" && env["FLEXINFER_QWEN35_MTP_HEAD"] == "" {
				t.Fatalf("speculative lane has no FLEXINFER_QWEN35_MTP_HEAD in spec.config.env")
			}
		})
	}
}

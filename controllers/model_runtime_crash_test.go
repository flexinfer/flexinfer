package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// fakeCrashRuntime is a runtime pod whose backend exits as soon as it is
// launched (exits=true), the way llama-server did on an argument it rejected.
// Like the real runtime it keeps the dead instance listed, Failed and with its
// ingress closed, until it is unloaded.
type fakeCrashRuntime struct {
	mu       sync.Mutex
	name     string
	base     time.Time
	exits    bool
	loaded   bool
	exited   bool // the listed instance is a dead one
	launches int
	unloads  int
	reloads  int
}

func (f *fakeCrashRuntime) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/health"):
		if !f.loaded {
			http.NotFound(w, r)
			return
		}
		status := RuntimeModelStatus{
			Name: f.name, State: "Ready", Port: 8000,
			PID: 100 + f.launches, LoadedAt: f.base.Add(time.Duration(f.launches) * time.Second),
		}
		if f.exited {
			status.State, status.Error, status.Draining = "Failed", "exit status 1", true
		}
		_ = json.NewEncoder(w).Encode(status)
	case r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"multiModel": true})
	case r.Method == http.MethodPost:
		var p pkgrt.LoadPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		if p.Reload {
			f.reloads++
		}
		f.loaded = true
		f.exited = f.exits
		f.launches++
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodDelete:
		f.loaded = false
		f.unloads++
		w.WriteHeader(http.StatusOK)
	}
}

func (f *fakeCrashRuntime) counts() (launches, unloads, reloads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launches, f.unloads, f.reloads
}

func crashTestModel() *aiv1alpha2.Model {
	return &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "orpheus-lane", Namespace: "flexinfer-system", UID: "model-uid-1", Generation: 1},
		Spec:       aiv1alpha2.ModelSpec{Backend: "llamacpp", Source: "HF://org/model"},
		Status: aiv1alpha2.ModelStatus{
			Phase: aiv1alpha2.ModelPhaseLoading,
			Conditions: []metav1.Condition{{
				Type: aiv1alpha2.ConditionModelReady, Status: metav1.ConditionFalse, Reason: "RuntimeLoading",
				Message: "Model is loading via runtime", ObservedGeneration: 1, LastTransitionTime: metav1.Now(),
			}},
		},
	}
}

// newCrashingLane returns a lane whose first launch has already exited.
func newCrashingLane(t *testing.T) (*runtimeHarness, *fakeCrashRuntime, *aiv1alpha2.Model) {
	t.Helper()
	model := crashTestModel()
	fake := &fakeCrashRuntime{name: model.Name, base: time.Now().Add(-time.Minute), exits: true, loaded: true, exited: true, launches: 1}
	return newRuntimeHarness(t, fake.handle, model), fake, model
}

// reconcileUntilFailed runs demand-on passes until the Model is Failed.
func reconcileUntilFailed(t *testing.T, h *runtimeHarness, model *aiv1alpha2.Model) *aiv1alpha2.Model {
	t.Helper()
	current := model
	for pass := 0; pass < 40; pass++ {
		current, _ = h.reconcile(t, current)
		if current.Status.Phase == aiv1alpha2.ModelPhaseFailed {
			return current
		}
	}
	t.Fatalf("model never failed: phase %s after 40 passes", current.Status.Phase)
	return nil
}

func (h *runtimeHarness) reconcileIdle(t *testing.T, model *aiv1alpha2.Model) *aiv1alpha2.Model {
	t.Helper()
	b, ok := backend.Get(model.Spec.Backend)
	require.True(t, ok)
	_, err := h.r.reconcileViaRuntime(context.Background(), model, b, backend.GPUVendorAMD, "gfx1100", h.endpoint, 0, true, time.Minute)
	require.NoError(t, err)
	current := &aiv1alpha2.Model{}
	require.NoError(t, h.cl.Get(context.Background(), client.ObjectKeyFromObject(model), current))
	return current
}

// Regression for 2026-12-13: llama-server rejected `--device 0` in the XTX
// runtime pod and exited at once. The runtime reported the dead instance as
// Failed and draining, the drain branch unloaded and reloaded it on every
// pass, and the lane was launched 60 times in five minutes without ever
// leaving Loading or giving the card back.
func TestReconcileViaRuntime_ExitingBackendRestartsThenFails(t *testing.T) {
	h, fake, model := newCrashingLane(t)

	// First exit: unloaded for another try, and the status says why.
	current, result := h.reconcile(t, model)
	require.Equal(t, requeueShort, result.RequeueAfter)
	require.Equal(t, aiv1alpha2.ModelPhasePending, current.Status.Phase)
	ready := modelCondition(current.Status.Conditions, aiv1alpha2.ConditionModelReady)
	require.Equal(t, ReasonRuntimeCrashed, ready.Reason)
	require.Contains(t, ready.Message, "exit status 1")
	require.Contains(t, ready.Message, "exit 1 of 5")

	failed := reconcileUntilFailed(t, h, current)
	launches, unloads, reloads := fake.counts()
	require.Equal(t, runtimeCrashLimit, launches, "the first launch plus four restarts")
	require.Equal(t, runtimeCrashLimit-1, unloads, "the last dead instance is left listed")
	require.Zero(t, reloads)
	ready = modelCondition(failed.Status.Conditions, aiv1alpha2.ConditionModelReady)
	require.Equal(t, ReasonRuntimeCrashLoop, ready.Reason)
	require.Contains(t, ready.Message, "exited 5 times in a row")
	require.Contains(t, ready.Message, "exit status 1")
	require.Empty(t, failed.Status.Endpoint)
	require.Equal(t, runtimeCrashLimit-1, countReason(h, ReasonRuntimeCrashed))
	require.Equal(t, 1, countReason(h, ReasonRuntimeCrashLoop))

	// Failed is steady: no launch, no unload, no status write, no event.
	events := len(h.recorder.Events)
	for pass := 0; pass < 3; pass++ {
		again, _ := h.reconcile(t, failed)
		require.Equal(t, failed.ResourceVersion, again.ResourceVersion)
	}
	launchesAfter, unloadsAfter, _ := fake.counts()
	require.Equal(t, launches, launchesAfter)
	require.Equal(t, unloads, unloadsAfter)
	require.Len(t, h.recorder.Events, events)
}

// A shared-group election drops a Failed member and its replicas go to zero on
// the next pass. Reporting Idle there would make the lane electable again, and
// under live demand it would take the card back just to crash.
func TestReconcileViaRuntime_CrashLoopStaysFailedAtZeroReplicas(t *testing.T) {
	h, fake, model := newCrashingLane(t)
	failed := reconcileUntilFailed(t, h, model)

	idle := h.reconcileIdle(t, failed)
	require.Equal(t, aiv1alpha2.ModelPhaseFailed, idle.Status.Phase)
	ready := modelCondition(idle.Status.Conditions, aiv1alpha2.ConditionModelReady)
	require.Equal(t, ReasonRuntimeCrashLoop, ready.Reason)
	require.Contains(t, ready.Message, "exited 5 times in a row")
	_, unloads, _ := fake.counts()
	require.Equal(t, runtimeCrashLimit, unloads, "the dead instance is unloaded")

	again := h.reconcileIdle(t, idle)
	require.Equal(t, idle.ResourceVersion, again.ResourceVersion)

	// Demand returning buys one launch, not five.
	current := again
	for pass := 0; pass < 3; pass++ {
		current, _ = h.reconcile(t, current)
	}
	launches, _, _ := fake.counts()
	require.Equal(t, runtimeCrashLimit+1, launches)
	require.Equal(t, aiv1alpha2.ModelPhaseFailed, current.Status.Phase)
	require.Contains(t, modelCondition(current.Status.Conditions, aiv1alpha2.ConditionModelReady).Message, "exited 6 times in a row")
}

// A failed lane whose one retry serves is healthy again: the old verdict must
// not come back as Failed the next time it idles out.
func TestReconcileViaRuntime_ServingAgainClearsCrashLoop(t *testing.T) {
	h, fake, model := newCrashingLane(t)
	failed := h.reconcileIdle(t, reconcileUntilFailed(t, h, model))
	require.Equal(t, aiv1alpha2.ModelPhaseFailed, failed.Status.Phase)

	fake.mu.Lock()
	fake.exits = false
	fake.mu.Unlock()
	current := failed
	for pass := 0; pass < 3 && current.Status.Phase != aiv1alpha2.ModelPhaseReady; pass++ {
		current, _ = h.reconcile(t, current)
	}
	require.Equal(t, aiv1alpha2.ModelPhaseReady, current.Status.Phase)

	idle := h.reconcileIdle(t, current)
	require.Equal(t, aiv1alpha2.ModelPhaseIdle, idle.Status.Phase)
}

func TestReconcileViaRuntime_SpecEditClearsCrashLoop(t *testing.T) {
	h, fake, model := newCrashingLane(t)
	failed := reconcileUntilFailed(t, h, model)

	// The fix lands as a spec edit and the backend now starts.
	failed.Generation = 2
	fake.mu.Lock()
	fake.exits = false
	fake.mu.Unlock()

	current, _ := h.reconcile(t, failed)
	require.Equal(t, aiv1alpha2.ModelPhasePending, current.Status.Phase, "the dead instance is unloaded for a fresh launch")
	current.Generation = 2
	current, _ = h.reconcile(t, current)
	require.Equal(t, aiv1alpha2.ModelPhaseLoading, current.Status.Phase)
	current.Generation = 2
	current, _ = h.reconcile(t, current)
	require.Equal(t, aiv1alpha2.ModelPhaseReady, current.Status.Phase)
	launches, _, _ := fake.counts()
	require.Equal(t, runtimeCrashLimit+1, launches)
}

func TestReconcileViaRuntime_SpecEditClearsCrashLoopAtZeroReplicas(t *testing.T) {
	h, _, model := newCrashingLane(t)
	failed := h.reconcileIdle(t, reconcileUntilFailed(t, h, model))
	require.Equal(t, aiv1alpha2.ModelPhaseFailed, failed.Status.Phase)

	failed.Generation = 2
	idle := h.reconcileIdle(t, failed)
	require.Equal(t, aiv1alpha2.ModelPhaseIdle, idle.Status.Phase)
}

func TestReconcileViaRuntime_ActivationRequestRetriesCrashLoop(t *testing.T) {
	h, fake, model := newCrashingLane(t)
	failed := reconcileUntilFailed(t, h, model)
	_, unloads, _ := fake.counts()

	requested := metav1.NewTime(time.Now().Add(time.Minute))
	failed.Status.ActivationRequestedAt = &requested
	current, _ := h.reconcile(t, failed)
	require.Equal(t, aiv1alpha2.ModelPhasePending, current.Status.Phase)
	require.Equal(t, ReasonRuntimeCrashed, modelCondition(current.Status.Conditions, aiv1alpha2.ConditionModelReady).Reason)
	_, unloadsAfter, _ := fake.counts()
	require.Equal(t, unloads+1, unloadsAfter)
}

// A reload in flight also drains. A backend that exits during one must take
// the bounded restart path, not be sent reload after reload.
func TestReconcileViaRuntime_ExitDuringReloadIsNotReloaded(t *testing.T) {
	h, fake, model := newCrashingLane(t)
	model.Status.Conditions[0].Reason = ReasonRuntimeReloading
	require.NoError(t, h.cl.Status().Update(context.Background(), model))

	failed := reconcileUntilFailed(t, h, model)
	_, _, reloads := fake.counts()
	require.Zero(t, reloads)
	require.Equal(t, ReasonRuntimeCrashLoop, modelCondition(failed.Status.Conditions, aiv1alpha2.ConditionModelReady).Reason)
}

func TestRuntimeBackendExited(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status *RuntimeModelStatus
		want   bool
	}{
		{"not loaded", nil, false},
		{"exited backend", &RuntimeModelStatus{State: "Failed", Draining: true}, true},
		{"stalled engine or startup timeout, process still up", &RuntimeModelStatus{State: "Failed"}, false},
		{"serving lane draining for an unload", &RuntimeModelStatus{State: "Ready", Draining: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, runtimeBackendExited(tc.status))
		})
	}
}

func TestObserveRuntimeCrash(t *testing.T) {
	now := time.Now()
	endpoint := &RuntimeEndpoint{PodName: "flexinfer-runtime-gfx1100-a"}
	exit := func(n int) *RuntimeModelStatus {
		return &RuntimeModelStatus{State: "Failed", Draining: true, Error: "exit status 1", PID: 100 + n, LoadedAt: now.Add(time.Duration(n) * time.Second)}
	}
	servedFor := func(d time.Duration) *aiv1alpha2.Model {
		m := crashTestModel()
		m.Status.Phase = aiv1alpha2.ModelPhaseReady
		m.Status.Conditions[0] = metav1.Condition{
			Type: aiv1alpha2.ConditionModelReady, Status: metav1.ConditionTrue, Reason: "RuntimeReady",
			LastTransitionTime: metav1.NewTime(now.Add(-d)),
		}
		return m
	}

	t.Run("an exited instance is counted once", func(t *testing.T) {
		r, model := &ModelReconciler{}, crashTestModel()
		record, counted := r.observeRuntimeCrash(model, endpoint, exit(1), now)
		require.True(t, counted)
		require.Equal(t, 1, record.count)
		record, counted = r.observeRuntimeCrash(model, endpoint, exit(1), now)
		require.False(t, counted)
		require.Equal(t, 1, record.count)
	})

	t.Run("the limit is reached on consecutive exits", func(t *testing.T) {
		r, model := &ModelReconciler{}, crashTestModel()
		var record runtimeCrashRecord
		for n := 1; n <= runtimeCrashLimit; n++ {
			require.False(t, record.looped())
			record, _ = r.observeRuntimeCrash(model, endpoint, exit(n), now)
		}
		require.True(t, record.looped())
		require.Equal(t, now, record.loopedAt)
		message, looped := r.runtimeCrashLoop(model, endpoint)
		require.True(t, looped)
		require.Contains(t, message, "exit status 1")
	})

	t.Run("an exit after serving for the stable window starts a new count", func(t *testing.T) {
		r := &ModelReconciler{}
		for n := 1; n < runtimeCrashLimit; n++ {
			r.observeRuntimeCrash(crashTestModel(), endpoint, exit(n), now)
		}
		record, _ := r.observeRuntimeCrash(servedFor(runtimeCrashStableUptime), endpoint, exit(runtimeCrashLimit), now)
		require.Equal(t, 1, record.count)
		require.False(t, record.looped())
	})

	t.Run("an exit soon after Ready continues the count", func(t *testing.T) {
		r := &ModelReconciler{}
		for n := 1; n < runtimeCrashLimit; n++ {
			r.observeRuntimeCrash(crashTestModel(), endpoint, exit(n), now)
		}
		record, _ := r.observeRuntimeCrash(servedFor(time.Minute), endpoint, exit(runtimeCrashLimit), now)
		require.True(t, record.looped())
	})

	t.Run("exits further apart than the window are not a loop, but a spent count does not expire", func(t *testing.T) {
		r, model := &ModelReconciler{}, crashTestModel()
		for n := 1; n < runtimeCrashLimit; n++ {
			r.observeRuntimeCrash(model, endpoint, exit(n), now)
		}
		later := now.Add(runtimeCrashWindow + time.Minute)
		record, _ := r.observeRuntimeCrash(model, endpoint, exit(runtimeCrashLimit), later)
		require.Equal(t, 1, record.count)

		for n := 1; n < runtimeCrashLimit; n++ {
			record, _ = r.observeRuntimeCrash(model, endpoint, exit(10+n), later)
		}
		require.True(t, record.looped())
		muchLater := later.Add(24 * time.Hour)
		_, looped := r.runtimeCrashLoop(model, endpoint)
		require.True(t, looped)
		record, _ = r.observeRuntimeCrash(model, endpoint, exit(99), muchLater)
		require.Equal(t, runtimeCrashLimit+1, record.count)
	})

	t.Run("a replaced runtime pod, a spec edit and a recreated Model start over", func(t *testing.T) {
		for name, change := range map[string]func(*aiv1alpha2.Model, *RuntimeEndpoint){
			"runtime pod": func(_ *aiv1alpha2.Model, e *RuntimeEndpoint) { e.PodName = "flexinfer-runtime-gfx1100-b" },
			"spec edit":   func(m *aiv1alpha2.Model, _ *RuntimeEndpoint) { m.Generation++ },
			"recreated":   func(m *aiv1alpha2.Model, _ *RuntimeEndpoint) { m.UID = "model-uid-2" },
		} {
			r, model, ep := &ModelReconciler{}, crashTestModel(), *endpoint
			for n := 1; n <= runtimeCrashLimit; n++ {
				r.observeRuntimeCrash(model, &ep, exit(n), now)
			}
			change(model, &ep)
			_, looped := r.runtimeCrashLoop(model, &ep)
			require.False(t, looped, name)
			record, counted := r.observeRuntimeCrash(model, &ep, exit(runtimeCrashLimit+1), now)
			require.True(t, counted, name)
			require.Equal(t, 1, record.count, name)
		}
	})

	t.Run("a runtime that reports no instance identity still reaches the limit, then stops counting", func(t *testing.T) {
		r, model := &ModelReconciler{}, crashTestModel()
		anonymous := &RuntimeModelStatus{State: "Failed", Draining: true}
		var record runtimeCrashRecord
		for n := 1; n <= runtimeCrashLimit; n++ {
			var counted bool
			record, counted = r.observeRuntimeCrash(model, endpoint, anonymous, now)
			require.True(t, counted)
		}
		require.True(t, record.looped())
		require.Equal(t, "backend exited", record.lastError)
		record, counted := r.observeRuntimeCrash(model, endpoint, anonymous, now)
		require.False(t, counted)
		require.Equal(t, runtimeCrashLimit, record.count)
	})
}

// The 2026-12-13 arrangement on 7900xtx-textgen: Orpheus (3300 MB) outranks
// the warm lane (23200 MB) and has live demand, and the two do not fit the
// 24576 MB card together. Orpheus took the card 30 s ago, so the swap cooldown
// is running. A crash-looped Active member is not protected by it: the card
// goes back to the warm lane on the next pass. Any other Active member,
// including one Failed for a reason the controller retries in place, keeps the
// slot through the cooldown as before.
func TestCrashLoopedLaneYieldsSharedCard(t *testing.T) {
	now := time.Now()
	const (
		orpheusName = "orpheus-3b-7900xtx"
		warmName    = "qwen38-27b-xtx-warm-canary"
	)
	inCooldown := &metav1.Time{Time: now.Add(-30 * time.Second)}
	afterCooldown := &metav1.Time{Time: now.Add(-sharedSwapCooldown - time.Second)}
	// lanes builds the pair with Orpheus in orpheusState and the warm lane in
	// the other state; preemptedAt is the warm lane's park by Orpheus.
	lanes := func(orpheusState string, orpheusPhase aiv1alpha2.ModelPhase, orpheusReason string, warmPhase aiv1alpha2.ModelPhase, preemptedAt *metav1.Time) []*aiv1alpha2.Model {
		warmState := "Active"
		if orpheusState == "Active" {
			warmState = "Queued"
		}
		orpheus := makeSharedModel(orpheusName, 320, orpheusPhase, timePtr(now.Add(-10*time.Second)),
			&aiv1alpha2.SharedGroupStatus{State: orpheusState})
		if orpheusReason != "" {
			setModelCondition(orpheus, aiv1alpha2.ConditionModelReady, false, orpheusReason, "backend exited")
		}
		orpheusMB := int64(3300)
		orpheus.Spec.GPU.VRAMEstimateMB = &orpheusMB
		warm := markWarmPinned(makeSharedModel(warmName, 300, warmPhase, nil,
			&aiv1alpha2.SharedGroupStatus{State: warmState, PreemptedBy: orpheus.Name, PreemptedAt: preemptedAt}))
		warmMB := int64(23200)
		warm.Spec.GPU.VRAMEstimateMB = &warmMB
		return []*aiv1alpha2.Model{orpheus, warm}
	}
	elect := func(models []*aiv1alpha2.Model, at time.Time) []string {
		out := []string{}
		for _, m := range chooseSharedGroupLeaders(models, at, true, 24576, false) {
			out = append(out, m.Name)
		}
		return out
	}

	t.Run("crash-looped Active member yields inside the cooldown", func(t *testing.T) {
		got := elect(lanes("Active", aiv1alpha2.ModelPhaseFailed, ReasonRuntimeCrashLoop, aiv1alpha2.ModelPhasePreempted, inCooldown), now)
		require.Equal(t, []string{warmName}, got)
	})

	t.Run("non-failed Active member keeps the slot through the cooldown", func(t *testing.T) {
		got := elect(lanes("Active", aiv1alpha2.ModelPhaseLoading, "RuntimeLoading", aiv1alpha2.ModelPhasePreempted, inCooldown), now)
		require.Equal(t, []string{orpheusName}, got)
		got = elect(lanes("Active", aiv1alpha2.ModelPhaseIdle, "", aiv1alpha2.ModelPhasePreempted, inCooldown), now)
		require.Equal(t, []string{orpheusName}, got)
	})

	t.Run("Active member Failed for a retried reason keeps the cooldown", func(t *testing.T) {
		for _, reason := range []string{"RuntimeLoadFailed", "RuntimeFailed", ""} {
			got := elect(lanes("Active", aiv1alpha2.ModelPhaseFailed, reason, aiv1alpha2.ModelPhasePreempted, inCooldown), now)
			require.Equal(t, []string{orpheusName}, got, "reason %q", reason)
		}
	})

	t.Run("after the cooldown a Failed member yields and Idle takes the card", func(t *testing.T) {
		got := elect(lanes("Active", aiv1alpha2.ModelPhaseFailed, ReasonRuntimeCrashLoop, aiv1alpha2.ModelPhasePreempted, afterCooldown), now)
		require.Equal(t, []string{warmName}, got)
		got = elect(lanes("Active", aiv1alpha2.ModelPhaseFailed, "RuntimeLoadFailed", aiv1alpha2.ModelPhasePreempted, afterCooldown), now)
		require.Equal(t, []string{warmName}, got)
		got = elect(lanes("Active", aiv1alpha2.ModelPhaseIdle, "", aiv1alpha2.ModelPhasePreempted, afterCooldown), now)
		require.Equal(t, []string{orpheusName}, got)
	})

	// The pass after the hand-back: the warm lane is Active and loading, and
	// Orpheus is Queued, still Failed (the zero-replica path keeps it so), with
	// fresh demand and the higher priority. It must not take the card back,
	// inside the cooldown or after it.
	t.Run("crash-looped member is not re-elected", func(t *testing.T) {
		for _, at := range []*metav1.Time{inCooldown, afterCooldown} {
			got := elect(lanes("Queued", aiv1alpha2.ModelPhaseFailed, ReasonRuntimeCrashLoop, aiv1alpha2.ModelPhaseLoading, at), now)
			require.Equal(t, []string{warmName}, got)
		}
	})

	// An activation request newer than the failure clears the count, and the
	// zero-replica path then writes Idle: Orpheus is a candidate again with the
	// request as its demand. The card changed hands inside the cooldown, so the
	// warm lane keeps it until the cooldown ends; then Orpheus gets its try.
	t.Run("activation request lets it try again", func(t *testing.T) {
		retry := func(at *metav1.Time) []*aiv1alpha2.Model {
			models := lanes("Queued", aiv1alpha2.ModelPhaseIdle, aiv1alpha2.ReasonWaitingForActivation, aiv1alpha2.ModelPhaseLoading, at)
			models[0].Status.LastActiveTime = nil
			models[0].Status.ActivationRequestedAt = &metav1.Time{Time: now.Add(-5 * time.Second)}
			return models
		}
		require.Equal(t, []string{warmName}, elect(retry(inCooldown), now))
		require.Equal(t, []string{orpheusName}, elect(retry(afterCooldown), now))
	})
}

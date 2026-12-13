package controllers

import (
	"context"
	stderrors "errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
)

const (
	// runtimeCrashLimit is how many times in a row a backend may exit in its
	// runtime pod before the Model is failed instead of restarted. The first
	// launch counts, so a lane gets runtimeCrashLimit-1 restarts.
	runtimeCrashLimit = 5

	// runtimeCrashStableUptime is how long a backend must have served (Model
	// Ready) for its exit to start a new count rather than continue one. It is
	// measured from Ready, not from process start: a cold start can outlast it
	// and a backend that dies late in every load is still a crash loop.
	runtimeCrashStableUptime = 5 * time.Minute

	// runtimeCrashWindow is how long an exit stays in the count. Exits further
	// apart than this are not a loop, so a lane that failed a few launches last
	// week is not failed by its next single crash. It is longer than the
	// slowest cold start, and a count that reached the limit does not expire.
	runtimeCrashWindow = time.Hour

	// ReasonRuntimeCrashed is the ModelReady reason while the controller
	// restarts a backend that exited in its runtime pod.
	ReasonRuntimeCrashed = "RuntimeCrashed"

	// ReasonRuntimeCrashLoop is the ModelReady reason of a Model failed because
	// its backend exited runtimeCrashLimit times in a row.
	ReasonRuntimeCrashLoop = "RuntimeCrashLoop"
)

// runtimeCrashRecord is the controller's count of consecutive backend exits
// for one Model. It lives in memory: a controller restart forgets it, which
// grants the lane another runtimeCrashLimit attempts.
type runtimeCrashRecord struct {
	// uid, generation and runtimePod scope the count. A recreated Model, a
	// spec edit and a replaced runtime pod (a new image) each start over.
	uid        types.UID
	generation int64
	runtimePod string

	count int
	// lastLoadedAt and lastPID identify the exited instance last counted, so a
	// dead instance still listed by the runtime is counted once.
	lastLoadedAt time.Time
	lastPID      int
	lastError    string
	lastAt       time.Time
	// loopedAt is when the count reached runtimeCrashLimit; zero before.
	loopedAt time.Time
}

func (c runtimeCrashRecord) looped() bool {
	return c.count >= runtimeCrashLimit
}

func (c runtimeCrashRecord) loopMessage() string {
	return fmt.Sprintf("backend exited %d times in a row without serving for %s: %s",
		c.count, runtimeCrashStableUptime, c.lastError)
}

// runtimeBackendExited reports that the runtime's instance of a Model is a
// backend process that exited on its own. The runtime marks it Failed and
// closes its request ingress, and a closed ingress reads as draining; a
// startup timeout, a failed health check and a stalled engine are Failed with
// the process (and the ingress) still up.
func runtimeBackendExited(status *RuntimeModelStatus) bool {
	return status != nil && status.State == "Failed" && status.Draining
}

func runtimeCrashKey(model *aiv1alpha2.Model) types.NamespacedName {
	return types.NamespacedName{Namespace: model.Namespace, Name: model.Name}
}

// runtimeCrashes returns the count that still applies to model on the runtime
// pod at endpoint, dropping one that no longer does.
func (r *ModelReconciler) runtimeCrashes(model *aiv1alpha2.Model, endpoint *RuntimeEndpoint) (runtimeCrashRecord, bool) {
	key := runtimeCrashKey(model)
	value, ok := r.runtimeCrashRecords.Load(key)
	if !ok {
		return runtimeCrashRecord{}, false
	}
	record := value.(runtimeCrashRecord)
	stale := record.uid != model.UID || record.generation != model.Generation ||
		endpoint == nil || record.runtimePod != endpoint.PodName
	// An activation request honored after the verdict is an operator asking
	// for another try.
	if requested := model.Status.ActivationRequestedAt; record.looped() && requested != nil && requested.After(record.loopedAt) {
		stale = true
	}
	if stale {
		r.runtimeCrashRecords.Delete(key)
		return runtimeCrashRecord{}, false
	}
	return record, true
}

// observeRuntimeCrash counts the exited instance in status, once, and returns
// the updated count. counted is false when this instance was counted on an
// earlier pass.
func (r *ModelReconciler) observeRuntimeCrash(model *aiv1alpha2.Model, endpoint *RuntimeEndpoint, status *RuntimeModelStatus, now time.Time) (record runtimeCrashRecord, counted bool) {
	record, ok := r.runtimeCrashes(model, endpoint)
	if !ok {
		record = runtimeCrashRecord{uid: model.UID, generation: model.Generation, runtimePod: endpoint.PodName}
	}
	// A runtime that reports neither field gives no identity. Each exit is
	// then counted as seen (the restart unloads it before the next pass), and
	// only a lane already failed stops counting the instance it left listed.
	identityKnown := !status.LoadedAt.IsZero() || status.PID != 0
	sameInstance := record.count > 0 && record.lastLoadedAt.Equal(status.LoadedAt) && record.lastPID == status.PID
	if sameInstance && (identityKnown || record.looped()) {
		return record, false
	}
	if runtimeModelServedStable(model, now) || (!record.looped() && now.Sub(record.lastAt) > runtimeCrashWindow) {
		record.count = 0
		record.loopedAt = time.Time{}
	}
	record.count++
	record.lastAt = now
	record.lastLoadedAt = status.LoadedAt
	record.lastPID = status.PID
	record.lastError = status.Error
	if record.lastError == "" {
		record.lastError = "backend exited"
	}
	if record.looped() && record.loopedAt.IsZero() {
		record.loopedAt = now
	}
	r.runtimeCrashRecords.Store(runtimeCrashKey(model), record)
	return record, true
}

// runtimeCrashLoop returns the failure message of a Model whose backend has
// used up its restarts on this runtime pod and spec generation.
func (r *ModelReconciler) runtimeCrashLoop(model *aiv1alpha2.Model, endpoint *RuntimeEndpoint) (string, bool) {
	record, ok := r.runtimeCrashes(model, endpoint)
	if !ok || !record.looped() {
		return "", false
	}
	return record.loopMessage(), true
}

// clearRuntimeCrashLoop drops a spent count once the lane serves again, so its
// next scale to zero reads as Idle rather than as the old failure. A count
// below the limit is kept: an exit soon after Ready continues it.
func (r *ModelReconciler) clearRuntimeCrashLoop(model *aiv1alpha2.Model) {
	key := runtimeCrashKey(model)
	if value, ok := r.runtimeCrashRecords.Load(key); ok && value.(runtimeCrashRecord).looped() {
		r.runtimeCrashRecords.Delete(key)
	}
}

// runtimeModelServedStable reports whether the Model, as last recorded, had
// been Ready for runtimeCrashStableUptime. The time between the exit and this
// pass is included, so it errs toward restarting.
func runtimeModelServedStable(model *aiv1alpha2.Model, now time.Time) bool {
	if model.Status.Phase != aiv1alpha2.ModelPhaseReady {
		return false
	}
	ready := modelCondition(model.Status.Conditions, aiv1alpha2.ConditionModelReady)
	if ready == nil || ready.Status != metav1.ConditionTrue {
		return false
	}
	return now.Sub(ready.LastTransitionTime.Time) >= runtimeCrashStableUptime
}

// restartCrashedRuntimeModel unloads the exited instance so the next pass
// loads the Model again, and records why it is not serving.
func (r *ModelReconciler) restartCrashedRuntimeModel(ctx context.Context, model *aiv1alpha2.Model, endpoint *RuntimeEndpoint, record runtimeCrashRecord, counted bool) (ctrl.Result, error) {
	message := fmt.Sprintf("Backend exited (%s); restarting it in the runtime pod (exit %d of %d before the model is failed)",
		record.lastError, record.count, runtimeCrashLimit)
	if counted {
		log.FromContext(ctx).Info("Backend exited in the runtime pod; restarting it",
			"model", model.Name, "runtimePod", endpoint.PodName,
			"exits", record.count, "limit", runtimeCrashLimit, "error", record.lastError)
		r.Recorder.Event(model, corev1.EventTypeWarning, ReasonRuntimeCrashed, message)
	}
	if _, err := r.unloadRuntimeModel(ctx, model, endpoint); err != nil {
		if stderrors.Is(err, pkgrt.ErrModelBusy) {
			return ctrl.Result{RequeueAfter: requeueShort}, nil
		}
		return ctrl.Result{}, err
	}
	r.removeRuntimeEndpoints(ctx, model)
	if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, ReasonRuntimeCrashed, message); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueShort}, nil
}

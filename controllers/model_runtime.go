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
	"context"
	stderrors "errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/k8surl"
	"github.com/flexinfer/flexinfer/pkg/metrics"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
)

// ReasonRuntimeReloading is the ModelReady reason while a runtime-served Model
// is restarted in its runtime pod to apply a spec edit. It doubles as the
// in-flight marker: a draining instance carrying it is reloaded, not unloaded.
const ReasonRuntimeReloading = "RuntimeReloading"

// EventRuntimeReload is the event emitted when the controller restarts a
// runtime-served Model in place.
const EventRuntimeReload = "RuntimeReload"

// runtimeReloadFailedEventCooldown throttles the warning for a reload the
// runtime rejected outright; the old instance keeps serving and every pass
// retries.
const runtimeReloadFailedEventCooldown = 10 * time.Minute

// loadViaRuntime sends a model load request to a runtime pod instead of
// creating a Deployment. This path is used when a persistent runtime
// container exists on the target GPU node.
func (r *ModelReconciler) loadViaRuntime(ctx context.Context, model *aiv1alpha2.Model, b backend.Backend, gpuVendor backend.GPUVendor, endpoint *RuntimeEndpoint, gpuArch string) error {
	payload, err := r.buildRuntimeLoadPayload(ctx, model, b, gpuVendor, gpuArch)
	if err != nil {
		return err
	}
	return r.sendRuntimeLoad(ctx, model, endpoint, payload)
}

// buildRuntimeLoadPayload renders the runtime load request for model, stamped
// with its generation and launch SpecHash.
func (r *ModelReconciler) buildRuntimeLoadPayload(ctx context.Context, model *aiv1alpha2.Model, b backend.Backend, gpuVendor backend.GPUVendor, gpuArch string) (*pkgrt.LoadPayload, error) {
	var profile *aiv1alpha2.GPUProfileSpec
	if r.GPUProfiles != nil {
		if cached, ok := r.GPUProfiles.Lookup(gpuArch); ok {
			profile = cached
		}
	}

	// The proxy's direct-load fast path renders through the same builder (LoRA
	// options included), so whichever side wins a load race sends the same
	// payload and SpecHash.
	return pkgrt.NewModelLoadPayload(ctx, r.Client, model, b, gpuVendor, profile)
}

func (r *ModelReconciler) sendRuntimeLoad(ctx context.Context, model *aiv1alpha2.Model, endpoint *RuntimeEndpoint, payload *pkgrt.LoadPayload) error {
	data, err := payload.Marshal()
	if err != nil {
		return err
	}
	log.FromContext(ctx).Info("Sending load request to runtime",
		"model", model.Name,
		"backend", payload.Backend,
		"runtimeURL", endpoint.URL(),
		"generation", payload.Generation,
		"specHash", payload.SpecHash,
		"reload", payload.Reload,
	)
	return r.Runtime.LoadModel(ctx, endpoint, model.Name, data)
}

// runtimeSpecReloadReason reports why the instance the runtime is running no
// longer matches model, or "" when it does or the runtime cannot tell. Both
// the generation and the launch hash must have moved:
//   - an unknown hash (a runtime image or load that predates tracking) is
//     adopted as-is, so rolling this controller reloads nothing;
//   - a spec edit that renders the same launch (priority, serverless knobs)
//     is not worth a cold start;
//   - a hash drift without a spec edit (a controller upgrade that renders
//     differently, a direct load from a proxy older than the shared
//     NewModelLoadPayload, a transiently missing GPUProfile) applies at the
//     next edit
//     instead of reloading every runtime lane at once.
func runtimeSpecReloadReason(model *aiv1alpha2.Model, status *RuntimeModelStatus, specHash string) string {
	if model == nil || status == nil || status.SpecHash == "" || specHash == "" {
		return ""
	}
	if status.Generation >= model.Generation || status.SpecHash == specHash {
		return ""
	}
	return fmt.Sprintf("Spec generation %d changes the runtime launch (loaded generation %d, spec hash %s -> %s); reloading in the runtime pod",
		model.Generation, status.Generation, status.SpecHash, specHash)
}

// runtimeReloadAllowed keeps a shared-group member from restarting while
// another member holds the card: only the Active member reloads.
func runtimeReloadAllowed(model *aiv1alpha2.Model) bool {
	if !model.Spec.IsShared() {
		return true
	}
	return model.Status.SharedGroup != nil && model.Status.SharedGroup.State == "Active"
}

// runtimeReloadInFlight returns the ModelReady reason of an in-place reload
// this controller started and has not seen through yet.
func runtimeReloadInFlight(model *aiv1alpha2.Model) (string, bool) {
	ready := modelCondition(model.Status.Conditions, aiv1alpha2.ConditionModelReady)
	if ready == nil || ready.Status != metav1.ConditionFalse {
		return "", false
	}
	if ready.Reason == ReasonRuntimeReloading || ready.Reason == aiv1alpha2.ReasonKVPoolRecheck {
		return ready.Reason, true
	}
	return "", false
}

// maybeReloadRuntimeModel restarts the loaded instance in the runtime pod when
// a spec edit changed its launch payload. handled reports that the pass is
// over (the reload was sent or waits on drain); otherwise the caller carries on
// with the instance that is running.
func (r *ModelReconciler) maybeReloadRuntimeModel(
	ctx context.Context,
	model *aiv1alpha2.Model,
	b backend.Backend,
	gpuVendor backend.GPUVendor,
	gpuArch string,
	endpoint *RuntimeEndpoint,
	status *RuntimeModelStatus,
) (ctrl.Result, bool, error) {
	// Cheap gate before rendering the payload (which lists LoRA adapters).
	if status == nil || status.SpecHash == "" || status.Generation >= model.Generation {
		return ctrl.Result{}, false, nil
	}
	logger := log.FromContext(ctx)
	if !runtimeReloadAllowed(model) {
		logger.V(1).Info("Deferring runtime reload until this lane is the Active shared-group member", "model", model.Name)
		return ctrl.Result{}, false, nil
	}
	payload, err := r.buildRuntimeLoadPayload(ctx, model, b, gpuVendor, gpuArch)
	if err != nil {
		logger.Error(err, "Cannot render the runtime payload to compare with the loaded instance", "model", model.Name)
		return ctrl.Result{}, false, nil
	}
	reason := runtimeSpecReloadReason(model, status, payload.SpecHash)
	if reason == "" {
		return ctrl.Result{}, false, nil
	}
	result, handled, err := r.reloadViaRuntime(ctx, model, endpoint, payload, ReasonRuntimeReloading, "Reloading in the runtime pod to apply a spec change")
	if handled {
		r.Recorder.Event(model, corev1.EventTypeNormal, EventRuntimeReload, reason)
	}
	return result, handled, err
}

// runtimeKVMaxConcurrency returns the max concurrency for the runtime's KV
// profile: the value vLLM printed when the runtime has it, otherwise tokens /
// maxModelLen with two decimals, as vLLM computes it for full-attention models.
// derived reports the second case. It is empty when neither is known
// (no token count, or no maxModelLen in the spec).
func runtimeKVMaxConcurrency(model *aiv1alpha2.Model, status *RuntimeModelStatus) (concurrency string, derived bool) {
	if status.KVMaxConcurrency != "" {
		return status.KVMaxConcurrency, false
	}
	if status.KVCacheTokens == nil || *status.KVCacheTokens <= 0 {
		return "", false
	}
	maxLen := int64(model.Spec.ConfigInt("maxModelLen", 0))
	// The KV-cache reconfigure path launches with a reduced maxModelLen.
	if kv := model.Status.KVCache; kv != nil && kv.Reconfigured && kv.ReconfiguredMaxModelLen != nil {
		maxLen = int64(*kv.ReconfiguredMaxModelLen)
	}
	if maxLen <= 0 {
		return "", false
	}
	return strconv.FormatFloat(float64(*status.KVCacheTokens)/float64(maxLen), 'f', 2, 64), true
}

// observeRuntimeKVPool makes status.kvPool describe the instance the runtime
// pod serves, the in-pod counterpart of the pool observation in
// observeReadyKVPool. It replaces the pool when it names another pod (a
// Deployment pod the lane ran on before, or an earlier runtime pod), when the
// profile changed, or when it was observed before the running instance
// started. A runtime that has no profile for the instance yet still replaces
// a pool from another pod, with the tokens and concurrency left empty, the
// way the Deployment path records a pod whose log has no profile. The recheck
// budget in recheckedReplicaSets carries over. It returns the pool, never nil.
func observeRuntimeKVPool(model *aiv1alpha2.Model, endpoint *RuntimeEndpoint, status *RuntimeModelStatus) *aiv1alpha2.KVPoolStatus {
	var tokens *int64
	if status.KVCacheTokens != nil && *status.KVCacheTokens > 0 {
		n := *status.KVCacheTokens
		tokens = &n
	}
	concurrency, _ := runtimeKVMaxConcurrency(model, status)

	pool := model.Status.KVPool
	stale := pool == nil || pool.PodName != endpoint.PodName || pool.PodUID != endpoint.PodUID ||
		!ptrInt64Equal(pool.KVCacheTokens, tokens) || pool.MaxConcurrency != concurrency
	// metav1.Time keeps whole seconds, so compare at that precision; the
	// observation of a fresh load comes minutes after the load started.
	// LoadedAt is the runtime node's clock: one ahead of the controller's
	// would make every pass look newer than the observation, so a LoadedAt
	// in the controller's future is ignored rather than rewriting status on
	// each pass.
	loadedAt := status.LoadedAt.Truncate(time.Second)
	if !stale && !loadedAt.IsZero() && !loadedAt.After(time.Now()) && pool.ObservedAt.Time.Before(loadedAt) {
		stale = true
	}
	if !stale {
		return pool
	}
	var marker []string
	if pool != nil {
		marker = pool.RecheckedReplicaSets
	}
	pool = &aiv1alpha2.KVPoolStatus{
		KVCacheTokens: tokens, MaxConcurrency: concurrency,
		PodName: endpoint.PodName, PodUID: endpoint.PodUID, ObservedAt: metav1.Now(),
		RecheckedReplicaSets: marker,
	}
	model.Status.KVPool = pool
	return pool
}

func ptrInt64Equal(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// maybeRecheckRuntimeKVPool records the vLLM KV-cache profile of the instance
// in the runtime pod in status.kvPool (observeRuntimeKVPool) and the
// KVPoolShort condition. When the pool is short (concurrency below 0.75 x
// maxNumSeqs, see updateKVPoolCondition) and vLLM printed that concurrency
// itself, it reloads the instance in the runtime pod once, as the Deployment
// path restarts the pod once. A concurrency the controller derived from
// tokens / maxModelLen sets the condition but never triggers a reload: it
// can understate the pool of a sliding-window or hybrid model, and the
// Deployment path only acts on the printed value. The budget, kept in
// kvPool.recheckedReplicaSets as "runtime/<pod UID>/<spec hash>", outlives
// the recheck reload itself and resets when the spec or the runtime pod
// changes, the way a ReplicaSet UID does on the Deployment path. It is
// persisted before the reload, so a failed write cannot repeat it.
func (r *ModelReconciler) maybeRecheckRuntimeKVPool(
	ctx context.Context,
	model *aiv1alpha2.Model,
	b backend.Backend,
	gpuVendor backend.GPUVendor,
	gpuArch string,
	endpoint *RuntimeEndpoint,
	status *RuntimeModelStatus,
) (ctrl.Result, bool, error) {
	if model.Spec.Backend != backend.NameVLLM || !model.Spec.ConfigBool("kvPoolRecheck", true) || status == nil {
		return ctrl.Result{}, false, nil
	}
	pool := observeRuntimeKVPool(model, endpoint, status)
	if pool.KVCacheTokens != nil {
		metrics.ModelKVCacheTokens.WithLabelValues(model.Name).Set(float64(*pool.KVCacheTokens))
	} else {
		metrics.ModelKVCacheTokens.DeleteLabelValues(model.Name)
	}
	if !updateKVPoolCondition(model) || status.KVMaxConcurrency == "" ||
		endpoint.PodUID == "" || status.SpecHash == "" || !runtimeReloadAllowed(model) {
		return ctrl.Result{}, false, nil
	}
	budget := "runtime/" + endpoint.PodUID + "/" + status.SpecHash
	if slices.Contains(pool.RecheckedReplicaSets, budget) {
		return ctrl.Result{}, false, nil
	}
	payload, err := r.buildRuntimeLoadPayload(ctx, model, b, gpuVendor, gpuArch)
	if err != nil {
		log.FromContext(ctx).Error(err, "Cannot render the runtime payload for a KV pool recheck", "model", model.Name)
		return ctrl.Result{}, false, nil
	}
	pool.RecheckedReplicaSets = append(pool.RecheckedReplicaSets, budget)
	if err := r.persistStatus(ctx, model); err != nil {
		return ctrl.Result{}, true, err
	}
	result, handled, err := r.reloadViaRuntime(ctx, model, endpoint, payload, aiv1alpha2.ReasonKVPoolRecheck,
		"Reloading vLLM in the runtime pod to recheck a short KV cache pool")
	if handled {
		metrics.ModelKVPoolRecheckTotal.WithLabelValues(model.Name).Inc()
		r.Recorder.Eventf(model, corev1.EventTypeNormal, aiv1alpha2.ReasonKVPoolRecheck,
			"Rechecking the runtime instance on %s: kvCacheTokens=%d maxConcurrency=%sx maxNumSeqs=%d",
			endpoint.PodName, *pool.KVCacheTokens, pool.MaxConcurrency, model.Spec.ConfigInt("maxNumSeqs", 0))
	}
	return result, handled, err
}

// isRuntimeCapacityError reports a runtime load refused for capacity (VRAM or
// hardware compute queues): retryable once another model releases it.
func isRuntimeCapacityError(err error) bool {
	return stderrors.Is(err, pkgrt.ErrInsufficientVRAM) || stderrors.Is(err, pkgrt.ErrInsufficientHWQueues)
}

// runtimeCapacityMessage is the RuntimeCapacity condition message for err.
func runtimeCapacityMessage(err error) string {
	if stderrors.Is(err, pkgrt.ErrInsufficientHWQueues) {
		return "Waiting for previous models to release GPU hardware compute queues"
	}
	return "Waiting for previous models to release GPU memory"
}

// reloadViaRuntime asks the runtime to restart the named model with payload
// and publishes the Model as Loading with readyReason, which removes its
// Endpoints so the proxy queues instead of routing to an instance that is
// draining or restarting. The runtime answers 409 while accepted requests are
// still running; the draining branch of reconcileViaRuntime then retries the
// reload (readyReason marks it) rather than unloading. handled is false only
// when the runtime rejected the reload outright and the running instance should
// keep serving.
func (r *ModelReconciler) reloadViaRuntime(ctx context.Context, model *aiv1alpha2.Model, endpoint *RuntimeEndpoint, payload *pkgrt.LoadPayload, readyReason, message string) (ctrl.Result, bool, error) {
	payload.Reload = true
	err := r.sendRuntimeLoad(ctx, model, endpoint, payload)
	switch {
	case err == nil:
	case stderrors.Is(err, pkgrt.ErrModelBusy):
		message = "Waiting for accepted requests to finish before reloading in the runtime pod"
	case isRuntimeCapacityError(err):
		// The runtime released the old instance before admission failed, so the
		// next pass finds nothing loaded and takes the normal load path.
		if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, "RuntimeCapacity", runtimeCapacityMessage(err)); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{RequeueAfter: requeueShort}, true, nil
	default:
		log.FromContext(ctx).Error(err, "Runtime rejected the in-place reload; the running instance keeps serving", "model", model.Name)
		if r.shouldEmitThrottledEvent(model, "RuntimeReloadFailed", runtimeReloadFailedEventCooldown) {
			r.Recorder.Event(model, corev1.EventTypeWarning, "RuntimeReloadFailed", err.Error())
		}
		return ctrl.Result{}, false, nil
	}
	if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhaseLoading, false, readyReason, message); err != nil {
		return ctrl.Result{}, true, err
	}
	return ctrl.Result{RequeueAfter: requeueShort}, true, nil
}

// reconcileViaRuntime manages a model's lifecycle via the runtime API.
// When a runtime pod exists on the target node, this completely replaces
// the Deployment-based flow: the runtime pod already holds the GPU device.
func (r *ModelReconciler) reconcileViaRuntime(
	ctx context.Context,
	model *aiv1alpha2.Model,
	b backend.Backend,
	gpuVendor backend.GPUVendor,
	gpuArch string,
	endpoint *RuntimeEndpoint,
	desiredReplicas int32,
	cacheReady bool,
	requeueAfter time.Duration,
) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	log.Info("Reconciling model via runtime",
		"node", endpoint.NodeName,
		"runtimePod", endpoint.PodName,
		"desiredReplicas", desiredReplicas,
		"cacheReady", cacheReady,
	)

	runtimeBackendPort := pkgrt.RuntimePortForBackend(b)
	if err := r.ensureRuntimeNetworking(ctx, model, b, runtimeBackendPort); err != nil {
		log.Error(err, "Failed to ensure runtime networking for model")
		return ctrl.Result{}, err
	}

	// Drop any Endpoints left pointing at a former runtime pod. The only valid
	// address for a runtime-served model is the current runtime pod; an address
	// mismatch means the runtime pod was replaced (restart/reschedule) and the
	// stale Endpoints now route traffic to a dead pod IP — every request 502s
	// (or hangs) until the model reloads. Clearing here is always safe: a
	// cross-pod address is unreachable by definition, and the Ready path below
	// re-creates the correct Endpoints once the model is confirmed loaded on the
	// current pod. Guarded on an IP mismatch so a transient health-check blip
	// (which leaves the pod IP unchanged) never clears a live endpoint.
	r.clearStaleRuntimeEndpoints(ctx, model, endpoint.PodIP)

	if err := r.deleteLegacyDeploymentForRuntime(ctx, model); err != nil {
		log.Error(err, "Failed to remove legacy Deployment for runtime-managed model")
		return ctrl.Result{}, err
	}

	// Record placement (status.gpu): the runtime pod on endpoint.NodeName holds
	// the GPU this model serves from. Every status write below persists it, so
	// consumers can attribute the model to a node without parsing spec
	// scheduling hints.
	setGPUStatus(model, endpoint.NodeName, gpuVendor, gpuArch)

	// Preserve in-flight runtime loads unless the model has already been
	// preempted. This avoids tearing down a load that the runtime is already
	// progressing through because cache state or desired replicas briefly
	// changed under us.
	if status, err := r.Runtime.CheckModelHealth(ctx, endpoint, model.Name); err == nil && status != nil && status.State == "Loading" && model.Status.Phase != aiv1alpha2.ModelPhasePreempted {
		if err := r.updateRuntimeLoadingStatus(ctx, model, status); err != nil {
			log.Error(err, "Failed to preserve loading phase for runtime-managed model")
		}
		return ctrl.Result{RequeueAfter: requeueShort}, nil
	}

	// If we don't want the model running, unload it from the runtime.
	if desiredReplicas == 0 || !cacheReady {
		if _, err := r.unloadRuntimeModel(ctx, model, endpoint); err != nil {
			// Keep the endpoint and process state until unload is confirmed.
			// In particular, HTTP 409 means accepted requests are still draining.
			if stderrors.Is(err, pkgrt.ErrModelBusy) {
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			return ctrl.Result{}, err
		}
		if model.Status.Phase == aiv1alpha2.ModelPhasePreempted {
			model.Status.Endpoint = ""
			// Preserve the lease-vs-preempt distinction the election recorded in
			// SharedGroup.PreemptedBy; otherwise this later status write would
			// clobber it back to a generic "Preempted" on the same reconcile.
			reason, message := preemptedConditionReasonMessage(model)
			if !cacheReady {
				reason = "CacheNotReady"
				message = "Waiting for cache to be ready"
			}
			setModelCondition(model, aiv1alpha2.ConditionModelReady, false, reason, message)
			r.removeRuntimeEndpoints(ctx, model)
			if err := r.persistStatus(ctx, model); err != nil {
				log.Error(err, "Failed to update preempted runtime status")
			}
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		} else {
			phase := aiv1alpha2.ModelPhaseIdle
			reason := aiv1alpha2.ReasonWaitingForActivation
			message := "Model is idle, waiting for traffic"
			if !cacheReady {
				phase = aiv1alpha2.ModelPhasePending
				reason = "CacheNotReady"
				message = "Waiting for cache to be ready"
			} else if loopMessage, looped := r.runtimeCrashLoop(model, endpoint); looped {
				// A crash-looped lane stays Failed while it is scaled to zero.
				// A shared-group election drops a Failed member, which zeroes
				// its replicas on the next pass; Idle here would make it
				// electable again and it would take the card back to crash.
				phase = aiv1alpha2.ModelPhaseFailed
				reason = ReasonRuntimeCrashLoop
				message = loopMessage
			}
			if err := r.updateRuntimeStatus(ctx, model, phase, false, reason, message); err != nil {
				log.Error(err, "Failed to update phase")
			}
		}
		// Clean up any Endpoints that pointed to a previous runtime session.
		r.removeRuntimeEndpoints(ctx, model)
		return ctrl.Result{RequeueAfter: requeueAfter}, nil
	}

	// desiredReplicas > 0 and cache is ready — check if model is loaded.
	status, err := r.Runtime.CheckModelHealth(ctx, endpoint, model.Name)
	if err != nil {
		log.Error(err, "Failed to check runtime model health")
		status = nil // Can't determine state — try to load anyway.
	}
	// A backend that exited on its own also reads as draining (the runtime
	// closed its ingress), and the drain branch below would unload and reload
	// it on every pass without end: 60 launches in five minutes for a lane
	// whose arguments llama-server rejected (2026-12-13). Restart it a bounded
	// number of times, then leave the dead instance to the Failed case below.
	crashLoopMessage := ""
	if runtimeBackendExited(status) {
		record, counted := r.observeRuntimeCrash(model, endpoint, status, time.Now())
		if !record.looped() {
			return r.restartCrashedRuntimeModel(ctx, model, endpoint, record, counted)
		}
		if counted {
			log.Info("Backend keeps exiting in the runtime pod; failing the model",
				"model", model.Name, "exits", record.count, "error", record.lastError)
		}
		crashLoopMessage = record.loopMessage()
	}
	// Once draining starts, finish that lifecycle operation even if fresh
	// demand arrives. Publishing the still-running child as Ready would send
	// traffic to an ingress that is deliberately refusing new requests.
	if status != nil && status.Draining && crashLoopMessage == "" {
		// A reload this controller started drains the same way; keep asking
		// for it until the runtime accepts, instead of unloading the lane.
		if readyReason, ok := runtimeReloadInFlight(model); ok {
			payload, err := r.buildRuntimeLoadPayload(ctx, model, b, gpuVendor, gpuArch)
			if err != nil {
				return ctrl.Result{}, err
			}
			if result, handled, err := r.reloadViaRuntime(ctx, model, endpoint, payload, readyReason, "Reloading in the runtime pod"); handled {
				return result, err
			}
		}
		if _, err := r.unloadRuntimeModel(ctx, model, endpoint); err != nil {
			if stderrors.Is(err, pkgrt.ErrModelBusy) {
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			return ctrl.Result{}, err
		}
		r.removeRuntimeEndpoints(ctx, model)
		if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, "RuntimeDrained", "Requests finished; preparing the next model load"); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueShort}, nil
	}

	if status == nil {
		if shouldDeferRuntimeLoadRetry(model) {
			log.V(1).Info("Deferring duplicate runtime load request while prior load is still settling",
				"model", model.Name,
				"backoff", runtimeLoadRetryBackoff,
			)
			return ctrl.Result{RequeueAfter: requeueShort}, nil
		}
		if deferLoad, activeName, err := r.shouldDeferRuntimeLoadForActivePeer(ctx, model, endpoint, time.Now()); err != nil {
			log.V(1).Info("Could not evaluate active runtime peer before load", "model", model.Name, "error", err)
		} else if deferLoad {
			message := fmt.Sprintf("Runtime is currently serving or loading %s", activeName)
			log.Info("Deferring runtime load while active peer is protected",
				"model", model.Name,
				"activePeer", activeName,
			)
			if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, "RuntimeBusy", message); err != nil {
				log.Error(err, "Failed to update phase while deferring runtime load")
			}
			return ctrl.Result{RequeueAfter: requeueShort}, nil
		}

		// Model not loaded — send load request.
		if err := r.loadViaRuntime(ctx, model, b, gpuVendor, endpoint, gpuArch); err != nil {
			if isRuntimeCapacityError(err) {
				if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, "RuntimeCapacity", runtimeCapacityMessage(err)); err != nil {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			if stderrors.Is(err, pkgrt.ErrModelBusy) {
				if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhasePending, false, "RuntimeDraining", "Waiting for accepted requests on the previous model to finish"); err != nil {
					return ctrl.Result{}, err
				}
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			log.Error(err, "Failed to load model via runtime")
			r.Recorder.Event(model, corev1.EventTypeWarning, "RuntimeLoadFailed", err.Error())
			if isTransientRuntimeLoadError(err) {
				if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhaseLoading, false, "RuntimeStarting", "Runtime pod is starting; retrying model load"); err != nil {
					log.Error(err, "Failed to update phase after transient runtime load failure")
				}
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhaseFailed, false, "RuntimeLoadFailed", err.Error()); err != nil {
				log.Error(err, "failed to update Model status", "model", model.Name)
			}
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		if err := r.updateRuntimeStatus(ctx, model, aiv1alpha2.ModelPhaseLoading, false, "RuntimeLoading", "Model is loading via runtime"); err != nil {
			log.Error(err, "Failed to update phase after runtime load")
		}
		// Requeue quickly to poll for readiness.
		return ctrl.Result{RequeueAfter: requeueShort}, nil
	}

	// Model is loaded — update status based on runtime state.
	switch status.State {
	case "Ready":
		r.clearRuntimeCrashLoop(model)
		if result, handled, err := r.maybeReloadRuntimeModel(ctx, model, b, gpuVendor, gpuArch, endpoint, status); handled {
			return result, err
		}
		if result, handled, err := r.maybeRecheckRuntimeKVPool(ctx, model, b, gpuVendor, gpuArch, endpoint, status); handled {
			return result, err
		}
		prevPhase := model.Status.Phase
		readyStartedAt, prevReadyReason := readyTransitionSnapshot(model)
		if model.Spec.Backend == backend.NameVLLM {
			metrics.ModelEngineStalled.WithLabelValues(model.Name, model.Namespace).Set(0)
			setModelCondition(model, ConditionEngineStalled, false, "EngineProgressing", "Runtime engine is ready")
		}
		// Update Endpoints to point to the runtime pod's backend port.
		port := status.Port
		if port == 0 {
			port = runtimeBackendPort
		}
		if err := r.ensureRuntimeEndpoints(ctx, model, endpoint.PodIP, port); err != nil {
			log.Error(err, "Failed to ensure runtime endpoints")
			return ctrl.Result{}, err
		}
		model.Status.Endpoint = k8surl.ServiceURL(model.Name, model.Namespace, port, false)
		setModelCondition(model, aiv1alpha2.ConditionModelReady, true, "RuntimeReady", "Model ready via runtime")
		if model.Status.Phase != aiv1alpha2.ModelPhaseReady {
			r.Recorder.Event(model, corev1.EventTypeNormal, "RuntimeReady", "Model is ready via runtime")
		}
		model.Status.Phase = aiv1alpha2.ModelPhaseReady
		clearLoadingStatus(model)
		if prevPhase != aiv1alpha2.ModelPhaseReady {
			// Once per transition: unlike the Deployment path, PreemptedAt is
			// kept after Ready here (the election's anti-thrash window), so the
			// phase guard is what stops a re-observation every pass.
			now := time.Now()
			observeColdStart(model, readyStartedAt, now, metrics.ServingPathRuntime)
			observeSharedSwap(model, readyStartedAt, prevReadyReason, now, metrics.ServingPathRuntime)
			r.recordPhaseMetrics(model, prevPhase, aiv1alpha2.ModelPhaseReady)
		}
		// Steady state — phase, endpoint, conditions and placement all already
		// recorded — writes nothing. This branch runs on every periodic pass of
		// every Ready runtime-served Model, so an unconditional write here was
		// the API-server churn and the lastActiveTime race (see persistStatus).
		if err := r.persistStatus(ctx, model); err != nil {
			log.Error(err, "Failed to update status")
			return ctrl.Result{}, err
		}
	case "Loading":
		if err := r.updateRuntimeLoadingStatus(ctx, model, status); err != nil {
			log.Error(err, "Failed to update phase")
		}
		return ctrl.Result{RequeueAfter: requeueShort}, nil
	case "Failed":
		// A spec edit is the usual fix for a failed launch; apply it in place
		// rather than waiting for someone to unload the instance by hand.
		if result, handled, err := r.maybeReloadRuntimeModel(ctx, model, b, gpuVendor, gpuArch, endpoint, status); handled {
			return result, err
		}
		if model.Spec.Backend == backend.NameVLLM && strings.HasPrefix(status.Error, "engine stalled:") {
			message := fmt.Sprintf("%s on node %s", status.Error, endpoint.NodeName)
			previous := modelCondition(model.Status.Conditions, ConditionEngineStalled)
			if previous == nil || previous.Status != metav1.ConditionTrue {
				r.Recorder.Event(model, corev1.EventTypeWarning, ReasonEngineStalled, message)
			}
			setModelCondition(model, ConditionEngineStalled, true, ReasonEngineStalled, message)
			metrics.ModelEngineStalled.WithLabelValues(model.Name, model.Namespace).Set(1)
		}
		failedReason, failedMessage := "RuntimeFailed", status.Error
		if crashLoopMessage != "" {
			failedReason, failedMessage = ReasonRuntimeCrashLoop, crashLoopMessage
		}
		// Warn once per failure, not once per pass: a Failed Model keeps
		// reconciling on the periodic cadence until it is fixed or deleted.
		alreadyRecorded := model.Status.Phase == aiv1alpha2.ModelPhaseFailed
		if ready := modelCondition(model.Status.Conditions, aiv1alpha2.ConditionModelReady); alreadyRecorded &&
			(ready == nil || ready.Reason != failedReason || ready.Message != failedMessage) {
			alreadyRecorded = false
		}
		r.removeRuntimeEndpoints(ctx, model)
		model.Status.Endpoint = ""
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		clearLoadingStatus(model)
		setModelCondition(model, aiv1alpha2.ConditionModelReady, false, failedReason, failedMessage)
		if !alreadyRecorded {
			r.Recorder.Event(model, corev1.EventTypeWarning, failedReason, failedMessage)
		}
		if err := r.persistStatus(ctx, model); err != nil {
			log.Error(err, "Failed to update status")
			return ctrl.Result{}, err
		}
	default:
		log.Info("Unknown runtime model state", "state", status.State)
	}

	if model.Spec.Backend == backend.NameVLLM && requeueAfter > 30*time.Second {
		requeueAfter = 30 * time.Second
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *ModelReconciler) shouldDeferRuntimeLoadForActivePeer(
	ctx context.Context,
	model *aiv1alpha2.Model,
	endpoint *RuntimeEndpoint,
	now time.Time,
) (bool, string, error) {
	if model == nil || model.Spec.IsForcePromoted() || r.Runtime == nil {
		return false, "", nil
	}

	status, err := r.Runtime.GetStatus(ctx, endpoint)
	if err != nil {
		return false, "", err
	}
	if status == nil || status.ActiveModel == nil || status.ActiveModel.Name == "" || status.ActiveModel.Name == model.Name {
		return false, "", nil
	}
	// A multi-model load of a different name leaves every incumbent running.
	// Shared-group election already grants the desired slot, and runtime VRAM
	// admission enforces capacity; single-slot demand protection would prevent
	// warm co-resident models from ever starting behind an active peer.
	if status.MultiModel {
		return false, status.ActiveModel.Name, nil
	}

	active := &aiv1alpha2.Model{}
	key := types.NamespacedName{Name: status.ActiveModel.Name, Namespace: model.Namespace}
	if err := r.Get(ctx, key, active); err != nil {
		if k8serrors.IsNotFound(err) {
			return false, status.ActiveModel.Name, nil
		}
		return false, status.ActiveModel.Name, err
	}

	if runtimeActivePeerProtected(active, now) && !runtimeModelHasRecentDemand(model, now) {
		return true, active.Name, nil
	}

	return false, active.Name, nil
}

func runtimeActivePeerProtected(model *aiv1alpha2.Model, now time.Time) bool {
	if model == nil {
		return false
	}
	if isActiveSharedModelLoading(model) && withinSharedActivationWindow(model, now) {
		return true
	}
	return runtimeModelHasRecentDemand(model, now)
}

func runtimeModelHasRecentDemand(model *aiv1alpha2.Model, now time.Time) bool {
	md := demandTime(model, now)
	return md != nil && now.Sub(md.Time) < sharedDemandWindow
}

func isTransientRuntimeLoadError(err error) bool {
	if err == nil {
		return false
	}
	if stderrors.Is(err, context.DeadlineExceeded) || stderrors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	if stderrors.As(err, &netErr) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "Client.Timeout exceeded") ||
		strings.Contains(msg, "EOF")
}

func shouldDeferRuntimeLoadRetry(model *aiv1alpha2.Model) bool {
	if model == nil || model.Status.Phase != aiv1alpha2.ModelPhaseLoading {
		return false
	}

	ready := modelCondition(model.Status.Conditions, aiv1alpha2.ConditionModelReady)
	if ready == nil || ready.Status != metav1.ConditionFalse {
		return false
	}
	if ready.ObservedGeneration != model.Generation {
		return false
	}
	if ready.Reason != "RuntimeLoading" && ready.Reason != "RuntimeStarting" {
		return false
	}
	if ready.LastTransitionTime.IsZero() {
		return false
	}

	return time.Since(ready.LastTransitionTime.Time) < runtimeLoadRetryBackoff
}

func (r *ModelReconciler) updateRuntimeStatus(
	ctx context.Context,
	model *aiv1alpha2.Model,
	phase aiv1alpha2.ModelPhase,
	ready bool,
	reason, message string,
) error {
	return r.updateRuntimeStatusWithSubstage(ctx, model, phase, ready, reason, message, aiv1alpha2.LoadingSubstageInitializing, message)
}

// updateRuntimeLoadingStatus records a runtime-reported load in progress,
// refined by the substage the runtime read from the backend's output.
func (r *ModelReconciler) updateRuntimeLoadingStatus(ctx context.Context, model *aiv1alpha2.Model, status *RuntimeModelStatus) error {
	const message = "Model is loading via runtime"
	substage, progress := runtimeLoadingProgress(status, message)
	return r.updateRuntimeStatusWithSubstage(ctx, model, aiv1alpha2.ModelPhaseLoading, false, "RuntimeLoading", message, substage, progress)
}

// runtimeLoadingProgress maps the runtime's load substage onto the values the
// dedicated-Deployment path records (populateLoadingSubstage): KV profiling sits
// between torch.compile and graph capture, so it reads as Compiling, and a
// backend whose HTTP server is up awaits the readiness probe. Before the
// backend prints a recognised line, or on runtime images that predate the
// report, the load is Initializing with fallback as its message.
func runtimeLoadingProgress(status *RuntimeModelStatus, fallback string) (aiv1alpha2.LoadingSubstage, string) {
	if status == nil {
		return aiv1alpha2.LoadingSubstageInitializing, fallback
	}
	message := status.LoadingMessage
	if message == "" {
		message = fallback
	}
	switch status.LoadingSubstage {
	case "LoadingWeights":
		return aiv1alpha2.LoadingSubstageLoadingWeights, message
	case "Compiling", "ProfilingKV":
		return aiv1alpha2.LoadingSubstageCompiling, message
	case "Ready":
		return aiv1alpha2.LoadingSubstageHealthCheckPending, message
	default:
		return aiv1alpha2.LoadingSubstageInitializing, fallback
	}
}

// updateRuntimeStatusWithSubstage is updateRuntimeStatus with the Loading
// refinement spelled out: substage and progress (Status.Message) apply only to
// Phase=Loading, and LoadingProgressAt moves only when either changes, so a
// wedged weight load freezes it and the proxy's stalled-load check can fire.
func (r *ModelReconciler) updateRuntimeStatusWithSubstage(
	ctx context.Context,
	model *aiv1alpha2.Model,
	phase aiv1alpha2.ModelPhase,
	ready bool,
	reason, message string,
	substage aiv1alpha2.LoadingSubstage,
	progress string,
) error {
	oldPhase := model.Status.Phase
	model.Status.Phase = phase
	model.Status.Endpoint = ""
	if phase == aiv1alpha2.ModelPhaseLoading {
		if model.Status.LoadingSubstage != substage || model.Status.Message != progress {
			now := metav1.Now()
			model.Status.LoadingProgressAt = &now
		}
		model.Status.LoadingSubstage = substage
		model.Status.Message = progress
	} else {
		clearLoadingStatus(model)
	}
	setModelCondition(model, aiv1alpha2.ConditionModelReady, ready, reason, message)
	r.recordPhaseMetrics(model, oldPhase, phase)
	r.removeRuntimeEndpoints(ctx, model)
	// Idle, Pending and Loading members sit in this helper on every periodic
	// pass; the write is skipped when the pass reproduced the recorded status.
	return r.persistStatus(ctx, model)
}

func (r *ModelReconciler) ensureRuntimeNetworking(ctx context.Context, model *aiv1alpha2.Model, b backend.Backend, port int32) error {
	// enforcePort=true: the runtime path is authoritative over the Service port
	// for runtime-managed models. The early ensureService call (enforcePort=false)
	// must not fight this once the selector has been cleared below.
	if err := r.ensureServiceWithPort(ctx, model, b, port, true); err != nil {
		return err
	}
	return r.removeRuntimeServiceSelector(ctx, model)
}

// removeRuntimeServiceSelector makes the model's Service selectorless, so the
// Endpoints the runtime path writes are its only backends, and prunes the
// EndpointSlices Kubernetes built from the selector.
//
// The prune is what makes a live Deployment → in-pod switch safe. The
// endpointslice controller ignores a Service once its selector is gone: it
// neither updates nor deletes the slices it made, so the Deployment pod's
// address stays "ready" in one of them after the pod is deleted, beside the
// slice mirrored from the runtime Endpoints. kube-proxy then sends part of the
// traffic to a dead IP (the 502s of the 2026-11-18 warm-lane switch).
//
// The removal time is recorded on the Service. The prune repeats for
// staleSlicePruneWindow after it, because a slice sync that was already in
// flight when the selector went can still write one; after that the Service
// is left alone. A selectorless Service without the record (one switched by
// an older controller) gets the same treatment once.
func (r *ModelReconciler) removeRuntimeServiceSelector(ctx context.Context, model *aiv1alpha2.Model) error {
	log := log.FromContext(ctx)

	svc := &corev1.Service{}
	if err := r.Get(ctx, types.NamespacedName{Name: model.Name, Namespace: model.Namespace}, svc); err != nil {
		return fmt.Errorf("getting service for runtime management: %w", err)
	}

	now := time.Now()
	removedAt, recorded := selectorRemovedAt(svc)
	if svc.Spec.Selector != nil || !recorded {
		hadSelector := svc.Spec.Selector != nil
		svc.Spec.Selector = nil
		if svc.Annotations == nil {
			svc.Annotations = map[string]string{}
		}
		svc.Annotations[AnnotationSelectorRemovedAt] = now.UTC().Format(time.RFC3339)
		if err := r.Update(ctx, svc); err != nil {
			return fmt.Errorf("removing selector from service: %w", err)
		}
		if hadSelector {
			log.Info("Removed selector from Service for runtime management", "service", svc.Name)
		}
	} else if now.Sub(removedAt) > staleSlicePruneWindow {
		return nil
	}

	r.pruneSelectorEndpointSlices(ctx, svc)
	return nil
}

// selectorRemovedAt reads when the runtime path made svc selectorless.
func selectorRemovedAt(svc *corev1.Service) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, svc.Annotations[AnnotationSelectorRemovedAt])
	return at, err == nil
}

// pruneSelectorEndpointSlices deletes the EndpointSlices the endpointslice
// controller built for svc while it had a selector. The slices mirrored from
// the runtime Endpoints carry another managed-by value and are kept. A failure
// is logged, not returned: the lane still serves through the mirrored slice,
// and the caller retries inside the prune window.
func (r *ModelReconciler) pruneSelectorEndpointSlices(ctx context.Context, svc *corev1.Service) {
	err := r.DeleteAllOf(ctx, &discoveryv1.EndpointSlice{},
		client.InNamespace(svc.Namespace),
		client.MatchingLabels{
			discoveryv1.LabelServiceName: svc.Name,
			discoveryv1.LabelManagedBy:   endpointSliceControllerName,
		})
	if err != nil {
		log.FromContext(ctx).Error(err, "Failed to prune selector-built EndpointSlices; a deleted pod may stay routable",
			"service", svc.Name)
	}
}

func (r *ModelReconciler) deleteLegacyDeploymentForRuntime(ctx context.Context, model *aiv1alpha2.Model) error {
	log := log.FromContext(ctx)

	deployment := &appsv1.Deployment{}
	key := types.NamespacedName{Name: model.Name, Namespace: model.Namespace}
	if err := r.Get(ctx, key, deployment); err != nil {
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("getting legacy deployment: %w", err)
	}

	if err := r.Delete(ctx, deployment); err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("deleting legacy deployment: %w", err)
	}
	log.Info("Deleted legacy Deployment for runtime-managed model", "deployment", deployment.Name)
	return nil
}

// unloadRuntimeModel sends an unload request when the named model is still
// present in the persistent runtime. The boolean distinguishes an actual
// handoff from the already-unloaded steady state.
func (r *ModelReconciler) unloadRuntimeModel(ctx context.Context, model *aiv1alpha2.Model, endpoint *RuntimeEndpoint) (bool, error) {
	// Check if the model is actually loaded.
	status, err := r.Runtime.CheckModelHealth(ctx, endpoint, model.Name)
	if err != nil {
		return false, fmt.Errorf("checking runtime model health before unload: %w", err)
	}
	if status == nil {
		return false, nil
	}

	if err := r.Runtime.UnloadModel(ctx, endpoint, model.Name); err != nil {
		return false, fmt.Errorf("unloading model from runtime: %w", err)
	}
	return true, nil
}

// persistRefusedFit records a Model the VRAM or hardware-queue fit check
// refused, after releasing the runtime instance it may still hold. A refused
// estimate never fits the shared group's Active set, so the election has
// already dropped the Model from the card's VRAM and queue accounting; an
// engine left resident would hold memory and queues the group no longer
// counts, and its Service would keep answering while the proxy reroutes
// around a Failed lane (KT-RET K2, 2026-11-02: gte parked by a 20000 MB
// estimate stayed loaded for the whole park). The reconcile returns before the
// runtime path, so the release happens here.
func (r *ModelReconciler) persistRefusedFit(ctx context.Context, model *aiv1alpha2.Model) (ctrl.Result, error) {
	releaseErr := r.releaseRuntimeInstance(ctx, model)
	if err := r.persistStatus(ctx, model); err != nil {
		return ctrl.Result{}, err
	}
	if stderrors.Is(releaseErr, pkgrt.ErrModelBusy) {
		// Accepted requests are draining; the runtime refuses new ones meanwhile.
		return ctrl.Result{RequeueAfter: requeueShort}, nil
	}
	return ctrl.Result{}, releaseErr
}

// releaseRuntimeInstance unloads model from the runtime pod on its node and
// clears its Endpoints. It is a no-op when no ready runtime pod serves the
// node or the runtime does not hold the model. The Endpoints stay while the
// runtime drains accepted requests (ErrModelBusy), as in reconcileViaRuntime.
func (r *ModelReconciler) releaseRuntimeInstance(ctx context.Context, model *aiv1alpha2.Model) error {
	if r.Runtime == nil {
		return nil
	}
	endpoint, err := r.Runtime.FindRuntimeForNode(ctx, model.Namespace, model.Spec.NodeSelector)
	if err != nil {
		return fmt.Errorf("discovering runtime to release model: %w", err)
	}
	if endpoint == nil || !endpoint.CanAcceptLoad() {
		return nil
	}
	unloaded, err := r.unloadRuntimeModel(ctx, model, endpoint)
	if err != nil {
		return err
	}
	r.removeRuntimeEndpoints(ctx, model)
	model.Status.Endpoint = ""
	if unloaded {
		log.FromContext(ctx).Info("Unloaded refused model from runtime", "model", model.Name, "runtimePod", endpoint.PodName)
		r.Recorder.Eventf(model, corev1.EventTypeNormal, "RuntimeReleased",
			"Unloaded from runtime pod %s: the Model no longer fits the GPU", endpoint.PodName)
	}
	return nil
}

// modelDeleteReleaseGrace is how long a Model's deletion waits for a runtime
// pod that does not answer its unload. After it the Model's other resources
// are cleaned up anyway, so a broken runtime cannot hold a deletion for ever.
const modelDeleteReleaseGrace = 2 * time.Minute

// releaseDeletedModel unloads a Model that is being deleted from the runtime
// pod on its node, and reports whether the deletion must wait. Nothing else
// unloads it: the runtime pod outlives the Model, and no later reconcile sees
// a Model that is gone. On 2026-12-01 the pruned pyannote-diarization-radeonvii
// lane stayed loaded in the gfx906 runtime and kept three hardware queues the
// shared-GPU election no longer counted.
//
// The deletion waits while the runtime drains requests it accepted
// (ErrModelBusy), for as long as that takes: the runtime is alive and
// finishing them. It also waits, up to modelDeleteReleaseGrace from the
// deletion, on a runtime pod that is not ready or does not answer. It does not
// wait when the node has no runtime pod, or the runtime does not hold the
// Model (a Model served by its own Deployment).
func (r *ModelReconciler) releaseDeletedModel(ctx context.Context, model *aiv1alpha2.Model) bool {
	if r.Runtime == nil {
		return false
	}
	log := log.FromContext(ctx)
	endpoint, err := r.Runtime.FindRuntimeForNode(ctx, model.Namespace, model.Spec.NodeSelector)
	if err == nil && endpoint == nil {
		return false
	}
	unloaded := false
	switch {
	case err != nil:
		err = fmt.Errorf("discovering runtime to release deleted model: %w", err)
	case !endpoint.CanAcceptLoad():
		err = fmt.Errorf("runtime pod %s is not ready", endpoint.PodName)
	default:
		unloaded, err = r.unloadRuntimeModel(ctx, model, endpoint)
	}
	if err == nil {
		r.removeRuntimeEndpoints(ctx, model)
		if unloaded {
			log.Info("Unloaded deleted model from runtime", "model", model.Name, "runtimePod", endpoint.PodName)
			r.Recorder.Eventf(model, corev1.EventTypeNormal, "RuntimeReleased",
				"Unloaded from runtime pod %s: the Model was deleted", endpoint.PodName)
		}
		return false
	}
	if stderrors.Is(err, pkgrt.ErrModelBusy) {
		return true
	}
	if model.DeletionTimestamp != nil && time.Since(model.DeletionTimestamp.Time) < modelDeleteReleaseGrace {
		log.Info("Deleted model not released from its runtime yet; retrying", "model", model.Name, "error", err.Error())
		return true
	}
	log.Error(err, "Deleted model not released from its runtime; it may still be loaded there", "model", model.Name)
	r.Recorder.Eventf(model, corev1.EventTypeWarning, "RuntimeReleaseFailed",
		"Deleted without unloading from the runtime (%v); the runtime pod may still hold it", err)
	return false
}

// ensureRuntimeEndpoints creates or updates an Endpoints resource for a
// runtime-managed model, pointing to the runtime pod's backend port.
// The model's Service must not have a selector for this to take effect.
func (r *ModelReconciler) ensureRuntimeEndpoints(ctx context.Context, model *aiv1alpha2.Model, podIP string, port int32) error {
	log := log.FromContext(ctx)

	// First, ensure the Service has no selector (runtime manages endpoints manually).
	if err := r.removeRuntimeServiceSelector(ctx, model); err != nil {
		return fmt.Errorf("ensuring runtime service selector removed: %w", err)
	}

	// Build desired Endpoints.
	desired := &corev1.Endpoints{
		ObjectMeta: metav1.ObjectMeta{
			Name:      model.Name,
			Namespace: model.Namespace,
			Labels:    r.labelsForModel(model),
		},
		Subsets: []corev1.EndpointSubset{
			{
				Addresses: []corev1.EndpointAddress{
					{IP: podIP},
				},
				Ports: []corev1.EndpointPort{
					{
						Name:     "http",
						Port:     port,
						Protocol: corev1.ProtocolTCP,
					},
				},
			},
		},
	}

	existing := &corev1.Endpoints{}
	err := r.Get(ctx, types.NamespacedName{Name: model.Name, Namespace: model.Namespace}, existing)
	if k8serrors.IsNotFound(err) {
		log.Info("Creating runtime Endpoints", "name", model.Name, "podIP", podIP, "port", port)
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}

	// Update if subsets differ.
	if !apiequality.Semantic.DeepEqual(existing.Subsets, desired.Subsets) {
		existing.Subsets = desired.Subsets
		log.Info("Updating runtime Endpoints", "name", model.Name, "podIP", podIP)
		return r.Update(ctx, existing)
	}

	return nil
}

// clearStaleRuntimeEndpoints removes Endpoints subsets that point at any pod IP
// other than the current runtime pod. A runtime-served model can only be served
// from the current runtime pod, so any other address is a leftover from a former
// pod (restart / reschedule) that now routes to a dead IP. Subsets that already
// match currentPodIP are left untouched, so a transient health-check failure
// (which does not change the pod IP) never tears down a live endpoint. The
// caller's Ready path re-creates the correct Endpoints once the model is
// confirmed loaded on the current pod.
func (r *ModelReconciler) clearStaleRuntimeEndpoints(ctx context.Context, model *aiv1alpha2.Model, currentPodIP string) {
	log := log.FromContext(ctx)

	if currentPodIP == "" {
		return // Can't classify staleness without a current pod IP.
	}

	ep := &corev1.Endpoints{}
	if err := r.Get(ctx, types.NamespacedName{Name: model.Name, Namespace: model.Namespace}, ep); err != nil {
		return // Not found or error — nothing to clean up.
	}

	hasStale := false
	for _, ss := range ep.Subsets {
		for _, addr := range ss.Addresses {
			if addr.IP != currentPodIP {
				hasStale = true
			}
		}
	}
	if !hasStale {
		return
	}

	log.Info("Clearing stale runtime Endpoints pointing at a former runtime pod",
		"model", model.Name, "currentPodIP", currentPodIP)
	ep.Subsets = nil
	if err := r.Update(ctx, ep); err != nil {
		log.Error(err, "Failed to clear stale runtime endpoints", "model", model.Name)
	}
}

// removeRuntimeEndpoints clears the Endpoints subsets for a runtime-managed
// model so the proxy stops routing to it.
func (r *ModelReconciler) removeRuntimeEndpoints(ctx context.Context, model *aiv1alpha2.Model) {
	log := log.FromContext(ctx)

	ep := &corev1.Endpoints{}
	if err := r.Get(ctx, types.NamespacedName{Name: model.Name, Namespace: model.Namespace}, ep); err != nil {
		return // Not found or error — nothing to clean up.
	}

	if len(ep.Subsets) > 0 {
		ep.Subsets = nil
		if err := r.Update(ctx, ep); err != nil {
			log.Error(err, "Failed to clear runtime endpoints", "model", model.Name)
		}
	}
}

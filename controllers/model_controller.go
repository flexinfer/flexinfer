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
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/constants"
	"github.com/flexinfer/flexinfer/pkg/observability"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Error types for GPU detection

type noMatchingNodesError struct {
	reason string
	// gpuDegraded is set when at least one node matched the selector and
	// vendor but was excluded only because the node agent marked its GPU
	// degraded (flexinfer.ai/gpu.health). The Schedulable condition then
	// reports GPUDegraded instead of NoMatchingNodes.
	gpuDegraded bool
}

func (e *noMatchingNodesError) Error() string { return e.reason }

func isNoMatchingNodesError(err error) bool {
	var e *noMatchingNodesError
	return stderrors.As(err, &e)
}

// isGPUDegradedError reports whether a no-matching-nodes error was caused by
// the GPU health sentinel rather than by selectors or capacity.
func isGPUDegradedError(err error) bool {
	var e *noMatchingNodesError
	return stderrors.As(err, &e) && e.gpuDegraded
}

type ambiguousGPUVendorError struct {
	reason string
}

func (e *ambiguousGPUVendorError) Error() string { return e.reason }

func isAmbiguousGPUVendorError(err error) bool {
	var e *ambiguousGPUVendorError
	return stderrors.As(err, &e)
}

// ModelReconciler reconciles a Model object
type ModelReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	Recorder    record.EventRecorder
	APIReader   client.Reader
	GPUProfiles *GPUProfileReconciler
	// Runtime provides runtime pod discovery for direct model loading.
	// When non-nil and a runtime pod exists on the target node, models
	// are loaded via the runtime API instead of creating Deployments.
	Runtime *RuntimeReconciler
	// KubeClient is used for API calls the controller-runtime client does not
	// cover, notably pod log retrieval for loadingSubstage refinement. Optional:
	// when nil, log-based substage refinement is skipped and the controller
	// falls back to pod-container-state only.
	KubeClient kubernetes.Interface
	// ModelImagePullSecrets are applied to model pods created by the controller.
	// This keeps private backend images pullable without relying on manual
	// Deployment patches.
	ModelImagePullSecrets []corev1.LocalObjectReference
	// ServingDefaultPriorityClass is the PriorityClass every dedicated serving
	// pod gets unless the Model sets flexinfer.ai/serving-priority-class (any
	// value, including an explicit empty string, wins). Empty disables the
	// default. 2026-09-13 incident: the XTX Mills lane sat Pending on
	// "Insufficient cpu" behind priority-0 CI job pods with no preemption
	// victims because serving pods were priority 0 too.
	ServingDefaultPriorityClass string
	// ServingDefaultEphemeralStorage is the ephemeral-storage request added to
	// the serving container when the Model's resources.requests lacks one.
	// kubelet ranks pods that exceed their ephemeral-storage request first for
	// disk-pressure eviction, and a pod with no request exceeds it at the
	// first byte of logs — that is how CI job pods (5Gi request) outlived the
	// Mills workhorse on the 5930k on 2026-09-13. Nil disables the default.
	ServingDefaultEphemeralStorage *resource.Quantity
	// LocalCacheOnDelete is the default fate of a `strategy: Local` cache
	// directory when its Model is deleted: "retain" (empty, the historical
	// behavior) or "delete" (a one-shot Job on the node removes it). The Model
	// annotation flexinfer.ai/local-cache-on-delete overrides it. From
	// DEFAULT_LOCAL_CACHE_ON_DELETE; see model_cache_cleanup.go.
	LocalCacheOnDelete string
	// MaxConcurrentReconciles is the Model controller's worker count. Values
	// below 1 keep the single worker. Reconciles of different Models share no
	// unguarded state (see sharedGroupLocks for the one cross-Model write
	// sequence); the same Model is never reconciled twice at once.
	MaxConcurrentReconciles int

	mgr ctrl.Manager // set by SetupWithManager, used for startup sweep

	// sharedGroupLocks serializes the shared-GPU election per group
	// ("<namespace>/<group>" -> *sync.Mutex). Each member elects from the same
	// listed group state and writes only its own status, but it also rewrites
	// the active-services annotation on every member's Service; with several
	// workers, two members of one group would race those Updates (optimistic-
	// lock conflicts, or a stale election overwriting a fresh one). Holding the
	// group's lock keeps that sequence as ordered as the single worker did.
	sharedGroupLocks sync.Map

	// throttledEventLastEmit throttles per-reconcile warning events that restate
	// a static spec or profile property (VRAMPressure, ExperimentalGPUSupport)
	// to one per model per reason per cooldown; re-emitting them on every
	// reconcile is pure noise. Keyed by "<reason>/<model UID>" -> time.Time of
	// last emit.
	throttledEventLastEmit  sync.Map
	engineStallObservations sync.Map

	// runtimeCrashRecords counts consecutive backend exits per runtime-served
	// Model (types.NamespacedName -> runtimeCrashRecord); see
	// model_runtime_crash.go.
	runtimeCrashRecords sync.Map
}

// vramPressureEventCooldown is the minimum interval between VRAMPressure warning
// events for a given model. The condition is static (estimate vs capacity), so a
// generous cooldown keeps the event visible without flooding the event stream.
const vramPressureEventCooldown = 10 * time.Minute

// experimentalGPUSupportEventCooldown is the same window for the
// ExperimentalGPUSupport warning, which restates the backend/arch support level
// of the resolved image (2,600 events per lane per day before the throttle).
const experimentalGPUSupportEventCooldown = vramPressureEventCooldown

//+kubebuilder:rbac:groups=ai.flexinfer,resources=models,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=ai.flexinfer,resources=models/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=ai.flexinfer,resources=models/finalizers,verbs=update
//+kubebuilder:rbac:groups=ai.flexinfer,resources=gpuleases,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=ai.flexinfer,resources=gpuleases/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=delete;deletecollection
//+kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// Reconcile is the main reconciliation loop for Model resources.
func (r *ModelReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx, recordErr, endSpan := observability.StartReconcileSpan(ctx, "model", req.Namespace, req.Name)
	defer endSpan()

	log := log.FromContext(ctx)

	// Fetch the Model instance
	model := &aiv1alpha2.Model{}
	err := r.Get(ctx, req.NamespacedName, model)
	if err != nil {
		if errors.IsNotFound(err) {
			log.Info("Model resource not found, ignoring since object must be deleted")
			return ctrl.Result{}, nil
		}
		recordErr(err)
		log.Error(err, "Failed to get Model")
		return ctrl.Result{}, err
	}
	// Remember the status as read: every status writer below compares against
	// it (persistStatus) and skips the write when this pass changed nothing.
	ctx = withObservedStatus(ctx, model)

	// Handle finalizer
	if model.DeletionTimestamp.IsZero() {
		if !slices.Contains(model.GetFinalizers(), aiv1alpha2.ModelFinalizer) {
			model.SetFinalizers(append(model.GetFinalizers(), aiv1alpha2.ModelFinalizer))
			if err := r.Update(ctx, model); err != nil {
				log.Error(err, "Failed to add finalizer")
				return ctrl.Result{}, err
			}
			return ctrl.Result{Requeue: true}, nil
		}
	} else {
		// Object is being deleted
		if slices.Contains(model.GetFinalizers(), aiv1alpha2.ModelFinalizer) {
			// The runtime pod outlives the Model: unload it there first.
			if r.releaseDeletedModel(ctx, model) {
				return ctrl.Result{RequeueAfter: requeueShort}, nil
			}
			r.runtimeCrashRecords.Delete(runtimeCrashKey(model))
			if err := r.cleanupModel(ctx, model); err != nil {
				log.Error(err, "Failed to cleanup Model resources")
				return ctrl.Result{}, err
			}
			model.SetFinalizers(slices.DeleteFunc(model.GetFinalizers(), func(v string) bool { return v == aiv1alpha2.ModelFinalizer }))
			if err := r.Update(ctx, model); err != nil {
				log.Error(err, "Failed to remove finalizer")
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Validate backend
	b, ok := backend.Get(model.Spec.Backend)
	if !ok {
		err := fmt.Errorf("%w: %s", backend.ErrUnknownBackend, model.Spec.Backend)
		log.Error(err, "Backend validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
		return ctrl.Result{}, r.updatePhase(ctx, model, aiv1alpha2.ModelPhaseFailed)
	}

	// Observe before deployment rendering, so a GPU failure latch cannot be
	// overwritten by the ordinary replica/status reconciliation.
	if handled, err := r.observeEngineStall(ctx, model, time.Now(), readEngineStallMetrics); handled || err != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, err
	}

	// Check for litellm alias conflicts across all models in the namespace.
	// This is a warning condition, not a blocker — the model still reconciles.
	r.checkAliasConflicts(ctx, model)

	// Surface (without deleting) any cache Jobs left from a superseded spec
	// generation. Best-effort: never blocks reconcile.
	observeStaleGenerationJobs(ctx, r.Client, "Model", model.Namespace, model.Name, model.UID, model.Generation, LabelModel)

	// A Model recreated under a deleted Model's name keeps that Local cache:
	// cancel a cleanup Job the deletion left behind that has not run yet.
	r.cancelPendingLocalCacheCleanup(ctx, model)

	// Adopt an explicit activation request before deciding replicas, and persist
	// it immediately: the recorded timestamp is what stops the same annotation
	// from re-waking the model every time the idle timer reaps it. This writes
	// only when a strictly newer request arrives, so it stays out of the hot loop.
	if adoptActivationRequest(model) {
		if err := r.persistStatus(ctx, model); err != nil {
			log.Error(err, "Failed to record activation request")
			return ctrl.Result{}, err
		}
		r.Recorder.Eventf(model, corev1.EventTypeNormal, "ActivationRequested",
			"Honoring activation request %s; holding warm for %s",
			model.Status.ActivationRequestedAt.Format(time.RFC3339), activationDemandWindow)
	}

	desiredReplicas := r.desiredReplicasForContext(ctx, model, b)
	desiredReplicas = applyPromotionGate(model, desiredReplicas)
	requeueAfter := requeueLong

	// Initialize status based on desired state.
	if model.Status.Phase == "" {
		phase := aiv1alpha2.ModelPhasePending
		if desiredReplicas == 0 {
			phase = aiv1alpha2.ModelPhaseIdle
		}
		if err := r.updatePhase(ctx, model, phase); err != nil {
			log.Error(err, "Failed to update initial status")
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Handle shared GPU scheduling
	if model.Spec.IsShared() {
		result, err := r.handleSharedGPU(ctx, model)
		if err != nil {
			log.Error(err, "Failed to handle shared GPU scheduling")
			return result, err
		}
		// Continue reconciliation even if queued/preempted; desiredReplicas will keep it at 0.
		desiredReplicas = r.desiredReplicasForContext(ctx, model, b)
		desiredReplicas = applyPromotionGate(model, desiredReplicas)
		if result.Requeue {
			return result, nil
		}
		if result.RequeueAfter > 0 && result.RequeueAfter < requeueAfter {
			requeueAfter = result.RequeueAfter
		}
	}

	// A release takes effect when its grace ends; come back then rather than
	// on the next periodic pass.
	if wait := releaseGraceRemaining(model, time.Now()); wait > 0 && wait+time.Second < requeueAfter {
		requeueAfter = wait + time.Second
	}

	// Detect GPU info from node
	gpuVendor, gpuArch, err := r.detectGPU(ctx, model)
	if err != nil {
		log.Error(err, "Failed to detect GPU")
		r.Recorder.Event(model, corev1.EventTypeWarning, "GPUDetectionFailed", err.Error())
		if isNoMatchingNodesError(err) {
			if parkErr := r.parkStaleDeployment(ctx, model, isGPUDegradedError(err)); parkErr != nil {
				log.Error(parkErr, "Failed to park stale Deployment")
				return ctrl.Result{}, parkErr
			}
			reason := aiv1alpha2.ReasonNoMatchingNodes
			if isGPUDegradedError(err) {
				// The node agent's sentinel took the card out (PCIe link down,
				// SMU unresponsive, hung tools). Parking here is what the
				// operator used to do by hand with an offline hostname
				// selector; the node watch re-reconciles when the label clears.
				reason = aiv1alpha2.ReasonGPUDegraded
				r.Recorder.Event(model, corev1.EventTypeWarning, "GPUDegraded", err.Error())
			}
			setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, reason, err.Error())
			model.Status.Phase = aiv1alpha2.ModelPhaseFailed
			if err := r.persistStatus(ctx, model); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		if isAmbiguousGPUVendorError(err) {
			setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonAmbiguousGPUVendor, err.Error())
			model.Status.Phase = aiv1alpha2.ModelPhaseFailed
			if err := r.persistStatus(ctx, model); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		return ctrl.Result{}, err
	}

	// Validate backend against selected vendor (especially CPU-only mode).
	if !b.SupportsGPUVendor(gpuVendor) {
		err := fmt.Errorf("backend %q does not support vendor %q", b.Name(), gpuVendor)
		log.Error(err, "Backend vendor validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonBackendUnsupported, err.Error())
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return ctrl.Result{}, r.persistStatus(ctx, model)
	}

	// Validate per-Model env (spec.config.env) before anything renders it.
	if _, err := backend.ModelEnvVars(model.Spec.GetConfigMap()); err != nil {
		log.Error(err, "Model env validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonConfigInvalid, err.Error())
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return ctrl.Result{}, r.persistStatus(ctx, model)
	}
	if validate := vllmConfigValidator(b.Name()); validate != nil {
		if err := validate(model.Spec.GetConfigMap()); err != nil {
			log.Error(err, "vLLM config validation failed")
			r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
			setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonConfigInvalid, err.Error())
			model.Status.Phase = aiv1alpha2.ModelPhaseFailed
			return ctrl.Result{}, r.persistStatus(ctx, model)
		}
	}

	// Validate backend against selected GPU arch (e.g., vLLM does not support Maxwell).
	if err := r.validateBackendGPUCompatibility(model, b, gpuVendor, gpuArch); err != nil {
		log.Error(err, "Backend GPU compatibility validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonBackendUnsupported, err.Error())
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return ctrl.Result{}, r.persistStatus(ctx, model)
	}

	// Backends served only behind a GPUProfile certificate (pyannote, D5-a)
	// are refused on a profile whose runtime image is not certified for them.
	certificate := r.backendCertificateDecisionFor(model, b, gpuArch)
	applyBackendCertificateCondition(model, certificate)
	if certificate.Required && !certificate.Certified {
		log.Info("Backend certificate gate refused the Model", "backend", b.Name(), "reason", certificate.Reason, "message", certificate.Message)
		r.Recorder.Event(model, corev1.EventTypeWarning, certificate.Reason, certificate.Message)
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, certificate.Reason, certificate.Message)
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return ctrl.Result{}, r.persistStatus(ctx, model)
	}

	// Validate VRAM fit if the model declares an estimate.
	if err := r.validateVRAMFit(model, b, gpuArch); err != nil {
		log.Error(err, "VRAM fit validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, "VRAMInsufficient", err.Error())
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonVRAMInsufficient, err.Error())
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return r.persistRefusedFit(ctx, model)
	}
	// Same for the hardware compute-queue budget (GPUProfile maxHWQueues).
	if err := r.validateHWQueueFit(model, gpuVendor, gpuArch); err != nil {
		log.Error(err, "Hardware queue fit validation failed")
		r.Recorder.Event(model, corev1.EventTypeWarning, aiv1alpha2.ReasonHWQueuesInsufficient, err.Error())
		setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonHWQueuesInsufficient, err.Error())
		model.Status.Phase = aiv1alpha2.ModelPhaseFailed
		return r.persistRefusedFit(ctx, model)
	}

	// Emit informational events for experimental opt-ins (vLLM V1 engine, flash attention).
	if b.Name() == backend.NameVLLM || b.Name() == backend.NameVLLMOmni {
		r.emitVLLMOptInEvents(model)
	}

	// Backend-specific validation: llama.cpp needs an actual GGUF file path.
	if b.Name() == backend.NameLlamaCpp {
		if strings.HasPrefix(model.Spec.Source, "ollama://") {
			err := fmt.Errorf("llamacpp backend does not support ollama:// sources; use HF:// (with config.ggufFile), pvc://, or file:// instead")
			log.Error(err, "Backend source validation failed")
			r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
			setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonBackendUnsupported, err.Error())
			model.Status.Phase = aiv1alpha2.ModelPhaseFailed
			return ctrl.Result{}, r.persistStatus(ctx, model)
		}
		if strings.HasPrefix(model.Spec.Source, "HF://") {
			cfg := model.Spec.GetConfigMap()
			ggufFile := ""
			if cfg != nil {
				if v, ok := cfg["ggufFile"]; ok {
					if s, ok := v.(string); ok {
						ggufFile = s
					}
				}
				if strings.TrimSpace(ggufFile) == "" {
					if v, ok := cfg["modelFile"]; ok {
						if s, ok := v.(string); ok {
							ggufFile = s
						}
					}
				}
			}
			ggufFile = strings.TrimSpace(ggufFile)
			if ggufFile == "" {
				err := fmt.Errorf("llamacpp with HF:// source requires spec.config.ggufFile (a .gguf filename within the repo)")
				log.Error(err, "Backend source validation failed")
				r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
				setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonBackendUnsupported, err.Error())
				model.Status.Phase = aiv1alpha2.ModelPhaseFailed
				return ctrl.Result{}, r.persistStatus(ctx, model)
			}
			if !strings.HasSuffix(strings.ToLower(ggufFile), ".gguf") {
				err := fmt.Errorf("spec.config.ggufFile must end with .gguf (got %q)", ggufFile)
				log.Error(err, "Backend source validation failed")
				r.Recorder.Event(model, corev1.EventTypeWarning, "ValidationFailed", err.Error())
				setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, false, aiv1alpha2.ReasonBackendUnsupported, err.Error())
				model.Status.Phase = aiv1alpha2.ModelPhaseFailed
				return ctrl.Result{}, r.persistStatus(ctx, model)
			}
		}
	}

	// GPU detection succeeded - model is schedulable
	setModelCondition(model, aiv1alpha2.ConditionModelSchedulable, true, aiv1alpha2.ReasonSchedulable, "Model can be scheduled on available nodes")

	// D4: report whether a structured-output opt-in is certified for this
	// arch and image. ensureDeployment re-evaluates on the fresh spec before
	// rendering; an uncertified opt-in renders nothing and never blocks.
	applyStructuredOutputCondition(model, r.structuredOutputDecisionFor(model, b, gpuVendor, gpuArch))

	// Persist a gate outcome that moved (a refusal cleared by a restored
	// certificate or a recovered GPU, a certificate condition flipped) before
	// anything else writes. The cache staging path patches status against a
	// copy taken after these edits and decodes the server's reply into model,
	// which would drop them, and the later writers compare against snapshots
	// that already include them; without this write the Model can leave Failed
	// while Schedulable stays False with the old refusal message.
	if observedStatusFrom(ctx).conditionsChanged(model,
		aiv1alpha2.ConditionModelSchedulable,
		aiv1alpha2.ConditionBackendCertificate,
		aiv1alpha2.ConditionStructuredOutput) {
		if err := r.persistStatus(ctx, model); err != nil {
			log.Error(err, "Failed to persist scheduling gate conditions")
			return ctrl.Result{}, err
		}
	}

	// Ensure Service exists early (needed for stable endpoints even while cache is warming).
	if err := r.ensureService(ctx, model, b); err != nil {
		log.Error(err, "Failed to ensure Service")
		return ctrl.Result{}, err
	}

	// Ensure cache resources exist (PVC provisioning) before creating the Deployment.
	cacheReady, err := r.ensureCache(ctx, model, b)
	if err != nil {
		log.Error(err, "Failed to ensure cache resources")
		r.Recorder.Event(model, corev1.EventTypeWarning, "CacheFailed", err.Error())
		return ctrl.Result{}, err
	}

	// Gate activation on cache readiness: keep replicas at 0 while a prefetch job is running/failed.
	if !cacheReady {
		now := time.Now()
		preserveActiveShared := preserveActiveSharedLoadingDuringCacheRefresh(model, now)
		if !preserveActiveShared && activeSharedModelWithinActivationWindow(model, now) {
			hasPod, err := r.hasActiveModelPod(ctx, model)
			if err != nil {
				return ctrl.Result{}, err
			}
			preserveActiveShared = hasPod
		}
		if preserveActiveShared {
			if desiredReplicas < 1 {
				desiredReplicas = 1
			}
			log.Info("Preserving active shared-GPU model during cache refresh",
				"model", model.Name,
				"phase", model.Status.Phase,
				"sharedGroup", model.Status.SharedGroup.GroupName,
			)
		} else {
			desiredReplicas = 0
		}
		if desiredReplicas == 0 && model.Status.Phase != aiv1alpha2.ModelPhasePreempted && model.Status.Phase != aiv1alpha2.ModelPhaseFailed {
			if err := r.updatePhase(ctx, model, aiv1alpha2.ModelPhasePending); err != nil {
				// Non-fatal: this is a best-effort status update while cache warms.
				log.Error(err, "Failed to update Model phase to Pending while cache is warming")
			}
		}
	}

	// Check if a persistent runtime exists on the target node.
	// If so, manage the model via the runtime API instead of creating a Deployment.
	// The runtime pod already holds the GPU device, so Deployment creation is skipped.
	if r.Runtime != nil {
		var runtimeProfile *aiv1alpha2.GPUProfileSpec
		if r.GPUProfiles != nil {
			if profile, ok := r.GPUProfiles.Lookup(gpuArch); ok {
				runtimeProfile = profile
			}
		}
		ok, reason := pkgrt.DirectRuntimeLoadEligibility(model, b.Name(), runtimeProfile)
		launchOverride, overrideErr := r.syncRuntimeLaunchOverride(ctx, model)
		if overrideErr != nil {
			return ctrl.Result{}, overrideErr
		}
		if !ok {
			log.V(1).Info("Skipping runtime-managed flow for model", "reason", reason)
			// A model that was previously runtime-managed may opt into a newer,
			// model-specific image with dedicatedDeployment, or gain a launch
			// override the runtime cannot carry. Unload that same model from the
			// persistent runtime before creating the Deployment; otherwise both
			// processes race for the GPU and the Deployment crash-loops with
			// almost no free VRAM.
			if model.Spec.ConfigBool("dedicatedDeployment", false) || launchOverride {
				runtimeEndpoint, err := r.Runtime.FindRuntimeForNode(ctx, model.Namespace, model.Spec.NodeSelector)
				if err != nil {
					return ctrl.Result{}, fmt.Errorf("discovering runtime for dedicated deployment handoff: %w", err)
				}
				if runtimeEndpoint != nil && runtimeEndpoint.CanAcceptLoad() {
					unloaded, err := r.unloadRuntimeModel(ctx, model, runtimeEndpoint)
					if err != nil {
						return ctrl.Result{}, fmt.Errorf("preparing dedicated deployment handoff: %w", err)
					}
					if unloaded {
						log.Info("Unloaded runtime-managed model before dedicated Deployment handoff",
							"model", model.Name,
							"runtimePod", runtimeEndpoint.PodName,
						)
						r.removeRuntimeEndpoints(ctx, model)
						return ctrl.Result{RequeueAfter: requeueShort}, nil
					}
				}
			}
		} else {
			runtimeEndpoint, err := r.Runtime.FindRuntimeForNode(ctx, model.Namespace, model.Spec.NodeSelector)
			if err != nil {
				log.V(1).Info("Runtime discovery failed, falling back to Deployment", "error", err)
			}
			if runtimeEndpoint != nil {
				if runtimeEndpoint.CanAcceptLoad() {
					return r.reconcileViaRuntime(ctx, model, b, gpuVendor, gpuArch, runtimeEndpoint, desiredReplicas, cacheReady, requeueAfter)
				}
				// Runtime pod exists but isn't ready yet (starting up). Wait instead
				// of falling back to Deployment, which would claim the GPU and prevent
				// the runtime pod from scheduling (deadlock).
				log.Info("Runtime pod exists but not ready, waiting for it to start",
					"model", model.Name,
					"runtimePod", runtimeEndpoint.PodName,
				)
				return ctrl.Result{RequeueAfter: requeueMedium}, nil
			}
		}
	}

	// No runtime available — use Deployment-based flow.
	// Skip deployment creation for idle models with zero desired replicas.
	// These are typically shared-group models where the runtime detection is
	// intermittent (cache timing). Creating a 0-replica deployment only causes
	// a flip-flop: the runtime path deletes it on the next reconcile.
	if desiredReplicas == 0 && model.Status.Phase == aiv1alpha2.ModelPhaseIdle {
		steady, err := r.steadyIdleDeployment(ctx, model)
		if err != nil {
			return ctrl.Result{}, err
		}
		if steady {
			// A parked Deployment already at zero needs no template render or
			// status write. Activation renders the current Model spec before it
			// scales up, so keeping an unused template hot is unnecessary and can
			// monopolize the single reconcile worker when child events are noisy.
			//
			// Managed metadata is the exception: litellm's manager reads the
			// advertisement annotations (aliases, service-labels) off the
			// Deployment even while the lane is parked, so a spec edit must
			// converge them here — without it, a removed serviceLabel stays
			// advertised until the next activation.
			if err := r.syncParkedDeploymentAnnotations(ctx, model, b); err != nil {
				log.Error(err, "Failed to converge annotations on parked Deployment")
				return ctrl.Result{}, err
			}
			// A parked lane wakes on events, not on this timer: demand is the
			// proxy's lastActiveTime stamp or an activation annotation (both
			// admitted by the Model watch for a non-Ready model), a shared-group
			// promotion arrives through the sibling watch and the Service
			// annotation sync, and spec edits bump the generation. The periodic
			// pass only re-checks the time-based inputs, so it runs at the
			// reconcile's own cadence (requeueLong, or requeueFast while a
			// shared-group transition is in flight) instead of every 10 s — with
			// 14 parked lanes the 10 s poll alone was 1.4 reconciles/s.
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		exists, err := r.deploymentExists(ctx, model)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !exists {
			return ctrl.Result{RequeueAfter: requeueAfter}, nil
		}
		log.V(1).Info("Scaling idle Deployment to zero", "model", model.Name)
	}

	// Restore Service selector if it was cleared during runtime management.
	if err := r.restoreServiceSelector(ctx, model); err != nil {
		log.Error(err, "Failed to restore Service selector")
		return ctrl.Result{}, err
	}
	// Ensure Deployment exists with correct spec
	if err := r.ensureDeployment(ctx, model, b, gpuVendor, gpuArch, desiredReplicas); err != nil {
		log.Error(err, "Failed to ensure Deployment")
		return ctrl.Result{}, err
	}

	// Update status based on deployment state
	if err := r.updateStatusFromDeployment(ctx, model); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	// Reconcile KV-cache pressure if the model is running and has a KVCache policy.
	if model.Status.Phase == aiv1alpha2.ModelPhaseReady {
		r.reconcileKVCachePressure(ctx, model)
	}
	// Best-effort cleanup: prune old failed pods from this model's ReplicaSet so
	// operational status stays readable after transient device/plugin failures.
	if err := r.pruneFailedModelPods(ctx, model); err != nil {
		log.Error(err, "Failed to prune old failed model pods")
	}

	if model.Spec.Backend == backend.NameVLLM && requeueAfter > 30*time.Second {
		requeueAfter = 30 * time.Second
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *ModelReconciler) deploymentExists(ctx context.Context, model *aiv1alpha2.Model) (bool, error) {
	deployment := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKey{Name: model.Name, Namespace: model.Namespace}, deployment); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// parkStaleDeployment scales an existing Deployment to zero when the Model no
// longer matches any GPU node AND the Deployment was rendered for a node
// selector the Model no longer declares. The reconcile returns before
// ensureDeployment on NoMatchingNodes, so without this the Deployment rendered
// for the previous selector keeps running: its pod stays bound to the old
// node, holds that node's device-plugin GPU slots, and is recreated with the
// stale template after every node reboot. Observed 2026-10-21 on
// qwen38-27b-xtx-warm-canary: the selector was parked on 2026-10-10 to a
// hostname no node carries, yet a pod with the old selector landed on
// cblevins-7900xtx after its reboot and sat in ImagePullBackOff holding both
// amd.com/gpu slots for 24 h.
//
// A Deployment whose selector still matches the Model's is left alone: that
// is the "every matching node is NotReady" case, and killing a warm pod during
// a kubelet blip would turn a transient outage into a cold start.
//
// gpuDegraded is the exception: every matching node carries the GPU health
// sentinel's degraded label, so the pod cannot serve, and the card only
// recovers through a host power cycle. The reconcile returns before
// ensureDeployment while the lane is parked, so the rendered template goes
// stale: a spec change made during the outage never reaches it, and after the
// power cycle kubelet restarts the old pod on the recovering card. Observed
// 2026-11-23 on qwen38-27b-xtx-warm-canary: a revert of the dot2 GEMM merged
// while the card was down, yet the dot2 pod (replicas 1) came back with the
// host and the card dropped again 3m14s into its warmup. At zero, the release
// reconcile (the node watch fires when the label clears) renders the current
// spec with the desired replicas through ensureDeployment.
func (r *ModelReconciler) parkStaleDeployment(ctx context.Context, model *aiv1alpha2.Model, gpuDegraded bool) error {
	deployment := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(model), deployment); err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0 {
		return nil
	}
	reason := "its GPU is degraded (flexinfer.ai/gpu.health); the release renders the current spec"
	if !gpuDegraded {
		if !nodeSelectorStale(model.Spec.NodeSelector, deployment.Spec.Template.Spec.NodeSelector) {
			return nil
		}
		reason = "it was rendered for a node selector the Model no longer declares"
	}
	zero := int32(0)
	deployment.Spec.Replicas = &zero
	if err := r.Update(ctx, deployment); err != nil {
		return err
	}
	r.Recorder.Eventf(model, corev1.EventTypeNormal, "DeploymentParked",
		"Scaled Deployment %s to 0: %s", deployment.Name, reason)
	return nil
}

// nodeSelectorStale reports whether a rendered pod template's node selector
// disagrees with the Model's declared selector on any key the Model declares.
// Keys the controller adds on top of the declared selector are ignored.
func nodeSelectorStale(declared, rendered map[string]string) bool {
	for key, want := range declared {
		if got, ok := rendered[key]; !ok || got != want {
			return true
		}
	}
	return false
}

func (r *ModelReconciler) hasActiveModelPod(ctx context.Context, model *aiv1alpha2.Model) (bool, error) {
	podList := &corev1.PodList{}
	if err := r.List(ctx, podList, client.InNamespace(model.Namespace), client.MatchingLabels(r.selectorLabelsForModel(model))); err != nil {
		return false, err
	}

	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.DeletionTimestamp != nil || strings.Contains(pod.Name, "-cache-") {
			continue
		}
		if pod.Status.Phase == corev1.PodPending || pod.Status.Phase == corev1.PodRunning {
			return true, nil
		}
	}
	return false, nil
}

// pruneFailedModelPods removes old failed pods for this model to keep
// operational status readable after transient device/plugin failures.
func (r *ModelReconciler) pruneFailedModelPods(ctx context.Context, model *aiv1alpha2.Model) error {
	podList := &corev1.PodList{}
	if err := r.List(ctx, podList, client.InNamespace(model.Namespace), client.MatchingLabels(r.selectorLabelsForModel(model))); err != nil {
		return err
	}

	cutoff := time.Now().Add(-failedPodCutoff)
	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodFailed {
			continue
		}
		if pod.CreationTimestamp.Time.After(cutoff) {
			continue
		}
		if err := r.Delete(ctx, pod, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil && !errors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ModelReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.mgr = mgr

	return ctrl.NewControllerManagedBy(mgr).
		For(&aiv1alpha2.Model{}, builder.WithPredicates(modelMeaningfulChange)).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}, builder.WithPredicates(serviceMeaningfulChange)).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&batchv1.Job{}).
		Watches(&corev1.Pod{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForRuntimePod),
			builder.WithPredicates(runtimePodMeaningfulChange)).
		Watches(&aiv1alpha2.Model{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForSharedGroupSiblings),
			builder.WithPredicates(sharedSiblingMeaningfulChange)).
		Watches(&aiv1alpha2.GPULease{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForGPULeaseGroup)).
		Watches(&aiv1alpha2.GPUProfile{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForGPUProfileModels),
			builder.WithPredicates(gpuProfileModelInputChange)).
		Watches(&aiv1alpha2.GamingSession{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForGamingSessionModels)).
		Watches(&aiv1alpha2.LoRAAdapter{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForLoRAAdapterModel)).
		Watches(&corev1.Node{},
			handler.EnqueueRequestsFromMapFunc(r.requestsForNodeGPUHealth),
			builder.WithPredicates(nodeGPUHealthChange)).
		WithOptions(controller.Options{MaxConcurrentReconciles: modelControllerWorkers(r.MaxConcurrentReconciles)}).
		Complete(r)
}

// modelControllerWorkers clamps the configured Model controller worker count
// to at least one.
func modelControllerWorkers(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

// lockSharedGroup takes the shared-GPU election lock for one group and
// returns its release.
func (r *ModelReconciler) lockSharedGroup(namespace, group string) func() {
	v, _ := r.sharedGroupLocks.LoadOrStore(namespace+"/"+group, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// nodeGPUHealthChange admits only Node events in which the agent's GPU health
// label flipped. Nodes emit a status heartbeat every few seconds; without this
// predicate the watch would re-enqueue every GPU Model on each heartbeat.
var nodeGPUHealthChange = predicate.Funcs{
	CreateFunc: func(event.CreateEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectOld.GetLabels()[constants.NodeLabelGPUHealth] != e.ObjectNew.GetLabels()[constants.NodeLabelGPUHealth]
	},
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
}

// requestsForNodeGPUHealth fans a GPU health transition on a node out to
// every GPU Model, so a lane pinned to a card that just went degraded is
// parked within one reconcile (Schedulable=False/GPUDegraded, proxy fast-fail)
// and a lane parked that way is released as soon as the agent clears the
// label, instead of waiting for the next periodic requeue.
func (r *ModelReconciler) requestsForNodeGPUHealth(ctx context.Context, obj client.Object) []ctrl.Request {
	node, ok := obj.(*corev1.Node)
	if !ok || node == nil {
		return nil
	}
	log := log.FromContext(ctx)
	models := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, models); err != nil {
		log.Error(err, "Failed to list models for node GPU health event", "node", node.Name)
		return nil
	}
	requests := make([]ctrl.Request, 0, len(models.Items))
	for i := range models.Items {
		m := &models.Items[i]
		if m.Spec.GetGPUCount() == 0 || m.Spec.GetGPUVendor() == aiv1alpha2.GPUVendorCPU {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(m)})
	}
	log.Info("Node GPU health change fan-out to GPU models",
		"node", node.Name, "health", node.Labels[constants.NodeLabelGPUHealth], "models", len(requests))
	return requests
}

// steadyIdleDeployment reports whether a parked Model already has a zero-scale
// Deployment. Such a deployment is quiescent until demand returns, and its
// template can be rendered from the current Model spec as part of scale-up.
func (r *ModelReconciler) steadyIdleDeployment(ctx context.Context, model *aiv1alpha2.Model) (bool, error) {
	deployment := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(model), deployment); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0, nil
}

// runtimePodMeaningfulChange admits Pod events that can change a
// runtime-served Model's reconcile outcome and drops the high-frequency
// status-only churn a healthy runtime pod emits (probe results, metrics,
// kubelet status resyncs, periodic informer relists).
//
// This watch fans a single Pod event out to EVERY Model the pod serves (see
// requestsForRuntimePod). A multi-model runtime pod (e.g. the gfx906 embedding
// plane: bge + reranker + gte as subprocesses of one pod) therefore amplifies
// each unfiltered heartbeat into N reconcile requests — enough to saturate the
// work queue at several reconciles/sec and starve unrelated Models (a 35B on a
// sibling card) of their reconcile turn. The reconcile only reads the pod's IP,
// phase, and readiness, so re-enqueue solely on those (plus create/delete);
// model-internal health is still caught by the periodic requeue and the runtime
// health-check HTTP probe. Mirrors the predicate discipline already applied to
// the sibling and GPUProfile watches.
var runtimePodMeaningfulChange = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return true },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldPod, ok1 := e.ObjectOld.(*corev1.Pod)
		newPod, ok2 := e.ObjectNew.(*corev1.Pod)
		if !ok1 || !ok2 {
			return true // unexpected types — admit rather than risk missing a change
		}
		if oldPod.Status.PodIP != newPod.Status.PodIP {
			return true
		}
		if oldPod.Status.Phase != newPod.Status.Phase {
			return true
		}
		if isPodReady(oldPod) != isPodReady(newPod) {
			return true
		}
		return (oldPod.DeletionTimestamp == nil) != (newPod.DeletionTimestamp == nil)
	},
}

// serviceMeaningfulChange admits Service events that can change a Model's
// reconcile outcome and drops the metadata-only churn an idempotent Service
// write must not trigger (resourceVersion bumps, managedFields time updates,
// status-only writes). Without this, any no-op Service Update re-enqueues the
// owning Model via the Owns(&Service{}) watch; for the multi-model gfx906
// embedding plane (bge-large + bge-reranker + gemma4-e4b co-Active on one card)
// that amplified a port flap into a ~10-write/sec hot reconcile loop. The
// reconcile only acts on the Service's Spec (ports/selector/type) and the
// managed Labels/Annotations, so re-enqueue solely on those (plus create/delete).
// Mirrors the predicate discipline applied to the runtime-pod, sibling, and
// GPUProfile watches.
var serviceMeaningfulChange = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return true },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldSvc, ok1 := e.ObjectOld.(*corev1.Service)
		newSvc, ok2 := e.ObjectNew.(*corev1.Service)
		if !ok1 || !ok2 {
			return true // unexpected types — admit rather than risk missing a change
		}
		if !apiequality.Semantic.DeepEqual(oldSvc.Spec, newSvc.Spec) {
			return true
		}
		if !apiequality.Semantic.DeepEqual(oldSvc.Labels, newSvc.Labels) {
			return true
		}
		return !apiequality.Semantic.DeepEqual(oldSvc.Annotations, newSvc.Annotations)
	},
}

// gpuProfileModelInputChange admits GPUProfile events that can alter Model
// reconcile outcomes: profile creation, spec edits (generation bumps), and
// edits to the annotations the Model reconcile reads (see
// gpuProfileModelInputAnnotations).
//
// The annotation half matters because backend certificates live on
// annotations, and an annotation-only edit does not bump generation. A
// certificate refusal fails the Model and returns without a requeue, so
// before this predicate looked at annotations a certificate restored after a
// removal left the Model Failed until something else touched it.
//
// Status-only updates (e.g. the GPUProfileReconciler's own Cached/LastCached
// writes) bump resourceVersion but neither generation nor annotations, and
// metadata churn from Flux or kubectl (last-applied-configuration, managed
// fields, labels) changes nothing the reconcile reads; neither fans out.
// Delete is dropped: the map function primes the profile cache with the
// observed object, and priming a deleted profile would race the cache
// removal in GPUProfileReconciler.Reconcile; Models pick up arch defaults on
// their next natural reconcile instead.
var gpuProfileModelInputChange = predicate.Funcs{
	CreateFunc: func(event.CreateEvent) bool { return true },
	UpdateFunc: func(e event.UpdateEvent) bool {
		if e.ObjectOld == nil || e.ObjectNew == nil {
			return true // admit rather than risk missing a change
		}
		if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
			return true
		}
		return !maps.Equal(gpuProfileModelInputAnnotations(e.ObjectOld), gpuProfileModelInputAnnotations(e.ObjectNew))
	},
	DeleteFunc:  func(event.DeleteEvent) bool { return false },
	GenericFunc: func(event.GenericEvent) bool { return false },
}

// gpuProfileModelInputAnnotationPrefixes are the GPUProfile annotation
// families the Model reconcile reads through GPUProfileReconciler.LookupProfile:
//
//   - backend capability certificates (flexinfer.ai/backend-certificate-*):
//     the pyannote backend gate (evaluateBackendCertificate), the llama.cpp
//     opt-in gate (validateLlamaCppFeatureCertificates, at reconcile and again
//     at render), and the vLLM structured-output gate (evaluateStructuredOutput,
//     which decides whether --structured-outputs-config renders);
//   - backend canary markers (flexinfer.ai/backend-canary-*): read by
//     validateBackendGPUCompatibility for its BackendCanary event.
//
// No GPUProfile label feeds a Model reconcile. Everything else the reconcile
// reads from a profile is spec, covered by the generation check.
var gpuProfileModelInputAnnotationPrefixes = []string{
	aiv1alpha2.BackendCertificateAnnotationPrefix,
	aiv1alpha2.BackendCanaryAnnotationPrefix,
}

// gpuProfileModelInputAnnotations returns the subset of obj's annotations in
// gpuProfileModelInputAnnotationPrefixes, or nil when there are none.
func gpuProfileModelInputAnnotations(obj client.Object) map[string]string {
	var out map[string]string
	for k, v := range obj.GetAnnotations() {
		for _, prefix := range gpuProfileModelInputAnnotationPrefixes {
			if strings.HasPrefix(k, prefix) {
				if out == nil {
					out = map[string]string{}
				}
				out[k] = v
				break
			}
		}
	}
	return out
}

// Start implements manager.Runnable. It performs a one-time sweep after the
// informer cache is synced, re-enqueuing any Model in a non-terminal state
// (empty Phase, Loading, or Pending) that may have lost its requeue timer
// during a controller restart. Brand-new Models created while no controller
// is leader have an empty Phase and were previously skipped by this sweep,
// leaving them invisible to the reconciler until a manual annotation touch.
func (r *ModelReconciler) Start(ctx context.Context) error {
	// Wait for the cache to be synced before listing models.
	if !r.mgr.GetCache().WaitForCacheSync(ctx) {
		return fmt.Errorf("cache sync failed during startup sweep")
	}

	log := log.FromContext(ctx).WithName("startup-sweep")
	log.Info("Running startup reconcile sweep for models in non-terminal states")

	var models aiv1alpha2.ModelList
	if err := r.List(ctx, &models); err != nil {
		log.Error(err, "Failed to list models during startup sweep")
		return nil // non-fatal: controller still runs, models just won't be re-enqueued
	}

	poked := 0
	for i := range models.Items {
		m := &models.Items[i]
		if !startupSweepShouldPoke(m.Status.Phase) {
			continue
		}
		// Touch an annotation to trigger the informer watch event and
		// re-enqueue this model for reconciliation.
		if m.Annotations == nil {
			m.Annotations = make(map[string]string)
		}
		m.Annotations["flexinfer.ai/startup-sweep"] = time.Now().UTC().Format(time.RFC3339)
		if err := r.Update(ctx, m); err != nil {
			log.Error(err, "Failed to poke model during startup sweep", "model", m.Name)
			continue
		}
		poked++
		log.Info("Re-enqueued model from startup sweep", "model", m.Name, "phase", m.Status.Phase)
	}

	log.Info("Startup sweep complete", "total", len(models.Items), "reEnqueued", poked)
	return nil
}

// startupSweepShouldPoke reports whether a Model in the given Phase should be
// re-enqueued by the startup sweep. Brand-new Models with empty Phase are
// included so a controller restart cannot leave a freshly-created Model
// stranded with no reconcile (see .loom/asr-diarization-kill-test-v2-*.md).
func startupSweepShouldPoke(phase aiv1alpha2.ModelPhase) bool {
	switch phase {
	case "", aiv1alpha2.ModelPhaseLoading, aiv1alpha2.ModelPhasePending:
		return true
	default:
		return false
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
// The sweep must only run on the elected leader to avoid duplicate reconciles.
func (r *ModelReconciler) NeedLeaderElection() bool {
	return true
}

// modelMeaningfulChange is the primary Model watch's predicate. It drops the
// one update that cannot change a Ready model's reconcile outcome: a status
// write whose only difference is lastActiveTime. The proxy stamps that field
// on every request boundary — about once a second on a busy embedding lane —
// and each stamp used to cost a full pass (two runtime health probes, the
// lease and cache reads, a status comparison that found nothing to do). For a
// Ready model the stamp only feeds time-based decisions (idle timeout, the
// election's demand windows) that the periodic pass evaluates anyway. For a
// model in any other phase the stamp is demand — a wake-up for a scale-to-zero
// lane, promotion for a queued shared member — and is admitted, as is every
// spec, metadata or other status change and every create and delete.
var modelMeaningfulChange = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return true },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return true },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldModel, ok1 := e.ObjectOld.(*aiv1alpha2.Model)
		newModel, ok2 := e.ObjectNew.(*aiv1alpha2.Model)
		if !ok1 || !ok2 {
			return true // unexpected types — admit rather than risk missing a change
		}
		if newModel.Status.Phase != aiv1alpha2.ModelPhaseReady {
			return true
		}
		return !lastActiveTimeOnlyChange(oldModel, newModel)
	},
}

// lastActiveTimeOnlyChange reports whether two revisions of a Model differ in
// nothing the reconciler reads except status.lastActiveTime.
func lastActiveTimeOnlyChange(oldModel, newModel *aiv1alpha2.Model) bool {
	if oldModel.Generation != newModel.Generation ||
		(oldModel.DeletionTimestamp == nil) != (newModel.DeletionTimestamp == nil) ||
		!apiequality.Semantic.DeepEqual(oldModel.Labels, newModel.Labels) ||
		!apiequality.Semantic.DeepEqual(oldModel.Annotations, newModel.Annotations) ||
		!apiequality.Semantic.DeepEqual(oldModel.Finalizers, newModel.Finalizers) ||
		!apiequality.Semantic.DeepEqual(oldModel.Spec, newModel.Spec) {
		return false
	}
	oldStatus := oldModel.Status.DeepCopy()
	newStatus := newModel.Status.DeepCopy()
	oldStatus.LastActiveTime = nil
	newStatus.LastActiveTime = nil
	return apiequality.Semantic.DeepEqual(oldStatus, newStatus)
}

// sharedSiblingMeaningfulChange admits the Model events whose fan-out the
// shared-group election needs: a member deleted (survivors must drop a
// PreemptedBy that names it) and a member whose Phase or SharedGroup.State
// moved — a leader idling out or failing, a member promoted or parked. Those
// are the inputs that change another member's election outcome, and they are
// what the 3 s shared poll used to catch. Everything else a member writes (the
// proxy's lastActiveTime heartbeat, cache bookkeeping, conditions,
// resourceVersion bumps) is dropped: the writer's own For() event already
// covers it, and admitting it would amplify every status write into N-1
// sibling reconciles. A phase change on an exclusive Model fans out only to
// the groups of its failover stand-ins, which usually means nothing.
var sharedSiblingMeaningfulChange = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldModel, ok1 := e.ObjectOld.(*aiv1alpha2.Model)
		newModel, ok2 := e.ObjectNew.(*aiv1alpha2.Model)
		if !ok1 || !ok2 {
			return false
		}
		if oldModel.Status.Phase != newModel.Status.Phase {
			return true
		}
		return sharedGroupState(oldModel) != sharedGroupState(newModel)
	},
}

// sharedGroupState returns the member's recorded election state, or "" when it
// has not been elected yet.
func sharedGroupState(m *aiv1alpha2.Model) string {
	if m.Status.SharedGroup == nil {
		return ""
	}
	return m.Status.SharedGroup.State
}

// requestsForSharedGroupSiblings returns reconcile requests for every Model
// in the same shared GPU group as the changed Model, excluding the changed
// Model itself (its own For() event covers it). With
// sharedSiblingMeaningfulChange in SetupWithManager this guarantees that the
// other group members re-run leader election (via handleSharedGPU) as soon as
// a member is deleted or transitions, rather than on their next periodic
// pass: survivors clear a stale `status.sharedGroup.preemptedBy` that points
// at a now-gone sibling (previously the leader's status reflected the deleted
// Model until an operator annotated it, see
// .loom/asr-diarization-kill-test-v2-inconclusive-2026-05-19.md), and the next
// member in line is promoted the moment the leader idles out.
//
// It also returns every member of each group that holds a failover stand-in
// for the changed Model (flexinfer.ai/failover-for). That group usually is not
// the changed Model's own, which may even be exclusive: the target failing or
// recovering lifts or drops the stand-in's election priority there.
func (r *ModelReconciler) requestsForSharedGroupSiblings(ctx context.Context, obj client.Object) []ctrl.Request {
	changed, ok := obj.(*aiv1alpha2.Model)
	if !ok || changed == nil {
		return nil
	}
	var requests []ctrl.Request
	if changed.Spec.GPU != nil && changed.Spec.GPU.Shared != "" {
		requests = r.requestsForSharedGroup(ctx, changed.Namespace, changed.Spec.GPU.Shared, changed.Name)
	}
	return append(requests, r.requestsForFailoverStandInGroups(ctx, changed)...)
}

// requestsForFailoverStandInGroups returns a request for every member of each
// shared group that holds a stand-in for target, except target itself.
func (r *ModelReconciler) requestsForFailoverStandInGroups(ctx context.Context, target *aiv1alpha2.Model) []ctrl.Request {
	models := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, models, client.InNamespace(target.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list failover stand-ins",
			"target", target.Name, "namespace", target.Namespace)
		return nil
	}
	groups := map[string]bool{}
	for i := range models.Items {
		m := &models.Items[i]
		if m.Name == target.Name || m.Spec.GPU == nil || m.Spec.GPU.Shared == "" {
			continue
		}
		if strings.TrimSpace(m.Annotations[constants.AnnotationFailoverFor]) == target.Name {
			groups[m.Spec.GPU.Shared] = true
		}
	}
	var requests []ctrl.Request
	for i := range models.Items {
		m := &models.Items[i]
		if m.Name != target.Name && m.Spec.GPU != nil && groups[m.Spec.GPU.Shared] {
			requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(m)})
		}
	}
	return requests
}

// requestsForGPULeaseGroup re-enqueues every member of the shared group a
// GPULease names, on create, update and delete. The election reads leases on
// every pass, but nothing re-enqueued the members when a lease appeared, was
// extended or was released, so lease parking and release rode on the 3 s
// shared poll; this watch keeps that latency now that the steady cadence is
// requeueSharedSteady. The legacy ConfigMap carrier is not watched (that would
// cache every ConfigMap in the cluster); it still takes effect on the periodic
// pass.
func (r *ModelReconciler) requestsForGPULeaseGroup(ctx context.Context, obj client.Object) []ctrl.Request {
	lease, ok := obj.(*aiv1alpha2.GPULease)
	if !ok || lease == nil || lease.Spec.Group == "" {
		return nil
	}
	return r.requestsForSharedGroup(ctx, lease.Namespace, lease.Spec.Group, "")
}

// requestsForSharedGroup lists the namespace's Models and returns a request
// for each member of groupName other than exclude.
func (r *ModelReconciler) requestsForSharedGroup(ctx context.Context, namespace, groupName, exclude string) []ctrl.Request {
	members := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, members, client.InNamespace(namespace)); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list shared-group members",
			"group", groupName, "namespace", namespace)
		return nil
	}

	requests := make([]ctrl.Request, 0, len(members.Items))
	for i := range members.Items {
		m := &members.Items[i]
		if m.Name == exclude {
			continue
		}
		if m.Spec.GPU == nil || m.Spec.GPU.Shared != groupName {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(m)})
	}
	return requests
}

// requestsForLoRAAdapterModel re-enqueues the parent Model when a LoRAAdapter
// targeting it is created, changed, or deleted. Without this fan-out the
// Deployment only gains --enable-lora / VLLM_ALLOW_RUNTIME_LORA_UPDATING if the
// adapter already existed when the template was rendered; creating an adapter
// against an already-running model would otherwise never flip it into LoRA mode.
func (r *ModelReconciler) requestsForLoRAAdapterModel(ctx context.Context, obj client.Object) []ctrl.Request {
	adapter, ok := obj.(*aiv1alpha2.LoRAAdapter)
	if !ok || adapter == nil || adapter.Spec.ModelRef == "" {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKey{
		Namespace: adapter.Namespace,
		Name:      adapter.Spec.ModelRef,
	}}}
}

// requestsForGPUProfileModels returns reconcile requests for every Model
// whose resolved GPU architecture matches the changed GPUProfile. Combined
// with gpuProfileModelInputChange in SetupWithManager, this propagates
// profile spec edits and certificate/canary annotation edits to dependent
// Models without operators manually annotating CRs (DEBT-CTL-01). The map
// function first primes the GPUProfileReconciler cache with the observed
// object (spec and annotations) so Model reconciles fanned out by this watch
// never read a stale profile while the sibling controller's own cache update
// races.
func (r *ModelReconciler) requestsForGPUProfileModels(ctx context.Context, obj client.Object) []ctrl.Request {
	profile, ok := obj.(*aiv1alpha2.GPUProfile)
	if !ok || profile == nil {
		return nil
	}
	arch := profile.Spec.Architecture
	if arch == "" {
		arch = profile.Name
	}
	if arch == "" {
		return nil
	}

	if r.GPUProfiles != nil {
		r.GPUProfiles.Prime(profile)
	}

	log := log.FromContext(ctx)
	models := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, models, client.InNamespace(profile.Namespace)); err != nil {
		log.Error(err, "Failed to list models for GPUProfile event", "profile", profile.Name)
		return nil
	}

	requests := make([]ctrl.Request, 0, len(models.Items))
	for i := range models.Items {
		m := &models.Items[i]
		if !r.modelUsesGPUArch(ctx, m, arch) {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(m)})
	}
	if len(requests) > 0 {
		log.Info("GPUProfile change fan-out to dependent models",
			"profile", profile.Name, "arch", arch, "models", len(requests))
	}
	return requests
}

// modelUsesGPUArch reports whether the Model resolves to the given GPU
// architecture via either resolution path used at reconcile time: the
// nodeSelector-derived arch (quantization/abliteration job lane) or the
// node-derived arch from detectGPU (runtime/deployment lane). An explicit
// arch in the nodeSelector is authoritative even when its node is currently
// absent. A detectGPU error on selector-less models enqueues conservatively:
// an extra idempotent reconcile is cheaper than a missed profile propagation.
func (r *ModelReconciler) modelUsesGPUArch(ctx context.Context, model *aiv1alpha2.Model, arch string) bool {
	if selectorArch := gpuArchFromNodeSelector(model.Spec.NodeSelector); selectorArch != "" {
		return selectorArch == arch
	}
	if model.Spec.GetGPUCount() == 0 {
		return false
	}
	_, detected, err := r.detectGPU(ctx, model)
	if err != nil {
		return true
	}
	return detected == arch
}

func (r *ModelReconciler) requestsForRuntimePod(ctx context.Context, obj client.Object) []ctrl.Request {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return nil
	}
	if pod.Labels["app.kubernetes.io/component"] != runtimeComponentLabel {
		return nil
	}

	models := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, models, client.InNamespace(pod.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list models for runtime pod event", "pod", pod.Name)
		return nil
	}

	requests := make([]ctrl.Request, 0, len(models.Items))
	for i := range models.Items {
		model := &models.Items[i]
		if !runtimePodTargetsModel(ctx, r.Client, pod, model) {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(model)})
	}
	return requests
}

// requestsForGamingSessionModels re-enqueues every Model whose node selector
// matches the session node. This makes a mode transition immediately recalculate
// warm-primary policy instead of waiting for an unrelated Model or child event.
func (r *ModelReconciler) requestsForGamingSessionModels(ctx context.Context, obj client.Object) []ctrl.Request {
	session, ok := obj.(*aiv1alpha2.GamingSession)
	if !ok || session.Spec.NodeName == "" {
		return nil
	}

	models := &aiv1alpha2.ModelList{}
	if err := r.List(ctx, models, client.InNamespace(session.Namespace)); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list models for GamingSession event", "session", session.Name)
		return nil
	}

	requests := make([]ctrl.Request, 0, len(models.Items))
	for i := range models.Items {
		model := &models.Items[i]
		if nodeMatchesSelector(ctx, r.Client, session.Spec.NodeName, model.Spec.NodeSelector) {
			requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(model)})
		}
	}
	return requests
}

func runtimePodTargetsModel(ctx context.Context, c client.Client, pod *corev1.Pod, model *aiv1alpha2.Model) bool {
	if pod == nil || model == nil {
		return false
	}
	if len(model.Spec.NodeSelector) == 0 {
		return true
	}
	if pod.Spec.NodeName != "" {
		return nodeMatchesSelector(ctx, c, pod.Spec.NodeName, model.Spec.NodeSelector)
	}
	return podNodeSelectorMatches(pod.Spec.NodeSelector, model.Spec.NodeSelector)
}

// vllmConfigValidator returns the spec.config check for a backend built on
// vLLM, run before anything renders, or nil for other backends.
func vllmConfigValidator(backendName string) func(map[string]any) error {
	switch backendName {
	case backend.NameVLLM:
		return backend.ValidateVLLMConfig
	case backend.NameVLLMOmni:
		return backend.ValidateVLLMOmniConfig
	}
	return nil
}

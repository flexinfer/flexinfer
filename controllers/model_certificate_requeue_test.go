package controllers

import (
	"context"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
)

// A GitOps merge removed a GPUProfile certificate triple and a second merge
// re-added it minutes later. A Model that opts into the certified capability
// went Failed at its next reconcile and stayed Failed after the triple was
// back: the refusal returns without a requeue, and the GPUProfile watch only
// fanned out on generation bumps, which an annotation-only edit is not. The
// watch must re-enqueue the Model in both directions, and the restored
// certificate must clear the refusal without a Model spec change.
func TestReconcile_CertificateAnnotationEditReenqueuesAndRecoversModel(t *testing.T) {
	const (
		nodeName  = "cblevins-radeonvii"
		image     = "registry.harbor.lan/library/llamacpp:rocm-gfx906@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407"
		slotsPath = "/models/.flexinfer/slots/cert-lane"
		evidence  = ".loom/60-validation-matrix.md#gfx906-llamacpp-slots"
	)
	ctx := context.Background()

	// A dedicated llama.cpp lane that opts into stateful slots on a
	// digest-pinned image; the cache is staged, so reconcile goes straight to
	// the gates and the Deployment.
	model := stagedLocalHFModel("cert-lane")
	model.Spec.Image = image
	setGenerationTestConfig(model, map[string]any{
		"ggufFile":            generationTestGGUF,
		"embedding":           true,
		"contextSize":         512,
		"hfAllowPatterns":     []string{"*.json", "tokenizer*"},
		"rocrVisibleDevices":  "0",
		"dedicatedDeployment": true,
		"slotSavePath":        slotsPath,
	})
	model.Status.Cache.StagedKey = localHFStagedKey(model)

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   nodeName,
			Labels: map[string]string{"kubernetes.io/hostname": nodeName, "gpu.amd.com/gpu-architecture": "gfx906"},
		},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{"amd.com/gpu": resource.MustParse("1")},
			Allocatable: corev1.ResourceList{"amd.com/gpu": resource.MustParse("1")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	// The profile as the first merge leaves it: no certificate.
	profile := newGPUProfile("gfx906", steadyStateNamespace, "gfx906")
	profile.Generation = 1

	s := steadyStateScheme(t)
	if err := batchv1.AddToScheme(s); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(model, node, profile).
		WithStatusSubresource(&aiv1alpha2.Model{}, &aiv1alpha2.GPUProfile{}).
		Build()
	profiles := &GPUProfileReconciler{Client: cl, Scheme: s}
	profiles.Prime(profile)
	r := &ModelReconciler{Client: cl, Scheme: s, Recorder: record.NewFakeRecorder(200), GPUProfiles: profiles}
	key := client.ObjectKeyFromObject(model)

	reconcile := func(stage string) ctrl.Result {
		t.Helper()
		result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		if err != nil {
			t.Fatalf("%s: Reconcile() error = %v", stage, err)
		}
		return result
	}
	// editProfile writes an annotation-only edit to the profile and returns
	// the update event the watch sees.
	editProfile := func(mutate func(p *aiv1alpha2.GPUProfile)) event.UpdateEvent {
		t.Helper()
		before := &aiv1alpha2.GPUProfile{}
		if err := cl.Get(ctx, client.ObjectKeyFromObject(profile), before); err != nil {
			t.Fatalf("get GPUProfile: %v", err)
		}
		after := before.DeepCopy()
		mutate(after)
		if err := cl.Update(ctx, after); err != nil {
			t.Fatalf("update GPUProfile: %v", err)
		}
		if after.Generation != before.Generation {
			t.Fatalf("annotation edit bumped generation %d -> %d; the test needs an annotation-only edit", before.Generation, after.Generation)
		}
		return event.UpdateEvent{ObjectOld: before, ObjectNew: after}
	}
	// fanOut runs the watch for one update: the predicate must admit it and
	// the map function must enqueue the lane (priming the profile cache).
	fanOut := func(stage string, e event.UpdateEvent) {
		t.Helper()
		if !gpuProfileModelInputChange.Update(e) {
			t.Fatalf("%s: the GPUProfile watch dropped the certificate edit", stage)
		}
		requests := r.requestsForGPUProfileModels(ctx, e.ObjectNew)
		if !slices.Contains(requests, ctrl.Request{NamespacedName: key}) {
			t.Fatalf("%s: fan-out %v does not include %s", stage, requests, key)
		}
	}
	assertSchedulable := func(stage string, want metav1.ConditionStatus) *aiv1alpha2.Model {
		t.Helper()
		got := getModelFromClient(t, cl, key.Namespace, key.Name)
		cond := findCondition(got.Status.Conditions, aiv1alpha2.ConditionModelSchedulable)
		if cond == nil || cond.Status != want {
			t.Fatalf("%s: Schedulable condition = %+v, want %s", stage, cond, want)
		}
		return got
	}

	// 1. Uncertified: the gate refuses and nothing requeues the Model.
	if result := reconcile("uncertified"); result.Requeue || result.RequeueAfter != 0 {
		t.Fatalf("uncertified: result = %+v; this test models the no-requeue refusal", result)
	}
	refused := assertSchedulable("uncertified", metav1.ConditionFalse)
	if refused.Status.Phase != aiv1alpha2.ModelPhaseFailed {
		t.Fatalf("uncertified: phase = %q, want Failed", refused.Status.Phase)
	}
	if cond := findCondition(refused.Status.Conditions, aiv1alpha2.ConditionModelSchedulable); !strings.Contains(cond.Message, "stateful-slots") {
		t.Fatalf("uncertified: Schedulable message %q does not name the capability", cond.Message)
	}

	// 2. The second merge restores the triple: the watch re-enqueues the
	// Model, and the next reconcile clears the refusal and renders the lane.
	fanOut("certificate added", editProfile(func(p *aiv1alpha2.GPUProfile) {
		aiv1alpha2.SetBackendCapabilityCertificate(p, backend.NameLlamaCpp, aiv1alpha2.LlamaCppCapabilityStatefulSlots, image, evidence)
	}))
	// One pass: Schedulable must be True in the API after it, not merely in
	// memory (the cache bookkeeping patch on this first pass past the gates
	// used to drop it).
	reconcile("certificate added")
	recovered := assertSchedulable("certificate added", metav1.ConditionTrue)
	if recovered.Status.Phase == aiv1alpha2.ModelPhaseFailed {
		t.Fatal("certificate added: the Model stayed Failed after the certificate came back")
	}
	if recovered.Generation != model.Generation {
		t.Fatalf("certificate added: Model generation moved %d -> %d; recovery must not need a spec change", model.Generation, recovered.Generation)
	}
	dep := &appsv1.Deployment{}
	if err := cl.Get(ctx, key, dep); err != nil {
		t.Fatalf("certificate added: get Deployment: %v", err)
	}
	if !deploymentHasArg(dep, "--slot-save-path") {
		t.Fatal("certificate added: the Deployment does not render --slot-save-path")
	}
	replicas := ptr.Deref(dep.Spec.Replicas, -1)

	// 3. Removal fans out too, and the refusal leaves the existing Deployment
	// as it was: the gate fails the Model but does not scale or delete.
	fanOut("certificate removed", editProfile(func(p *aiv1alpha2.GPUProfile) {
		aiv1alpha2.ClearBackendCapabilityCertificate(p, backend.NameLlamaCpp, aiv1alpha2.LlamaCppCapabilityStatefulSlots)
	}))
	reconcile("certificate removed")
	if got := assertSchedulable("certificate removed", metav1.ConditionFalse); got.Status.Phase != aiv1alpha2.ModelPhaseFailed {
		t.Fatalf("certificate removed: phase = %q, want Failed", got.Status.Phase)
	}
	after := &appsv1.Deployment{}
	if err := cl.Get(ctx, key, after); err != nil {
		t.Fatalf("certificate removed: the refusal deleted the Deployment: %v", err)
	}
	if got := ptr.Deref(after.Spec.Replicas, -1); got != replicas {
		t.Fatalf("certificate removed: Deployment replicas %d -> %d; the refusal should leave it alone", replicas, got)
	}
}

func deploymentHasArg(dep *appsv1.Deployment, arg string) bool {
	for _, c := range dep.Spec.Template.Spec.Containers {
		for _, a := range append(append([]string{}, c.Command...), c.Args...) {
			if a == arg || strings.HasPrefix(a, arg+"=") {
				return true
			}
		}
	}
	return false
}

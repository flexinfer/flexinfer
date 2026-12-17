package controllers

import (
	"context"
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

func newWatchScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatalf("failed to add core scheme: %v", err)
	}
	if err := aiv1alpha2.AddToScheme(s); err != nil {
		t.Fatalf("failed to add api scheme: %v", err)
	}
	return s
}

func newGPUProfile(name, ns, arch string) *aiv1alpha2.GPUProfile {
	return &aiv1alpha2.GPUProfile{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       aiv1alpha2.GPUProfileSpec{Architecture: arch},
	}
}

func newArchModel(name, ns string, vendor aiv1alpha2.GPUVendor, nodeSelector map[string]string) *aiv1alpha2.Model {
	m := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       aiv1alpha2.ModelSpec{NodeSelector: nodeSelector},
	}
	if vendor != "" {
		m.Spec.GPU = &aiv1alpha2.GPUSpec{Vendor: vendor}
	}
	return m
}

// newAMDGPUNode builds a Ready node advertising one AMD GPU with the given
// architecture label, addressable via kubernetes.io/hostname.
func newAMDGPUNode(name, arch string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"kubernetes.io/hostname":       name,
				"gpu.amd.com/gpu-architecture": arch,
			},
		},
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				corev1.ResourceName("amd.com/gpu"): resource.MustParse("1"),
			},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			},
		},
	}
}

func requestNames(t *testing.T, r *ModelReconciler, profile *aiv1alpha2.GPUProfile, wantNS string) []string {
	t.Helper()
	requests := r.requestsForGPUProfileModels(context.Background(), profile)
	names := make([]string, 0, len(requests))
	for _, req := range requests {
		if req.Namespace != wantNS {
			t.Fatalf("unexpected namespace in request: %+v", req)
		}
		names = append(names, req.Name)
	}
	sort.Strings(names)
	return names
}

func TestRequestsForGPUProfileModels_SelectorArchIsAuthoritative(t *testing.T) {
	s := newWatchScheme(t)
	ns := "flexinfer-system"

	selMatch := newArchModel("bge-embed-radeonvii", ns, aiv1alpha2.GPUVendorAMD,
		map[string]string{"flexinfer.ai/gpu.arch": "gfx906"})
	// Explicit selector arch must exclude the model even though no gfx1100
	// node exists (detectGPU would error and conservatively include it).
	selOther := newArchModel("gemma4-26b-7900xtx", ns, aiv1alpha2.GPUVendorAMD,
		map[string]string{"flexinfer.ai/gpu.arch": "gfx1100"})
	cpuOnly := newArchModel("kokoro-tts-cpu", ns, "", nil)
	otherNS := newArchModel("clone-in-other-ns", "other-ns", aiv1alpha2.GPUVendorAMD,
		map[string]string{"flexinfer.ai/gpu.arch": "gfx906"})

	fakeClient := fake.NewClientBuilder().WithScheme(s).
		WithRuntimeObjects(selMatch, selOther, cpuOnly, otherNS).Build()
	r := &ModelReconciler{Client: fakeClient, Scheme: s}

	names := requestNames(t, r, newGPUProfile("gfx906", ns, "gfx906"), ns)
	want := []string{"bge-embed-radeonvii"}
	if !equalStrings(names, want) {
		t.Fatalf("requests = %v, want %v", names, want)
	}
}

func TestRequestsForGPUProfileModels_NodeDetectedArch(t *testing.T) {
	s := newWatchScheme(t)
	ns := "flexinfer-system"

	on906 := newArchModel("whisper-on-906", ns, aiv1alpha2.GPUVendorAMD,
		map[string]string{"kubernetes.io/hostname": "node-906"})
	on1100 := newArchModel("qwen-on-1100", ns, aiv1alpha2.GPUVendorAMD,
		map[string]string{"kubernetes.io/hostname": "node-1100"})
	// No NVIDIA node exists: detectGPU errors and the model is enqueued
	// conservatively (extra idempotent reconcile beats missed propagation).
	unresolvable := newArchModel("ollama-embed-nvidia", ns, aiv1alpha2.GPUVendorNVIDIA, nil)

	fakeClient := fake.NewClientBuilder().WithScheme(s).
		WithRuntimeObjects(on906, on1100, unresolvable,
			newAMDGPUNode("node-906", "gfx906"), newAMDGPUNode("node-1100", "gfx1100")).
		Build()
	r := &ModelReconciler{Client: fakeClient, Scheme: s}

	names := requestNames(t, r, newGPUProfile("gfx906", ns, "gfx906"), ns)
	want := []string{"ollama-embed-nvidia", "whisper-on-906"}
	if !equalStrings(names, want) {
		t.Fatalf("requests = %v, want %v", names, want)
	}
}

func TestRequestsForGPUProfileModels_ArchFallsBackToProfileName(t *testing.T) {
	s := newWatchScheme(t)
	ns := "flexinfer-system"

	model := newArchModel("bge-embed-radeonvii", ns, aiv1alpha2.GPUVendorAMD,
		map[string]string{"flexinfer.ai/gpu.arch": "gfx906"})
	fakeClient := fake.NewClientBuilder().WithScheme(s).WithRuntimeObjects(model).Build()
	r := &ModelReconciler{Client: fakeClient, Scheme: s}

	names := requestNames(t, r, newGPUProfile("gfx906", ns, ""), ns)
	want := []string{"bge-embed-radeonvii"}
	if !equalStrings(names, want) {
		t.Fatalf("requests = %v, want %v", names, want)
	}
}

func TestRequestsForGPUProfileModels_PrimesProfileCache(t *testing.T) {
	s := newWatchScheme(t)
	ns := "flexinfer-system"

	fakeClient := fake.NewClientBuilder().WithScheme(s).Build()
	profiles := &GPUProfileReconciler{}
	r := &ModelReconciler{Client: fakeClient, Scheme: s, GPUProfiles: profiles}

	profile := newGPUProfile("gfx906", ns, "gfx906")
	profile.Spec.VRAMMB = 16368

	if _, ok := profiles.Lookup("gfx906"); ok {
		t.Fatal("profile cache unexpectedly warm before map function ran")
	}
	r.requestsForGPUProfileModels(context.Background(), profile)

	spec, ok := profiles.Lookup("gfx906")
	if !ok {
		t.Fatal("map function did not prime the profile spec cache")
	}
	if spec.VRAMMB != 16368 {
		t.Fatalf("primed spec VRAMMB = %d, want 16368", spec.VRAMMB)
	}
	if _, ok := profiles.LookupProfile("gfx906"); !ok {
		t.Fatal("map function did not prime the full-object cache")
	}
}

func TestRequestsForGPUProfileModels_NoFanoutForNonProfileObject(t *testing.T) {
	r := &ModelReconciler{}
	if got := r.requestsForGPUProfileModels(context.Background(), &corev1.Pod{}); len(got) != 0 {
		t.Fatalf("requests = %v, want empty for non-GPUProfile object", got)
	}
	if got := r.requestsForGPUProfileModels(context.Background(), nil); len(got) != 0 {
		t.Fatalf("requests = %v, want empty for nil object", got)
	}
}

func TestGPUProfileModelInputChangePredicate(t *testing.T) {
	const (
		certKey      = "flexinfer.ai/backend-certificate-pyannote-speaker-diarization"
		certImage    = "registry.harbor.lan/flexinfer/runtime@sha256:d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0d5a0"
		certImageNew = "registry.harbor.lan/flexinfer/runtime@sha256:90648c350783694d4858e88a31aefcdf682d171571801905c3ddd64c64c530d7"
	)
	// base is a certified profile carrying unrelated metadata, as Flux leaves it.
	base := newGPUProfile("gfx906", "flexinfer-system", "gfx906")
	base.Generation = 1
	base.ResourceVersion = "100"
	base.Labels = map[string]string{"kustomize.toolkit.fluxcd.io/name": "flexinfer"}
	base.Annotations = map[string]string{
		"kubectl.kubernetes.io/last-applied-configuration": "{}",
		certKey:               certImage,
		certKey + "-since":    "2026-12-01T00:00:00Z",
		certKey + "-evidence": ".loom/60-validation-matrix.md#gfx906-diarize-job",
	}
	edit := func(mutate func(p *aiv1alpha2.GPUProfile)) *aiv1alpha2.GPUProfile {
		p := base.DeepCopy()
		p.ResourceVersion = "101"
		mutate(p)
		return p
	}
	uncertified := edit(func(p *aiv1alpha2.GPUProfile) {
		delete(p.Annotations, certKey)
		delete(p.Annotations, certKey+"-since")
		delete(p.Annotations, certKey+"-evidence")
	})

	cases := []struct {
		name     string
		old, new *aiv1alpha2.GPUProfile
		want     bool
	}{
		{name: "spec edit (generation bump)", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) { p.Generation = 2 }), want: true},
		{name: "certificate added", old: uncertified, new: base, want: true},
		{name: "certificate added to a profile with no annotations", old: edit(func(p *aiv1alpha2.GPUProfile) { p.Annotations = nil }), new: base, want: true},
		{name: "certificate image changed", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) { p.Annotations[certKey] = certImageNew }), want: true},
		{name: "certificate evidence changed", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) { p.Annotations[certKey+"-evidence"] = "!1600" }), want: true},
		{name: "certificate removed", old: base, new: uncertified, want: true},
		{name: "one companion removed", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) { delete(p.Annotations, certKey+"-since") }), want: true},
		{name: "canary marker set", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) {
			aiv1alpha2.SetBackendCanary(p, "vllm", "matrix row")
		}), want: true},
		{name: "unrelated annotation changed", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) {
			p.Annotations["kubectl.kubernetes.io/last-applied-configuration"] = `{"changed":true}`
			p.Annotations["reconcile.fluxcd.io/requestedAt"] = "2026-12-17T00:00:00Z"
		}), want: false},
		{name: "labels changed", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) { p.Labels["team"] = "gpu" }), want: false},
		{name: "status-only update", old: base, new: edit(func(p *aiv1alpha2.GPUProfile) {
			p.Status.Cached = true
			now := metav1.Now()
			p.Status.LastCachedTime = &now
		}), want: false},
		{name: "resync with nothing changed", old: base, new: base.DeepCopy(), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gpuProfileModelInputChange.Update(event.UpdateEvent{ObjectOld: tc.old, ObjectNew: tc.new}); got != tc.want {
				t.Fatalf("Update() = %v, want %v", got, tc.want)
			}
		})
	}

	if !gpuProfileModelInputChange.Create(event.CreateEvent{Object: base}) {
		t.Fatal("create event should fan out")
	}
	if gpuProfileModelInputChange.Delete(event.DeleteEvent{Object: base}) {
		t.Fatal("delete event should not fan out (cache-prime would race removal)")
	}
	if gpuProfileModelInputChange.Generic(event.GenericEvent{Object: base}) {
		t.Fatal("generic event should not fan out")
	}
}

package scheduler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	extenderv1 "k8s.io/kube-scheduler/extender/v1"
)

type fakeCache struct {
	nodes      map[string]*corev1.Node
	configMaps map[string]*corev1.ConfigMap
	pods       map[string][]*corev1.Pod
}

func (f *fakeCache) GetNode(name string) (*corev1.Node, error) {
	if n, ok := f.nodes[name]; ok {
		return n, nil
	}
	return nil, fmt.Errorf("not found")
}

func (f *fakeCache) GetConfigMap(namespace, name string) (*corev1.ConfigMap, error) {
	key := namespace + "/" + name
	if cm, ok := f.configMaps[key]; ok {
		return cm, nil
	}
	return nil, fmt.Errorf("not found")
}

func (f *fakeCache) ListPods(namespace string) ([]*corev1.Pod, error) {
	if f.pods == nil {
		return []*corev1.Pod{}, nil
	}
	if pods, ok := f.pods[namespace]; ok {
		return pods, nil
	}
	return []*corev1.Pod{}, nil
}

func TestScore(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"node1": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "node1",
					Annotations: map[string]string{
						"flexinfer.ai/gpu.util":       "50",
						"flexinfer.ai/cost":           "5",
						"flexinfer.ai/kv-cache-usage": "0.9",
					},
				},
			},
			"node2": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "node2",
					Annotations: map[string]string{
						"flexinfer.ai/gpu.util":       "10",
						"flexinfer.ai/cost":           "2",
						"flexinfer.ai/kv-cache-usage": "0.1",
					},
				},
			},
		},
		configMaps: map[string]*corev1.ConfigMap{
			"default/md-benchmark-results": {
				ObjectMeta: metav1.ObjectMeta{
					Name:      "md-benchmark-results",
					Namespace: "default",
				},
				Data: map[string]string{"tokensPerSecond": "100"},
			},
		},
	}

	sched := &Scheduler{cache: cache, tpsWeight: 0.7, utilWeight: 0.2, costWeight: 0.1, cacheWeight: 0.5}

	args := extenderv1.ExtenderArgs{
		Pod: &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "p",
				Namespace: "default",
				Labels:    map[string]string{"modeldeployment_cr": "md"},
			},
		},
		NodeNames: &[]string{"node1", "node2"},
	}

	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/score", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()

	sched.Score(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}

	var result []extenderv1.HostPriority
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(result) != 2 {
		t.Fatalf("expected 2 results got %d", len(result))
	}

	// Calculate expected scores
	// Node 1: TPS=100(0.7) - Util=50(0.2) - Cost=5(0.1) - Cache=0.9(0.5) = 70 - 10 - 0.5 - 0.45 = 59.05 -> 59
	// Node 2: TPS=100(0.7) - Util=10(0.2) - Cost=2(0.1) - Cache=0.1(0.5) = 70 - 2 - 0.2 - 0.05 = 67.75 -> 67

	score1 := getScore(result, "node1")
	score2 := getScore(result, "node2")

	if score2 <= score1 {
		t.Errorf("expected node2 score (%d) > node1 score (%d) due to lower cache usage", score2, score1)
	}
}

func TestScore_UsesGlobalBenchmarkResultsByDeviceClass(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"a100": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "a100",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
						"flexinfer.ai/gpu.arch":   "sm_80",
						"flexinfer.ai/gpu.vram":   "40Gi",
						"flexinfer.ai/gpu.count":  "1",
						"flexinfer.ai/gpu.int4":   "true",
					},
				},
			},
			"h100": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "h100",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
						"flexinfer.ai/gpu.arch":   "sm_90",
						"flexinfer.ai/gpu.vram":   "80Gi",
						"flexinfer.ai/gpu.count":  "1",
						"flexinfer.ai/gpu.int4":   "true",
					},
				},
			},
		},
		configMaps: map[string]*corev1.ConfigMap{
			"default/" + defaultBenchmarkResultsConfigMap: {
				ObjectMeta: metav1.ObjectMeta{
					Name:      defaultBenchmarkResultsConfigMap,
					Namespace: "default",
				},
				Data: map[string]string{},
			},
		},
	}

	model := "llama3:8b"
	backend := "ollama"
	cache.configMaps["default/"+defaultBenchmarkResultsConfigMap].Data[benchmarkKey(backend, model, deviceClassFromNode(cache.nodes["a100"]))] = "100"
	cache.configMaps["default/"+defaultBenchmarkResultsConfigMap].Data[benchmarkKey(backend, model, deviceClassFromNode(cache.nodes["h100"]))] = "300"

	sched := &Scheduler{
		cache:                     cache,
		benchmarkResultsConfigMap: defaultBenchmarkResultsConfigMap,
		tpsWeight:                 1.0,
		utilWeight:                0,
		costWeight:                0,
		cacheWeight:               0,
	}

	args := extenderv1.ExtenderArgs{
		Pod: &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "p",
				Namespace: "default",
				Annotations: map[string]string{
					"flexinfer.ai/model":   model,
					"flexinfer.ai/backend": backend,
				},
			},
		},
		NodeNames: &[]string{"a100", "h100"},
	}

	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/score", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	sched.Score(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}

	var result []extenderv1.HostPriority
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}

	scoreA100 := getScore(result, "a100")
	scoreH100 := getScore(result, "h100")
	if scoreH100 <= scoreA100 {
		t.Fatalf("expected h100 score (%d) > a100 score (%d)", scoreH100, scoreA100)
	}
}

func TestFilter_FiltersByVRAMEstimateWhenFreeVRAMAvailable(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"node-low": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "node-low",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
					},
					Annotations: map[string]string{
						"flexinfer.ai/gpu-free-memory": "4000",
					},
				},
			},
			"node-high": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "node-high",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
					},
					Annotations: map[string]string{
						"flexinfer.ai/gpu-free-memory": "8000",
					},
				},
			},
		},
		configMaps: map[string]*corev1.ConfigMap{},
	}

	sched := &Scheduler{cache: cache}

	args := extenderv1.ExtenderArgs{
		Pod: &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "p",
				Namespace: "default",
				Annotations: map[string]string{
					"flexinfer.ai/gpu.vram-estimate-mb": "5000",
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name: "c",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								"nvidia.com/gpu": resource.MustParse("1"),
							},
						},
					},
				},
			},
		},
		NodeNames: &[]string{"node-low", "node-high"},
	}

	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/filter", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()

	sched.Filter(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}

	var result extenderv1.ExtenderFilterResult
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if result.NodeNames == nil {
		t.Fatalf("expected NodeNames not nil")
	}

	// node-low should be filtered out; node-high should remain.
	if len(*result.NodeNames) != 1 || (*result.NodeNames)[0] != "node-high" {
		t.Fatalf("expected only node-high, got %v", *result.NodeNames)
	}
	if _, ok := result.FailedNodes["node-low"]; !ok {
		t.Fatalf("expected node-low to be in FailedNodes")
	}
}

func TestScore_TenantFairSharePenalizesOverBudgetTenant(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"node1": {
				ObjectMeta: metav1.ObjectMeta{
					Name:        "node1",
					Annotations: map[string]string{},
				},
			},
		},
		configMaps: map[string]*corev1.ConfigMap{
			"default/md-benchmark-results": {
				ObjectMeta: metav1.ObjectMeta{
					Name:      "md-benchmark-results",
					Namespace: "default",
				},
				Data: map[string]string{"tokensPerSecond": "100"},
			},
		},
		pods: map[string][]*corev1.Pod{
			"default": {
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "existing",
						Namespace: "default",
					},
					Status: corev1.PodStatus{Phase: corev1.PodRunning},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "c",
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										"nvidia.com/gpu": resource.MustParse("2"),
									},
								},
							},
						},
					},
				},
			},
		},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "incoming",
			Namespace: "default",
			Labels:    map[string]string{"modeldeployment_cr": "md"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "c",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							"nvidia.com/gpu": resource.MustParse("1"),
						},
					},
				},
			},
		},
	}

	schedNoFairShare := &Scheduler{
		cache:                  cache,
		tpsWeight:              1,
		utilWeight:             0,
		costWeight:             0,
		cacheWeight:            0,
		vramFreeWeight:         0,
		tenantFairShareEnabled: false,
	}
	schedFairShare := &Scheduler{
		cache:                     cache,
		tpsWeight:                 1,
		utilWeight:                0,
		costWeight:                0,
		cacheWeight:               0,
		vramFreeWeight:            0,
		tenantFairShareEnabled:    true,
		tenantFairShareWeight:     10,
		tenantFairShareBudgetGPUs: 1,
	}

	scoreNoFairShare := scoreForSingleNode(t, schedNoFairShare, pod, "node1")
	scoreFairShare := scoreForSingleNode(t, schedFairShare, pod, "node1")

	if scoreFairShare >= scoreNoFairShare {
		t.Fatalf("expected fair-share score (%d) < no-fair-share score (%d)", scoreFairShare, scoreNoFairShare)
	}
}

func TestTenantFairShareForPod_UsesTenantLabelOverride(t *testing.T) {
	cache := &fakeCache{
		pods: map[string][]*corev1.Pod{
			"default": {
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "a-existing",
						Namespace: "default",
						Labels:    map[string]string{"flexinfer.ai/tenant-id": "team-a"},
					},
					Status: corev1.PodStatus{Phase: corev1.PodRunning},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "c",
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										"nvidia.com/gpu": resource.MustParse("1"),
									},
								},
							},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "b-existing",
						Namespace: "default",
						Labels:    map[string]string{"flexinfer.ai/tenant-id": "team-b"},
					},
					Status: corev1.PodStatus{Phase: corev1.PodRunning},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "c",
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										"nvidia.com/gpu": resource.MustParse("5"),
									},
								},
							},
						},
					},
				},
			},
		},
	}

	s := &Scheduler{
		cache:                     cache,
		tenantFairShareWeight:     5,
		tenantFairShareBudgetGPUs: 1,
		tenantLabelKey:            "flexinfer.ai/tenant-id",
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "incoming",
			Namespace: "default",
			Labels:    map[string]string{"flexinfer.ai/tenant-id": "team-a"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "c",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							"nvidia.com/gpu": resource.MustParse("1"),
						},
					},
				},
			},
		},
	}

	tenant, ratio, adjustment, err := s.tenantFairShareForPod(pod)
	if err != nil {
		t.Fatalf("tenantFairShareForPod returned error: %v", err)
	}
	if tenant != "team-a" {
		t.Fatalf("tenant key = %s, want team-a", tenant)
	}
	if ratio != 2 {
		t.Fatalf("usage ratio = %f, want 2", ratio)
	}
	if adjustment != -5 {
		t.Fatalf("adjustment = %f, want -5", adjustment)
	}
}

func scoreForSingleNode(t *testing.T, sched *Scheduler, pod *corev1.Pod, node string) int64 {
	t.Helper()
	args := extenderv1.ExtenderArgs{
		Pod:       pod,
		NodeNames: &[]string{node},
	}

	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/score", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	sched.Score(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}
	var result []extenderv1.HostPriority
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected single score result, got %d", len(result))
	}
	return result[0].Score
}

func getScore(res []extenderv1.HostPriority, host string) int64 {
	for _, r := range res {
		if r.Host == host {
			return r.Score
		}
	}
	return -1
}

// filterNodes is a test helper that POSTs ExtenderArgs to the /filter handler
// and returns the surviving node names plus the FailedNodes map.
func filterNodes(t *testing.T, sched *Scheduler, pod *corev1.Pod, nodes ...string) (kept []string, failed map[string]string) {
	t.Helper()
	args := extenderv1.ExtenderArgs{Pod: pod, NodeNames: &nodes}
	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/filter", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	sched.Filter(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("filter: unexpected status %d", rr.Code)
	}
	var result extenderv1.ExtenderFilterResult
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("filter decode: %v", err)
	}
	if result.NodeNames != nil {
		kept = *result.NodeNames
	}
	return kept, result.FailedNodes
}

// TestScore_PrefersHigherVRAMHeadroom verifies the free-VRAM-headroom scoring
// bonus: with vramFreeWeight set and all else equal, the node reporting more
// free VRAM relative to its total capacity scores higher.
func TestScore_PrefersHigherVRAMHeadroom(t *testing.T) {
	mkNode := func(name, freeMB string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					"flexinfer.ai/gpu.vendor": "NVIDIA",
					"flexinfer.ai/gpu.vram":   "40Gi",
					"flexinfer.ai/gpu.count":  "1",
				},
				Annotations: map[string]string{
					"flexinfer.ai/gpu-free-memory": freeMB, // MB, summed across GPUs
				},
			},
		}
	}
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"roomy":  mkNode("roomy", "36000"), // ~0.88 free of 40Gi
			"packed": mkNode("packed", "4000"), // ~0.10 free of 40Gi
		},
	}
	// Isolate the VRAM-headroom term: only vramFreeWeight is non-zero.
	sched := &Scheduler{cache: cache, vramFreeWeight: 50}

	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default"}}
	roomy := scoreForSingleNode(t, sched, pod, "roomy")
	packed := scoreForSingleNode(t, sched, pod, "packed")
	if roomy <= packed {
		t.Fatalf("expected roomy score (%d) > packed score (%d) from higher free-VRAM headroom", roomy, packed)
	}
}

// TestScore_PenalizesHighKVCachePressure verifies the KV-cache pressure penalty:
// a node above the 0.85 high-watermark is scored lower than one below it, with
// all other scoring terms neutralized.
func TestScore_PenalizesHighKVCachePressure(t *testing.T) {
	mkNode := func(name, kvUsage string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Annotations: map[string]string{"flexinfer.ai/kv-cache-usage": kvUsage},
			},
		}
	}
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"calm":      mkNode("calm", "0.50"),      // below watermark, no penalty
			"saturated": mkNode("saturated", "0.95"), // above 0.85 -> penalized
		},
	}
	// cacheWeight=0 so the only difference is the >0.85 pressure penalty.
	sched := &Scheduler{cache: cache, cacheWeight: 0}

	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default"}}
	calm := scoreForSingleNode(t, sched, pod, "calm")
	saturated := scoreForSingleNode(t, sched, pod, "saturated")
	if saturated >= calm {
		t.Fatalf("expected saturated score (%d) < calm score (%d) due to KV-cache pressure penalty", saturated, calm)
	}
}

// TestFilter_RejectsNodeWithoutGPUVendorLabel verifies the extender drops nodes
// that the agent has not labelled with a GPU vendor (i.e. not a usable GPU
// node), while keeping properly labelled nodes.
func TestFilter_RejectsNodeWithoutGPUVendorLabel(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"gpu-node": {
				ObjectMeta: metav1.ObjectMeta{
					Name:   "gpu-node",
					Labels: map[string]string{"flexinfer.ai/gpu.vendor": "AMD"},
				},
			},
			"cpu-node": {
				ObjectMeta: metav1.ObjectMeta{Name: "cpu-node"}, // no gpu.vendor label
			},
		},
	}
	sched := &Scheduler{cache: cache}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default"}}

	kept, failed := filterNodes(t, sched, pod, "gpu-node", "cpu-node")
	if len(kept) != 1 || kept[0] != "gpu-node" {
		t.Fatalf("expected only gpu-node to survive, got %v", kept)
	}
	if _, ok := failed["cpu-node"]; !ok {
		t.Fatalf("expected cpu-node in FailedNodes, got %v", failed)
	}
}

// TestFilterAndScoreEmitSpans verifies the extender handlers emit OpenTelemetry
// spans named scheduler.filter and scheduler.score carrying the pod identity,
// so traces are visible when tracing is enabled (issue #45).
func TestFilterAndScoreEmitSpans(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"gpu-node": {
				ObjectMeta: metav1.ObjectMeta{
					Name:   "gpu-node",
					Labels: map[string]string{"flexinfer.ai/gpu.vendor": "AMD"},
				},
			},
		},
	}
	sched := &Scheduler{cache: cache}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "spanpod", Namespace: "default"}}

	filterNodes(t, sched, pod, "gpu-node")

	nodes := []string{"gpu-node"}
	args := extenderv1.ExtenderArgs{Pod: pod, NodeNames: &nodes}
	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/score", bytes.NewBuffer(body))
	sched.Score(httptest.NewRecorder(), req)

	spans := sr.Ended()
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		byName[s.Name()] = s
	}
	for _, want := range []string{"scheduler.filter", "scheduler.score"} {
		span, ok := byName[want]
		if !ok {
			t.Fatalf("expected span %q to be emitted, got %v", want, spanNames(spans))
		}
		var podName string
		for _, attr := range span.Attributes() {
			if string(attr.Key) == "k8s.pod.name" {
				podName = attr.Value.AsString()
			}
		}
		if podName != "spanpod" {
			t.Fatalf("span %q: expected k8s.pod.name=spanpod, got %q", want, podName)
		}
	}
}

func spanNames(spans []sdktrace.ReadOnlySpan) []string {
	names := make([]string, 0, len(spans))
	for _, s := range spans {
		names = append(names, s.Name())
	}
	return names
}

// TestFilter_RejectsDegradedGPUNode verifies the extender honors the node
// agent's GPU health sentinel: a node labelled flexinfer.ai/gpu.health=degraded
// never receives a GPU pod, and the failure names the recorded reason.
func TestFilter_RejectsDegradedGPUNode(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"healthy": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "healthy",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "AMD",
						"flexinfer.ai/gpu.health": "ok",
					},
					Annotations: map[string]string{"flexinfer.ai/gpu-free-memory": "23000"},
				},
			},
			"degraded": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "degraded",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "AMD",
						"flexinfer.ai/gpu.health": "degraded",
					},
					Annotations: map[string]string{
						// Stale free-VRAM from before the tools hung: must not rescue the node.
						"flexinfer.ai/gpu-free-memory":   "23000",
						"flexinfer.ai/gpu.health-reason": "card0: pcie-link-down (current_link_speed=Unknown)",
					},
				},
			},
			"unlabelled": {
				ObjectMeta: metav1.ObjectMeta{
					Name:   "unlabelled",
					Labels: map[string]string{"flexinfer.ai/gpu.vendor": "AMD"}, // pre-sentinel agent
				},
			},
		},
	}
	sched := &Scheduler{cache: cache}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default"}}

	kept, failed := filterNodes(t, sched, pod, "healthy", "degraded", "unlabelled")
	if len(kept) != 2 || kept[0] != "healthy" || kept[1] != "unlabelled" {
		t.Fatalf("expected healthy and unlabelled to survive, got %v", kept)
	}
	reason, ok := failed["degraded"]
	if !ok {
		t.Fatalf("expected degraded node in FailedNodes, got %v", failed)
	}
	for _, want := range []string{"GPU degraded", "flexinfer.ai/gpu.health=degraded", "pcie-link-down"} {
		if !bytes.Contains([]byte(reason), []byte(want)) {
			t.Fatalf("failure reason %q should mention %q", reason, want)
		}
	}
}

// TestFilter_CanonicalizesBackendAnnotationForArchFilter verifies the extender
// canonicalizes the pod's backend annotation the way the controller does, so
// aliases the controller accepts still hit the GPU-architecture filter.
func TestFilter_CanonicalizesBackendAnnotationForArchFilter(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"maxwell": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "maxwell",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
						"flexinfer.ai/gpu.arch":   "sm_52",
					},
				},
			},
		},
	}
	sched := &Scheduler{cache: cache}

	tests := []struct {
		backend  string
		rejected bool
	}{
		{backend: "vllm", rejected: true},
		{backend: "VLLM", rejected: true},
		{backend: " vllm ", rejected: true},
		{backend: "vllm_omni", rejected: true},
		{backend: "llama-cpp", rejected: false},
	}
	for _, tt := range tests {
		t.Run(tt.backend, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Name:        "p",
				Namespace:   "default",
				Annotations: map[string]string{"flexinfer.ai/backend": tt.backend},
			}}
			kept, failed := filterNodes(t, sched, pod, "maxwell")
			if tt.rejected {
				if len(kept) != 0 {
					t.Fatalf("expected maxwell to be rejected, kept %v", kept)
				}
				if reason := failed["maxwell"]; !strings.Contains(reason, "unsupported on GPU arch") {
					t.Fatalf("expected arch rejection reason, got %q", reason)
				}
				return
			}
			if len(kept) != 1 || kept[0] != "maxwell" {
				t.Fatalf("expected maxwell to be kept, got %v (failed %v)", kept, failed)
			}
		})
	}
}

// TestScore_CanonicalizesBackendAnnotationForBenchmarkKey verifies benchmark
// results stored under the canonical backend name are used when the pod's
// annotation carries an alias the controller accepts.
func TestScore_CanonicalizesBackendAnnotationForBenchmarkKey(t *testing.T) {
	cache := &fakeCache{
		nodes: map[string]*corev1.Node{
			"a100": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "a100",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
						"flexinfer.ai/gpu.arch":   "sm_80",
						"flexinfer.ai/gpu.vram":   "40Gi",
						"flexinfer.ai/gpu.count":  "1",
						"flexinfer.ai/gpu.int4":   "true",
					},
				},
			},
			"h100": {
				ObjectMeta: metav1.ObjectMeta{
					Name: "h100",
					Labels: map[string]string{
						"flexinfer.ai/gpu.vendor": "NVIDIA",
						"flexinfer.ai/gpu.arch":   "sm_90",
						"flexinfer.ai/gpu.vram":   "80Gi",
						"flexinfer.ai/gpu.count":  "1",
						"flexinfer.ai/gpu.int4":   "true",
					},
				},
			},
		},
		configMaps: map[string]*corev1.ConfigMap{
			"default/" + defaultBenchmarkResultsConfigMap: {
				ObjectMeta: metav1.ObjectMeta{
					Name:      defaultBenchmarkResultsConfigMap,
					Namespace: "default",
				},
				Data: map[string]string{},
			},
		},
	}

	model := "llama3:8b"
	data := cache.configMaps["default/"+defaultBenchmarkResultsConfigMap].Data
	data[benchmarkKey("llamacpp", model, deviceClassFromNode(cache.nodes["a100"]))] = "100"
	data[benchmarkKey("llamacpp", model, deviceClassFromNode(cache.nodes["h100"]))] = "300"

	sched := &Scheduler{
		cache:                     cache,
		benchmarkResultsConfigMap: defaultBenchmarkResultsConfigMap,
		tpsWeight:                 1.0,
	}

	args := extenderv1.ExtenderArgs{
		Pod: &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "p",
				Namespace: "default",
				Annotations: map[string]string{
					"flexinfer.ai/model":   model,
					"flexinfer.ai/backend": "llama-cpp",
				},
			},
		},
		NodeNames: &[]string{"a100", "h100"},
	}

	body, _ := json.Marshal(args)
	req := httptest.NewRequest("POST", "/score", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	sched.Score(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("unexpected status: %d", rr.Code)
	}

	var result []extenderv1.HostPriority
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	scoreA100 := getScore(result, "a100")
	scoreH100 := getScore(result, "h100")
	if scoreH100 <= scoreA100 {
		t.Fatalf("expected h100 score (%d) > a100 score (%d) from llamacpp benchmark results", scoreH100, scoreA100)
	}
}

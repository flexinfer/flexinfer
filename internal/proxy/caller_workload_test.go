package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

func ctrlRef(kind, name string) []metav1.OwnerReference {
	yes := true
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: types.UID(name), Controller: &yes}}
}

func callerPod(ns, name, ip string, owners []metav1.OwnerReference, labels map[string]string, created time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, Name: name, UID: types.UID(ns + "/" + name), Labels: labels,
			OwnerReferences: owners, CreationTimestamp: metav1.NewTime(created),
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, PodIPs: []corev1.PodIP{{IP: ip}}},
	}
}

func TestWorkloadNameStripsGeneratedSuffixes(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		pod  *corev1.Pod
		want string
	}{
		"deployment": {
			callerPod("ai", "litellm-7686b75795-x2k9p", "", ctrlRef("ReplicaSet", "litellm-7686b75795"), map[string]string{"pod-template-hash": "7686b75795"}, now),
			"ai/litellm",
		},
		"replicaset without a hash label keeps its name": {
			callerPod("ai", "rs-abc-x", "", ctrlRef("ReplicaSet", "rs-abc"), nil, now),
			"ai/rs-abc",
		},
		"cronjob": {
			callerPod("news-analyzer", "news-analyzer-summarizer-batch-29935410-q8z7d", "", ctrlRef("Job", "news-analyzer-summarizer-batch-29935410"), nil, now),
			"news-analyzer/news-analyzer-summarizer-batch",
		},
		"job started by hand keeps its name": {
			callerPod("daemon", "feed-sync-manual-x1-abcde", "", ctrlRef("Job", "feed-sync-manual-x1"), nil, now),
			"daemon/feed-sync-manual-x1",
		},
		"statefulset": {
			callerPod("loom-hub", "qdrant-0", "", ctrlRef("StatefulSet", "qdrant"), nil, now),
			"loom-hub/qdrant",
		},
		"bare pod": {
			callerPod("labs", "Scratch-Pod", "", nil, nil, now),
			"labs/scratch-pod",
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, workloadName(tc.pod))
		})
	}
}

// startTestCallerIndex runs the real informer over a fake clientset.
func startTestCallerIndex(t *testing.T, objs ...*corev1.Pod) (*PodCallerIndex, *k8sfake.Clientset) {
	t.Helper()
	cs := k8sfake.NewClientset()
	for _, o := range objs {
		_, err := cs.CoreV1().Pods(o.Namespace).Create(context.Background(), o, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	factory := informers.NewSharedInformerFactory(cs, 0)
	idx, err := newPodCallerIndex(factory)
	require.NoError(t, err)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); factory.Shutdown() })
	factory.Start(stop)
	require.True(t, cache.WaitForCacheSync(stop, idx.hasSynced))
	return idx, cs
}

func TestPodCallerIndexResolvesPeers(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	done := callerPod("ops", "reaper-29934210-abc", "10.42.29.144", ctrlRef("Job", "reaper-29934210"), nil, old)
	done.Status.Phase = corev1.PodSucceeded
	hostA := callerPod("kube-system", "node-exporter-a", "192.168.50.151", ctrlRef("DaemonSet", "node-exporter"), nil, old)
	hostA.Spec.HostNetwork = true
	hostB := callerPod("monitoring", "promtail-a", "192.168.50.151", ctrlRef("DaemonSet", "promtail"), nil, old)
	hostB.Spec.HostNetwork = true
	terminating := callerPod("labs", "old-pod", "10.42.5.93", nil, nil, old)
	idx, _ := startTestCallerIndex(t,
		callerPod("loom-mills", "loom-mills-operator-85bff98d59-abcde", "10.42.1.171", ctrlRef("ReplicaSet", "loom-mills-operator-85bff98d59"), map[string]string{"pod-template-hash": "85bff98d59"}, old),
		// The IP a finished Job pod still lists now belongs to a running pod.
		done,
		callerPod("daemon", "daemon-worker-5fcb8546c-zz", "10.42.29.144", ctrlRef("ReplicaSet", "daemon-worker-5fcb8546c"), map[string]string{"pod-template-hash": "5fcb8546c"}, time.Now()),
		hostA, hostB,
		// Two running pods on one IP while one terminates: the newer wins.
		terminating,
		callerPod("ai", "litellm-7686b75795-x", "10.42.5.93", ctrlRef("ReplicaSet", "litellm-7686b75795"), map[string]string{"pod-template-hash": "7686b75795"}, time.Now()),
	)

	for addr, want := range map[string][2]string{
		"10.42.1.171:36158":    {"loom-mills/loom-mills-operator", callerLookupResolved},
		"10.42.1.171":          {"loom-mills/loom-mills-operator", callerLookupResolved},
		"10.42.29.144:40000":   {"daemon/daemon-worker", callerLookupResolved},
		"10.42.5.93:1":         {"ai/litellm", callerLookupResolved},
		"192.168.50.151:52000": {"", callerLookupHostNetwork},
		"10.42.9.9:1234":       {"", callerLookupUnknown},
		"127.0.0.1:1234":       {"", callerLookupUnknown},
		"@":                    {"", callerLookupUnknown},
	} {
		name, result := idx.workloadFor(addr)
		assert.Equal(t, want, [2]string{name, result}, addr)
	}

	var nilIdx *PodCallerIndex
	_, result := nilIdx.workloadFor("10.42.1.171:1")
	assert.Equal(t, callerLookupDisabled, result)
}

func TestStripPodKeepsOnlyWhatTheIndexReads(t *testing.T) {
	pod := callerPod("ai", "litellm-7686b75795-x", "10.42.5.93", ctrlRef("ReplicaSet", "litellm-7686b75795"),
		map[string]string{"pod-template-hash": "7686b75795", "app": "litellm"}, time.Now())
	pod.Annotations = map[string]string{"big": "annotation"}
	pod.Spec.Containers = []corev1.Container{{Name: "c", Image: "i", Env: []corev1.EnvVar{{Name: "SECRET", Value: "x"}}}}
	out, err := stripPod(pod)
	require.NoError(t, err)
	p := out.(*corev1.Pod)
	assert.Empty(t, p.Spec.Containers)
	assert.Empty(t, p.Annotations)
	assert.Equal(t, map[string]string{"pod-template-hash": "7686b75795"}, p.Labels)
	assert.Equal(t, "ai/litellm", workloadName(p))
	ips, err := podIPIndexFunc(p)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.42.5.93"}, ips)
}

// qosWorkloadProxy is a proxy whose caller map and pod index are set.
func qosWorkloadProxy(t *testing.T, idx *PodCallerIndex, policy string) *Proxy {
	t.Helper()
	p := &Proxy{callerIndex: idx}
	if policy != "" {
		path := filepath.Join(t.TempDir(), "qos.yaml")
		require.NoError(t, os.WriteFile(path, []byte(policy), 0o600))
		p.qos = newQoSResolver(path)
	}
	return p
}

func workloadReq(remote, ua, caller string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.RemoteAddr = remote
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	if caller != "" {
		r.Header.Set(headerCaller, caller)
	}
	return r
}

func TestResolveQoSNamesTheCallerFromItsWorkload(t *testing.T) {
	RegisterMetrics()
	old := time.Now().Add(-time.Hour)
	idx, _ := startTestCallerIndex(t,
		callerPod("loom-mills", "loom-mills-operator-85bff98d59-abcde", "10.42.1.171", ctrlRef("ReplicaSet", "loom-mills-operator-85bff98d59"), map[string]string{"pod-template-hash": "85bff98d59"}, old),
		callerPod("ai", "litellm-7686b75795-x", "10.42.5.93", ctrlRef("ReplicaSet", "litellm-7686b75795"), map[string]string{"pod-template-hash": "7686b75795"}, old),
		callerPod("news-analyzer", "news-analyzer-summarizer-batch-29935410-q", "10.42.29.222", ctrlRef("Job", "news-analyzer-summarizer-batch-29935410"), nil, old),
	)
	p := qosWorkloadProxy(t, idx, `callers:
  loom-mills/loom-mills-operator: background
  news-analyzer/news-analyzer-summarizer-batch: background
  hud: batch
`)

	t.Run("mapped workload", func(t *testing.T) {
		before := testutil.ToFloat64(callerWorkloadLookupsTotal.WithLabelValues(callerLookupResolved))
		d := p.resolveQoS(workloadReq("10.42.1.171:5000", "Go-http-client/1.1", ""), "")
		assert.Equal(t, qosBackground, d.class)
		assert.Equal(t, qosSourceWorkload, d.source)
		assert.Equal(t, "loom-mills/loom-mills-operator", d.caller)
		assert.Equal(t, "loom-mills/loom-mills-operator", d.workload)
		assert.Equal(t, before+1, testutil.ToFloat64(callerWorkloadLookupsTotal.WithLabelValues(callerLookupResolved)))
	})
	t.Run("cronjob", func(t *testing.T) {
		d := p.resolveQoS(workloadReq("10.42.29.222:5000", "AsyncOpenAI/Python 1.107.2", ""), "")
		assert.Equal(t, qosBackground, d.class)
		assert.Equal(t, "news-analyzer/news-analyzer-summarizer-batch", d.caller)
	})
	t.Run("LiteLLM stays interactive", func(t *testing.T) {
		d := p.resolveQoS(workloadReq("10.42.5.93:5000", "AsyncOpenAI/Python 2.33.0", ""), "")
		assert.Equal(t, qosInteractive, d.class)
		assert.Equal(t, qosSourceDefault, d.source)
		assert.Equal(t, "ai/litellm", d.caller, "an unmapped workload is still the recorded caller")
	})
	t.Run("header wins over the workload", func(t *testing.T) {
		r := workloadReq("10.42.1.171:5000", "Go-http-client/1.1", "hud")
		d := p.resolveQoS(r, "")
		assert.Equal(t, qosBatch, d.class)
		assert.Equal(t, qosSourceCaller, d.source)
		assert.Equal(t, "hud", d.caller)
		assert.Empty(t, d.workload, "no lookup when the header names the caller")
		assert.Equal(t, callerLookupHeader, d.workloadLookup)
		assert.Empty(t, r.Header.Get(headerCaller), "the header is stripped")
	})
	t.Run("an unmapped header does not fall back to the workload", func(t *testing.T) {
		d := p.resolveQoS(workloadReq("10.42.1.171:5000", "", "someone-else"), "")
		assert.Equal(t, qosInteractive, d.class)
		assert.Equal(t, "someone-else", d.caller)
	})
	t.Run("unknown source falls back to the user agent", func(t *testing.T) {
		d := p.resolveQoS(workloadReq("10.42.77.1:5000", "hud/2.0", ""), "")
		assert.Equal(t, qosBatch, d.class)
		assert.Equal(t, qosSourceCaller, d.source)
		assert.Equal(t, "hud", d.caller)
		assert.Equal(t, callerLookupUnknown, d.workloadLookup)
	})
	t.Run("class header still wins", func(t *testing.T) {
		r := workloadReq("10.42.1.171:5000", "", "")
		r.Header.Set(headerQoS, "interactive")
		d := p.resolveQoS(r, "")
		assert.Equal(t, qosInteractive, d.class)
		assert.Equal(t, qosSourceHeader, d.source)
	})
}

func TestResolveQoSWithoutAnIndexBehavesAsBefore(t *testing.T) {
	RegisterMetrics()
	p := qosWorkloadProxy(t, nil, "callers:\n  loom-mills: background\n")
	d := p.resolveQoS(workloadReq("10.42.1.171:5000", "loom-mills/1.4", ""), "")
	assert.Equal(t, qosBackground, d.class)
	assert.Equal(t, qosSourceCaller, d.source)
	assert.Equal(t, "loom-mills", d.caller)
	assert.Equal(t, callerLookupDisabled, d.workloadLookup)
}

// The request path names callers from the informer's cache: serving requests
// never calls the API server for pods.
func TestCallerWorkloadMakesNoAPICallOnTheRequestPath(t *testing.T) {
	RegisterMetrics()
	idx, cs := startTestCallerIndex(t,
		callerPod("loom-mills", "loom-mills-operator-85bff98d59-abcde", "10.42.1.171", ctrlRef("ReplicaSet", "loom-mills-operator-85bff98d59"), map[string]string{"pod-template-hash": "85bff98d59"}, time.Now()),
	)
	home := rerouteModel("home", 900, aiv1alpha2.ModelPhaseReady, nil)
	f := newRerouteFixture(t, home)
	f.p.callerIndex = idx
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	t.Cleanup(upstream.Close)
	f.p.directLoadTargets.Store("home", upstream.URL)

	before := len(cs.Actions())
	for i := 0; i < 5; i++ {
		req := chatReq("home")
		req.RemoteAddr = "10.42.1.171:4000"
		rec := f.serve(t, req)
		require.Equal(t, http.StatusOK, rec.Code)
	}
	assert.Equal(t, before, len(cs.Actions()), "no clientset call while serving: %v", cs.Actions()[before:])
}

func TestNewPodCallerIndexNeedsListAndWatchOnPods(t *testing.T) {
	for name, tc := range map[string]struct {
		allow map[string]bool
		err   error
	}{
		"watch denied": {allow: map[string]bool{"list": true}},
		"list denied":  {allow: map[string]bool{"watch": true}},
		"review fails": {err: errors.New("forbidden")},
	} {
		t.Run(name, func(t *testing.T) {
			direct := fake.NewClientBuilder().WithScheme(Scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					review, ok := obj.(*authorizationv1.SelfSubjectAccessReview)
					if !ok {
						return c.Create(ctx, obj, opts...)
					}
					if tc.err != nil {
						return tc.err
					}
					attrs := review.Spec.ResourceAttributes
					assert.Equal(t, "pods", attrs.Resource)
					assert.Empty(t, attrs.Namespace, "the check is cluster-wide")
					review.Status.Allowed = tc.allow[attrs.Verb]
					return nil
				},
			}).Build()
			cs := k8sfake.NewClientset()
			idx, err := NewPodCallerIndex(context.Background(), cs, direct, time.Second)
			require.Error(t, err)
			assert.Nil(t, idx)
			assert.Empty(t, cs.Actions(), "no informer starts without the permission")
		})
	}

	t.Run("allowed", func(t *testing.T) {
		direct := fake.NewClientBuilder().WithScheme(Scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if review, ok := obj.(*authorizationv1.SelfSubjectAccessReview); ok {
					review.Status.Allowed = true
					return nil
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
		cs := k8sfake.NewClientset(callerPod("ai", "litellm-7686b75795-x", "10.42.5.93", ctrlRef("ReplicaSet", "litellm-7686b75795"), map[string]string{"pod-template-hash": "7686b75795"}, time.Now()))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		idx, err := NewPodCallerIndex(ctx, cs, direct, 5*time.Second)
		require.NoError(t, err)
		defer idx.Stop()
		name, result := idx.workloadFor("10.42.5.93:1")
		assert.Equal(t, "ai/litellm", name)
		assert.Equal(t, callerLookupResolved, result)
	})
}

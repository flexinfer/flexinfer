package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Caller names from the source workload (E1 of the December round,
// .loom/local/flexinfer/10-research-gfx1100-gfx906-december-round-2026-12-01.md §6.2).
//
// No consumer sends X-FlexInfer-Caller, so the caller map in ConfigMap
// flexinfer-proxy-qos had nothing to match. When a request carries no
// X-FlexInfer-Caller header, the proxy names the caller from the pod that
// opened the connection: "<namespace>/<workload>", for example
// "loom-mills/loom-mills-operator" or "news-analyzer/news-analyzer-summarizer-batch".
// The workload is the pod's controller with the generated parts removed:
//
//   - a ReplicaSet created by a Deployment drops its pod-template-hash suffix
//     (litellm-7686b75795 → litellm);
//   - a Job created by a CronJob drops its schedule suffix, a dash and 8 or
//     more digits (news-analyzer-summarizer-batch-29935410 →
//     news-analyzer-summarizer-batch); a Job started by hand from a CronJob
//     keeps its own name;
//   - a StatefulSet, DaemonSet or any other controller keeps its name;
//   - a pod with no controller is named by itself.
//
// The source pod is found by the connection's peer IP in an informer cache of
// pods across the cluster, never by an API call: the request path has been
// off the API server since !1161/!1162. A peer that is not a running pod's IP
// (another host, a node address, a pod not yet in the cache) and a peer that
// is a host-network address (shared by every host-network pod on the node)
// name no workload; the caller falls back to the User-Agent product token as
// before. Requests that come through LiteLLM or an ingress controller are
// named after that hop ("ai/litellm"), which keeps them interactive unless the
// map names it.
//
// The cache needs list and watch on pods in every namespace (ClusterRole
// <fullname>-proxy, chart value proxy.callerWorkload.enabled). Without that
// permission the index is not started and every request resolves exactly as
// it did before E1.

// podIPIndex is the informer index from pod IP to pods.
const podIPIndex = "podIP"

// cronJobSuffix matches the schedule suffix a CronJob appends to the Jobs it
// creates (the scheduled time in minutes since the epoch).
var cronJobSuffix = regexp.MustCompile(`^(.+)-[0-9]{8,}$`)

// Results of a workload lookup, the result label of
// flexinfer_proxy_caller_workload_lookups_total.
const (
	callerLookupHeader      = "header"       // X-FlexInfer-Caller set; no lookup
	callerLookupResolved    = "resolved"     // the peer is a running pod
	callerLookupHostNetwork = "host_network" // the peer is a host-network address
	callerLookupUnknown     = "unknown"      // no running pod has the peer's IP
	callerLookupDisabled    = "disabled"     // no index (permission missing, off switch, not synced)
)

// PodCallerIndex resolves a peer address to its workload name from a pod
// informer cache.
type PodCallerIndex struct {
	indexer   cache.Indexer
	hasSynced func() bool
	stop      context.CancelFunc
}

// Stop ends the index's informer.
func (x *PodCallerIndex) Stop() {
	if x != nil && x.stop != nil {
		x.stop()
	}
}

// workloadFor names the workload whose pod has the address's IP. remoteAddr is
// http.Request.RemoteAddr ("ip:port") or a bare IP.
func (x *PodCallerIndex) workloadFor(remoteAddr string) (name, result string) {
	if x == nil || x.indexer == nil || (x.hasSynced != nil && !x.hasSynced()) {
		return "", callerLookupDisabled
	}
	ip := remoteAddr
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		ip = host
	}
	if net.ParseIP(ip) == nil {
		return "", callerLookupUnknown
	}
	objs, err := x.indexer.ByIndex(podIPIndex, ip)
	if err != nil || len(objs) == 0 {
		return "", callerLookupUnknown
	}
	var best *corev1.Pod
	hostNetwork := false
	for _, o := range objs {
		pod, ok := o.(*corev1.Pod)
		if !ok {
			continue
		}
		if pod.Spec.HostNetwork {
			hostNetwork = true
			continue
		}
		// Two live pods can briefly share an IP while one terminates; the
		// newer one is the one that can still open connections.
		if best == nil || pod.CreationTimestamp.After(best.CreationTimestamp.Time) {
			best = pod
		}
	}
	if best == nil {
		if hostNetwork {
			return "", callerLookupHostNetwork
		}
		return "", callerLookupUnknown
	}
	return workloadName(best), callerLookupResolved
}

// workloadName is "<namespace>/<workload>", lower-cased (see the package
// comment above for how the workload is derived).
func workloadName(pod *corev1.Pod) string {
	name := pod.Name
	if ref := metav1.GetControllerOf(pod); ref != nil {
		name = ref.Name
		switch ref.Kind {
		case "ReplicaSet":
			if hash := pod.Labels["pod-template-hash"]; hash != "" {
				name = strings.TrimSuffix(name, "-"+hash)
			}
		case "Job":
			if m := cronJobSuffix.FindStringSubmatch(name); m != nil {
				name = m[1]
			}
		}
	}
	return strings.ToLower(pod.Namespace + "/" + name)
}

// podIPIndexFunc indexes a pod under each of its IPs while it can hold a
// connection. A Succeeded or Failed pod keeps its IP in status after the
// network has handed it to another pod, so it is left out.
func podIPIndexFunc(obj any) ([]string, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return nil, nil
	}
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil, nil
	}
	var ips []string
	seen := map[string]bool{}
	for _, pip := range pod.Status.PodIPs {
		if pip.IP != "" && !seen[pip.IP] {
			seen[pip.IP] = true
			ips = append(ips, pip.IP)
		}
	}
	if pod.Status.PodIP != "" && !seen[pod.Status.PodIP] {
		ips = append(ips, pod.Status.PodIP)
	}
	return ips, nil
}

// stripPod keeps only what the index and workloadName read, so the cache of
// every pod in the cluster stays small (about 600 pods on k3s).
func stripPod(obj any) (any, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil
	}
	out := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              pod.Name,
			Namespace:         pod.Namespace,
			UID:               pod.UID,
			ResourceVersion:   pod.ResourceVersion,
			CreationTimestamp: pod.CreationTimestamp,
		},
		Spec: corev1.PodSpec{HostNetwork: pod.Spec.HostNetwork},
		Status: corev1.PodStatus{
			Phase:  pod.Status.Phase,
			PodIP:  pod.Status.PodIP,
			PodIPs: pod.Status.PodIPs,
		},
	}
	if hash := pod.Labels["pod-template-hash"]; hash != "" {
		out.Labels = map[string]string{"pod-template-hash": hash}
	}
	if ref := metav1.GetControllerOf(pod); ref != nil {
		out.OwnerReferences = []metav1.OwnerReference{*ref}
	}
	return out, nil
}

// newPodCallerIndex builds the index over an informer factory's pod
// informer. The factory must be started by the caller.
func newPodCallerIndex(factory informers.SharedInformerFactory) (*PodCallerIndex, error) {
	inf := factory.Core().V1().Pods().Informer()
	if err := inf.SetTransform(stripPod); err != nil {
		return nil, fmt.Errorf("set pod transform: %w", err)
	}
	if err := inf.AddIndexers(cache.Indexers{podIPIndex: podIPIndexFunc}); err != nil {
		return nil, fmt.Errorf("add pod IP index: %w", err)
	}
	return &PodCallerIndex{indexer: inf.GetIndexer(), hasSynced: inf.HasSynced}, nil
}

// NewPodCallerIndex starts a cluster-wide pod informer and returns the index
// the proxy names callers from. It returns an error, and the caller should run
// without one (today's behaviour), if the proxy may not list and watch pods in
// every namespace or the informer does not sync within syncTimeout. The
// informer runs until ctx ends.
func NewPodCallerIndex(ctx context.Context, cs kubernetes.Interface, direct client.Client, syncTimeout time.Duration) (*PodCallerIndex, error) {
	// Without watch an informer still syncs from its initial LIST and then
	// never changes, so check the permission instead of trusting the sync
	// (the same gate as NewCachedReadClient).
	for _, verb := range []string{"list", "watch"} {
		review := &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authorizationv1.ResourceAttributes{
					Verb:     verb,
					Resource: "pods",
				},
			},
		}
		if err := direct.Create(ctx, review); err != nil {
			return nil, fmt.Errorf("check %s on pods: %w", verb, err)
		}
		if !review.Status.Allowed {
			return nil, fmt.Errorf("not allowed to %s pods in every namespace", verb)
		}
	}
	factory := informers.NewSharedInformerFactory(cs, 0)
	idx, err := newPodCallerIndex(factory)
	if err != nil {
		return nil, err
	}
	// The informer runs until ctx ends or Stop is called.
	informerCtx, stop := context.WithCancel(ctx)
	idx.stop = stop
	factory.Start(informerCtx.Done())
	syncCtx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(syncCtx.Done(), idx.hasSynced) {
		idx.Stop()
		factory.Shutdown()
		return nil, fmt.Errorf("pod informer did not sync within %s", syncTimeout)
	}
	slog.Info("caller workload index ready", "pods", len(idx.indexer.ListKeys()))
	return idx, nil
}

// callerWorkload names the request's source workload, or "" with the reason
// it could not.
func (p *Proxy) callerWorkload(r *http.Request) (string, string) {
	if p == nil || p.callerIndex == nil {
		return "", callerLookupDisabled
	}
	return p.callerIndex.workloadFor(r.RemoteAddr)
}

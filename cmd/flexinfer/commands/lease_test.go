package commands

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

const (
	leaseTestGroup = "7900xtx-textgen"
	leaseTestNode  = "cblevins-7900xtx"
)

func stubLeaseEnv(t *testing.T) {
	t.Helper()
	stubInClusterConfig(t)
	stubNotifyContext(t)
	origNs, origUser := namespace, currentUserFn
	namespace = "flexinfer-system"
	currentUserFn = func() string { return "testuser" }
	o := struct {
		owner, node, name   string
		prio                int32
		ttl, wt, settle, mh time.Duration
		wait                bool
		poll, grace         time.Duration
		renew               func(time.Duration) time.Duration
		child               func([]string, []string, io.Reader, io.Writer, io.Writer) (childProc, error)
	}{leaseOwner, leaseNode, leaseName, leasePriority, leaseTTL, leaseWaitTimeout, leaseSettle, leaseMaxHold, leaseWait,
		leasePollInterval, leaseStopGrace, leaseRenewEvery, startChildFn}
	leaseOwner, leaseNode, leaseName, leasePriority = "", "", "", 0
	leaseTTL, leaseWaitTimeout, leaseSettle, leaseMaxHold, leaseWait = 20*time.Minute, time.Second, 0, 0, false
	leasePollInterval, leaseStopGrace = 5*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() {
		namespace, currentUserFn = origNs, origUser
		leaseOwner, leaseNode, leaseName, leasePriority = o.owner, o.node, o.name, o.prio
		leaseTTL, leaseWaitTimeout, leaseSettle, leaseMaxHold, leaseWait = o.ttl, o.wt, o.settle, o.mh, o.wait
		leasePollInterval, leaseStopGrace, leaseRenewEvery, startChildFn = o.poll, o.grace, o.renew, o.child
	})
}

func leaseTestModel(name string, prio int32, phase aiv1alpha2.ModelPhase) *aiv1alpha2.Model {
	p := prio
	return &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "flexinfer-system"},
		Spec: aiv1alpha2.ModelSpec{
			GPU:          &aiv1alpha2.GPUSpec{Shared: leaseTestGroup, Priority: &p},
			NodeSelector: map[string]string{"kubernetes.io/hostname": leaseTestNode},
		},
		Status: aiv1alpha2.ModelStatus{Phase: phase},
	}
}

func leaseTestPod(name string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "flexinfer-system",
			Labels: map[string]string{constants.LabelGPUGroup: leaseTestGroup}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func getLease(t *testing.T, c client.Client, name string) (*aiv1alpha2.GPULease, error) {
	t.Helper()
	l := &aiv1alpha2.GPULease{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: "flexinfer-system", Name: name}, l)
	return l, err
}

// holdTestCmd parses args the way cobra does for `lease hold`, so
// ArgsLenAtDash is set; the lease flags are package globals set by the test.
func holdTestCmd(args ...string) (*cobra.Command, *strings.Builder) {
	out := &strings.Builder{}
	c := &cobra.Command{Use: "hold", Args: cobra.MinimumNArgs(2), RunE: runLeaseHold, SilenceUsage: true, SilenceErrors: true}
	c.SetArgs(args)
	c.SetOut(out)
	c.SetErr(out)
	c.SetIn(strings.NewReader(""))
	return c, out
}

func TestResolvedLeaseName(t *testing.T) {
	stubLeaseEnv(t)
	if got := resolvedLeaseName("Science Compute", leaseTestGroup); got != "science-compute-7900xtx-textgen" {
		t.Fatalf("name = %q", got)
	}
	leaseName = "explicit"
	if got := resolvedLeaseName("x", leaseTestGroup); got != "explicit" {
		t.Fatalf("--name ignored: %q", got)
	}
}

func TestGroupBlockers(t *testing.T) {
	gone := metav1.Now()
	terminating := leaseTestPod("wan-abc", corev1.PodRunning)
	terminating.DeletionTimestamp = &gone
	v := &groupView{
		Group: leaseTestGroup,
		Models: []*aiv1alpha2.Model{
			leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseReady),
			leaseTestModel("image", 500, aiv1alpha2.ModelPhaseLoading),
			leaseTestModel("parked", 500, aiv1alpha2.ModelPhasePreempted),
			leaseTestModel("idle", 250, aiv1alpha2.ModelPhaseIdle),
		},
		Pods: []corev1.Pod{*leaseTestPod("warm-xyz", corev1.PodRunning), *terminating, *leaseTestPod("done", corev1.PodSucceeded)},
	}
	got := map[string]string{}
	for _, b := range v.blockers() {
		got[b.What] = b.Reason
	}
	want := map[string]string{
		"model/warm": "phase Ready", "model/image": "phase Loading",
		"pod/warm-xyz": "pod Running", "pod/wan-abc": "terminating",
	}
	if len(got) != len(want) {
		t.Fatalf("blockers = %v, want %v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("blocker %s = %q, want %q (all: %v)", k, got[k], w, got)
		}
	}
	if v.pinnedNode() != leaseTestNode {
		t.Fatalf("pinned node = %q", v.pinnedNode())
	}
}

func TestLeaseAcquire_CreatesLeaseWithDefaults(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseReady),
		leaseTestModel("image", 500, aiv1alpha2.ModelPhaseIdle),
	).Build()
	stubClient(t, c)
	leasePriority = 600
	leaseTTL = 2 * time.Hour
	cmd, out, _ := newTestCmd()
	before := time.Now()
	if err := runLeaseAcquire(cmd, []string{leaseTestGroup}); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	l, err := getLease(t, c, "testuser-"+leaseTestGroup)
	if err != nil {
		t.Fatalf("lease not created: %v", err)
	}
	if l.Spec.Group != leaseTestGroup || l.Spec.Owner != "testuser" || l.Spec.Node != leaseTestNode {
		t.Fatalf("spec = %+v", l.Spec)
	}
	if l.Spec.Priority == nil || *l.Spec.Priority != 600 {
		t.Fatalf("priority = %v", l.Spec.Priority)
	}
	if l.Spec.ExpiresAt == nil || l.Spec.ExpiresAt.Time.Before(before.Add(2*time.Hour-2*time.Second)) {
		t.Fatalf("expiresAt = %v", l.Spec.ExpiresAt)
	}
	if l.Labels[constants.LabelGPULeaseGroup] != leaseTestGroup {
		t.Fatalf("labels = %v", l.Labels)
	}
	if !strings.Contains(out.String(), "holds "+leaseTestGroup) {
		t.Fatalf("output = %q", out.String())
	}
}

func TestLeaseAcquire_RefusesWhenAMemberOutranksTheLease(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("workhorse", 900, aiv1alpha2.ModelPhaseReady),
		leaseTestModel("other", 500, aiv1alpha2.ModelPhaseIdle),
	).Build()
	stubClient(t, c)
	leasePriority = 600
	cmd, _, _ := newTestCmd()
	err := runLeaseAcquire(cmd, []string{leaseTestGroup})
	if err == nil || !strings.Contains(err.Error(), "workhorse (900)") {
		t.Fatalf("err = %v, want refusal naming the 900 member", err)
	}
	if _, err := getLease(t, c, "testuser-"+leaseTestGroup); !apierrors.IsNotFound(err) {
		t.Fatalf("a lease was created despite the refusal: %v", err)
	}
}

func TestLeaseAcquire_RefusesAnotherHolderButIgnoresExpired(t *testing.T) {
	stubLeaseEnv(t)
	past := metav1.NewTime(time.Now().Add(-time.Minute))
	future := metav1.NewTime(time.Now().Add(time.Hour))
	mk := func(name string, exp metav1.Time) *aiv1alpha2.GPULease {
		return &aiv1alpha2.GPULease{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "flexinfer-system"},
			Spec:       aiv1alpha2.GPULeaseSpec{Group: leaseTestGroup, Owner: name, ExpiresAt: &exp},
		}
	}
	model := leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseIdle)

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(model, mk("old", past)).Build()
	stubClient(t, c)
	cmd, _, _ := newTestCmd()
	if err := runLeaseAcquire(cmd, []string{leaseTestGroup}); err != nil {
		t.Fatalf("an expired lease must not block: %v", err)
	}

	c2 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseIdle), mk("finetune", future)).Build()
	stubClient(t, c2)
	err := runLeaseAcquire(cmd, []string{leaseTestGroup})
	if err == nil || !strings.Contains(err.Error(), `"finetune"`) {
		t.Fatalf("err = %v, want refusal naming the active holder", err)
	}
}

func TestLeaseAcquire_RefusesDuringGamingSession(t *testing.T) {
	stubLeaseEnv(t)
	gs := &aiv1alpha2.GamingSession{
		ObjectMeta: metav1.ObjectMeta{Name: "gaming-" + leaseTestNode, Namespace: "flexinfer-system"},
		Spec:       aiv1alpha2.GamingSessionSpec{NodeName: leaseTestNode},
		Status:     aiv1alpha2.GamingSessionStatus{Phase: aiv1alpha2.GamingSessionActive},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseIdle), gs).Build()
	stubClient(t, c)
	cmd, _, _ := newTestCmd()
	if err := runLeaseAcquire(cmd, []string{leaseTestGroup}); err == nil || !strings.Contains(err.Error(), "gaming session") {
		t.Fatalf("err = %v, want gaming refusal", err)
	}
}

func TestLeaseAcquire_RejectsShortTTLAndUnknownGroup(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	stubClient(t, c)
	cmd, _, _ := newTestCmd()
	leaseTTL = time.Minute
	if err := runLeaseAcquire(cmd, []string{leaseTestGroup}); err == nil || !strings.Contains(err.Error(), "minimum") {
		t.Fatalf("err = %v, want TTL refusal", err)
	}
	leaseTTL = time.Hour
	if err := runLeaseAcquire(cmd, []string{"nope"}); err == nil || !strings.Contains(err.Error(), `gpu.shared="nope"`) {
		t.Fatalf("err = %v, want unknown-group refusal", err)
	}
}

func TestLeaseRelease(t *testing.T) {
	stubLeaseEnv(t)
	l := &aiv1alpha2.GPULease{
		ObjectMeta: metav1.ObjectMeta{Name: "testuser-" + leaseTestGroup, Namespace: "flexinfer-system"},
		Spec:       aiv1alpha2.GPULeaseSpec{Group: leaseTestGroup},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(l).Build()
	stubClient(t, c)
	cmd, out, _ := newTestCmd()
	if err := runLeaseRelease(cmd, []string{leaseTestGroup}); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := getLease(t, c, l.Name); !apierrors.IsNotFound(err) {
		t.Fatalf("lease still there: %v", err)
	}
	if err := runLeaseRelease(cmd, []string{leaseTestGroup}); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if !strings.Contains(out.String(), "already released") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestLeaseStatus_ShowsLeaseAndHolders(t *testing.T) {
	stubLeaseEnv(t)
	exp := metav1.NewTime(time.Now().Add(time.Hour))
	p := int32(600)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseReady),
		&aiv1alpha2.GPULease{
			ObjectMeta: metav1.ObjectMeta{Name: "science-" + leaseTestGroup, Namespace: "flexinfer-system"},
			Spec:       aiv1alpha2.GPULeaseSpec{Group: leaseTestGroup, Owner: "science", Priority: &p, ExpiresAt: &exp},
		},
	).Build()
	stubClient(t, c)
	cmd, out, _ := newTestCmd()
	if err := runLeaseStatus(cmd, nil); err != nil {
		t.Fatalf("status: %v", err)
	}
	s := out.String()
	for _, want := range []string{"science-" + leaseTestGroup, "600", "true", "card held by", "model/warm"} {
		if !strings.Contains(s, want) {
			t.Fatalf("status output missing %q:\n%s", want, s)
		}
	}
}

// fakeChild blocks until signalled or released, and records signals.
type fakeChild struct {
	mu      sync.Mutex
	signals []os.Signal
	exit    chan error
}

func newFakeChild() *fakeChild { return &fakeChild{exit: make(chan error, 1)} }

func (f *fakeChild) Wait() error { return <-f.exit }
func (f *fakeChild) Signal(s os.Signal) error {
	f.mu.Lock()
	f.signals = append(f.signals, s)
	f.mu.Unlock()
	if s == syscall.SIGTERM {
		select {
		case f.exit <- errors.New("terminated"):
		default:
		}
	}
	return nil
}

func TestLeaseHold_RunsCommandThenReleases(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhasePreempted),
	).Build()
	stubClient(t, c)
	leaseOwner = "science-compute"
	var gotArgv, gotEnv []string
	var leaseDuringRun error
	startChildFn = func(argv, env []string, _ io.Reader, _, _ io.Writer) (childProc, error) {
		gotArgv, gotEnv = argv, env
		_, leaseDuringRun = getLease(t, c, "science-compute-"+leaseTestGroup)
		ch := newFakeChild()
		ch.exit <- nil
		return ch, nil
	}
	cmd, out := holdTestCmd(leaseTestGroup, "--", "claude", "remote-control")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hold: %v\n%s", err, out)
	}
	if strings.Join(gotArgv, " ") != "claude remote-control" {
		t.Fatalf("argv = %v", gotArgv)
	}
	if leaseDuringRun != nil {
		t.Fatalf("lease missing while the command ran: %v", leaseDuringRun)
	}
	env := strings.Join(gotEnv, "\n")
	for _, want := range []string{"FLEXINFER_LEASE_NAME=science-compute-" + leaseTestGroup, "FLEXINFER_LEASE_NODE=" + leaseTestNode} {
		if !strings.Contains(env, want) {
			t.Fatalf("env missing %s", want)
		}
	}
	if _, err := getLease(t, c, "science-compute-"+leaseTestGroup); !apierrors.IsNotFound(err) {
		t.Fatalf("lease not released: %v", err)
	}
}

func TestLeaseHold_WaitsForTheCardAndReleasesOnTimeout(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseReady),
	).Build()
	stubClient(t, c)
	leaseWaitTimeout = 30 * time.Millisecond
	started := false
	startChildFn = func([]string, []string, io.Reader, io.Writer, io.Writer) (childProc, error) {
		started = true
		return nil, errors.New("must not start")
	}
	cmd, out := holdTestCmd(leaseTestGroup, "--", "true")
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "card still held") {
		t.Fatalf("err = %v, want wait timeout\n%s", err, out)
	}
	if started {
		t.Fatal("command started while the card was held")
	}
	if _, err := getLease(t, c, "testuser-"+leaseTestGroup); !apierrors.IsNotFound(err) {
		t.Fatalf("lease left behind after the timeout: %v", err)
	}
}

func TestLeaseHold_StopsCommandWhenLeaseIsDeleted(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseIdle),
	).Build()
	stubClient(t, c)
	leaseRenewEvery = func(time.Duration) time.Duration { return 10 * time.Millisecond }
	child := newFakeChild()
	startChildFn = func([]string, []string, io.Reader, io.Writer, io.Writer) (childProc, error) {
		// The owner takes the card back while the command runs.
		l := &aiv1alpha2.GPULease{ObjectMeta: metav1.ObjectMeta{Name: "testuser-" + leaseTestGroup, Namespace: "flexinfer-system"}}
		if err := c.Delete(context.Background(), l); err != nil {
			t.Errorf("delete: %v", err)
		}
		return child, nil
	}
	cmd, out := holdTestCmd(leaseTestGroup, "--", "sleep", "1000")
	err := cmd.Execute()
	if !errors.Is(err, errLeaseRevoked) {
		t.Fatalf("err = %v, want errLeaseRevoked\n%s", err, out)
	}
	child.mu.Lock()
	defer child.mu.Unlock()
	if len(child.signals) == 0 || child.signals[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want SIGTERM", child.signals)
	}
	if _, err := getLease(t, c, "testuser-"+leaseTestGroup); !apierrors.IsNotFound(err) {
		t.Fatalf("renewal recreated the deleted lease: %v", err)
	}
}

func TestLeaseHold_RenewsTheLease(t *testing.T) {
	stubLeaseEnv(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		leaseTestModel("warm", 300, aiv1alpha2.ModelPhaseIdle),
	).Build()
	stubClient(t, c)
	leaseRenewEvery = func(time.Duration) time.Duration { return 5 * time.Millisecond }
	base := time.Now()
	var mu sync.Mutex
	offset := time.Duration(0)
	origNow := leaseNowFn
	leaseNowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return base.Add(offset) }
	t.Cleanup(func() { leaseNowFn = origNow })

	child := newFakeChild()
	var first *metav1.Time
	startChildFn = func([]string, []string, io.Reader, io.Writer, io.Writer) (childProc, error) {
		l, _ := getLease(t, c, "testuser-"+leaseTestGroup)
		first = l.Spec.ExpiresAt.DeepCopy()
		mu.Lock()
		offset = 10 * time.Minute
		mu.Unlock()
		go func() {
			time.Sleep(60 * time.Millisecond)
			l, _ := getLease(t, c, "testuser-"+leaseTestGroup)
			if l.Spec.ExpiresAt == nil || !l.Spec.ExpiresAt.After(first.Time) {
				child.exit <- errors.New("not renewed")
				return
			}
			child.exit <- nil
		}()
		return child, nil
	}
	cmd, out := holdTestCmd(leaseTestGroup, "--", "job")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("hold: %v\n%s", err, out)
	}
}

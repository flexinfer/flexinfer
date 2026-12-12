package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

var leaseCmd = &cobra.Command{
	Use:   "lease",
	Short: "Hold a shared GPU card through the election (GPULease)",
	Long: `Hold a shared-GPU group's card for work that runs outside FlexInfer,
such as a compute session on a node's host.

A lease is a GPULease object. While it is active, the shared-GPU election
parks every serving member of the group and keeps them parked. Deleting the
lease, or letting its TTL pass, hands the card back to serving.

With --priority the lease frees the card only when it outranks every member
of the group; a member at or above that priority keeps the card, and these
commands refuse rather than wait forever.

Examples:
  # What holds the XTX card now, and which leases exist
  flexinfer lease status 7900xtx-textgen

  # Hold the card, wait until serving has left it, run a command, give it back
  flexinfer lease hold 7900xtx-textgen --node cblevins-7900xtx --priority 600 \
      --owner science-compute -- ./my-gpu-job.sh

  # Take and return the card in two steps (the TTL is the backstop)
  flexinfer lease acquire 7900xtx-textgen --priority 600 --ttl 2h --wait
  flexinfer lease release 7900xtx-textgen`,
}

var (
	leaseOwner       string
	leaseNode        string
	leaseName        string
	leasePriority    int32
	leaseTTL         time.Duration
	leaseWait        bool
	leaseWaitTimeout time.Duration
	leaseSettle      time.Duration
	leaseMaxHold     time.Duration
)

// Test seams. leasePollInterval paces the wait for the card; leaseRenewEvery
// derives the renewal period from the TTL; leaseStopGrace bounds how long a
// child gets between SIGTERM and SIGKILL.
var (
	leasePollInterval = 5 * time.Second
	leaseRenewEvery   = func(ttl time.Duration) time.Duration { return ttl / 3 }
	leaseStopGrace    = 20 * time.Second
	leaseNowFn        = time.Now
)

// minLeaseTTL keeps a renewal well ahead of expiry even when an API call is
// slow; a shorter TTL would let a healthy holder lose the card.
const minLeaseTTL = 2 * time.Minute

var leaseStatusCmd = &cobra.Command{
	Use:   "status [group]",
	Short: "Show GPU leases and what still holds each group's card",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runLeaseStatus,
}

var leaseAcquireCmd = &cobra.Command{
	Use:   "acquire <group>",
	Short: "Create or extend a GPU lease on a shared group",
	Args:  cobra.ExactArgs(1),
	RunE:  runLeaseAcquire,
}

var leaseReleaseCmd = &cobra.Command{
	Use:   "release <group>",
	Short: "Delete a GPU lease so serving takes the card back",
	Args:  cobra.ExactArgs(1),
	RunE:  runLeaseRelease,
}

var leaseHoldCmd = &cobra.Command{
	Use:   "hold <group> -- <command> [args...]",
	Short: "Hold the card while a command runs, then give it back",
	Long: `Acquire a lease, wait until no serving member of the group holds the card,
run the command, renew the lease while it runs, and delete the lease when the
command exits or this process is interrupted.

If the lease is deleted by someone else while the command runs, the command is
stopped (SIGTERM, then SIGKILL after a grace period): the card is no longer
reserved for it. The command sees FLEXINFER_LEASE_NAME, FLEXINFER_LEASE_GROUP
and FLEXINFER_LEASE_NODE in its environment.`,
	Args: cobra.MinimumNArgs(2),
	RunE: runLeaseHold,
}

func init() {
	for _, c := range []*cobra.Command{leaseAcquireCmd, leaseReleaseCmd, leaseHoldCmd} {
		c.Flags().StringVar(&leaseOwner, "owner", "", "who holds the lease (defaults to the local username)")
		c.Flags().StringVar(&leaseName, "name", "", "lease object name (defaults to <owner>-<group>)")
	}
	for _, c := range []*cobra.Command{leaseAcquireCmd, leaseHoldCmd} {
		c.Flags().StringVar(&leaseNode, "node", "", "node whose card the lease holds (informational; defaults to the group's pinned node)")
		c.Flags().Int32Var(&leasePriority, "priority", 0, "free the card only if the lease outranks every member (0 = park every member unconditionally)")
		c.Flags().DurationVar(&leaseTTL, "ttl", 20*time.Minute, "lease TTL; hold renews it every TTL/3, acquire sets it once")
		c.Flags().DurationVar(&leaseWaitTimeout, "wait-timeout", 10*time.Minute, "how long to wait for serving to leave the card")
	}
	leaseAcquireCmd.Flags().BoolVar(&leaseWait, "wait", false, "wait until no serving member holds the card")
	leaseHoldCmd.Flags().DurationVar(&leaseSettle, "settle", 15*time.Second, "pause after the card is clear before starting the command (lets the driver release VRAM)")
	leaseHoldCmd.Flags().DurationVar(&leaseMaxHold, "max-hold", 8*time.Hour, "stop the command and release the card after this long (0 = no limit)")

	leaseCmd.AddCommand(leaseStatusCmd)
	leaseCmd.AddCommand(leaseAcquireCmd)
	leaseCmd.AddCommand(leaseReleaseCmd)
	leaseCmd.AddCommand(leaseHoldCmd)
}

var dns1123Invalid = regexp.MustCompile(`[^a-z0-9-]+`)

// resolvedLeaseOwner returns --owner or the local username.
func resolvedLeaseOwner() string {
	if leaseOwner != "" {
		return leaseOwner
	}
	return currentUserFn()
}

// resolvedLeaseName returns --name or a DNS-1123 name built from owner and group.
func resolvedLeaseName(owner, group string) string {
	if leaseName != "" {
		return leaseName
	}
	n := dns1123Invalid.ReplaceAllString(strings.ToLower(owner+"-"+group), "-")
	n = strings.Trim(n, "-")
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// cardBlocker is one reason the group's card is not yet free.
type cardBlocker struct {
	What   string
	Reason string
}

// groupView is what the lease commands read about one shared group.
type groupView struct {
	Group  string
	Models []*aiv1alpha2.Model
	Pods   []corev1.Pod
}

func loadGroupView(c context.Context, k8s client.Client, group string) (*groupView, error) {
	models := &aiv1alpha2.ModelList{}
	if err := k8s.List(c, models, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing models: %w", err)
	}
	v := &groupView{Group: group}
	for i := range models.Items {
		m := &models.Items[i]
		if m.Spec.GPU != nil && m.Spec.GPU.Shared == group {
			v.Models = append(v.Models, m)
		}
	}
	sort.Slice(v.Models, func(i, j int) bool { return v.Models[i].Name < v.Models[j].Name })
	pods := &corev1.PodList{}
	if err := k8s.List(c, pods, client.InNamespace(namespace), client.MatchingLabels{constants.LabelGPUGroup: group}); err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}
	v.Pods = pods.Items
	return v, nil
}

// pinnedNode returns the single kubernetes.io/hostname the group's members are
// pinned to, or "" if they disagree or none is set.
func (v *groupView) pinnedNode() string {
	node := ""
	for _, m := range v.Models {
		n := m.Spec.NodeSelector["kubernetes.io/hostname"]
		if n == "" {
			continue
		}
		if node != "" && n != node {
			return ""
		}
		node = n
	}
	return node
}

// outranking lists members the election would keep on the card despite a
// lease of the given priority (leaseFreesCard: a member at or above the
// threshold makes the lease not honored at all). Zero priority = ungated.
func (v *groupView) outranking(priority int32) []*aiv1alpha2.Model {
	if priority == 0 {
		return nil
	}
	var out []*aiv1alpha2.Model
	for _, m := range v.Models {
		if m.Spec.GetPriority() >= priority {
			out = append(out, m)
		}
	}
	return out
}

// blockers lists what still holds the card: members the election has not
// parked yet (Ready, Loading, Pending) and model pods of the group that are
// still on the node, including ones terminating.
func (v *groupView) blockers() []cardBlocker {
	var out []cardBlocker
	for _, m := range v.Models {
		switch m.Status.Phase {
		case aiv1alpha2.ModelPhaseReady, aiv1alpha2.ModelPhaseLoading, aiv1alpha2.ModelPhasePending:
			out = append(out, cardBlocker{What: "model/" + m.Name, Reason: "phase " + string(m.Status.Phase)})
		}
	}
	for i := range v.Pods {
		p := &v.Pods[i]
		switch {
		case p.DeletionTimestamp != nil:
			out = append(out, cardBlocker{What: "pod/" + p.Name, Reason: "terminating"})
		case p.Status.Phase == corev1.PodRunning || p.Status.Phase == corev1.PodPending:
			out = append(out, cardBlocker{What: "pod/" + p.Name, Reason: "pod " + string(p.Status.Phase)})
		}
	}
	return out
}

// otherHolders lists active leases on the group under a different name.
func otherHolders(c context.Context, k8s client.Client, group, name string, now time.Time) ([]aiv1alpha2.GPULease, error) {
	list := &aiv1alpha2.GPULeaseList{}
	if err := k8s.List(c, list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing GPU leases: %w", err)
	}
	var out []aiv1alpha2.GPULease
	for _, l := range list.Items {
		if l.Spec.Group != group || l.Name == name || !l.DeletionTimestamp.IsZero() {
			continue
		}
		if l.Spec.ExpiresAt != nil && !now.Before(l.Spec.ExpiresAt.Time) {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

// activeGamingOn returns an unexpired GamingSession on the node, if any. A
// gaming session drives the whole card, so a lease must not overlap it.
func activeGamingOn(c context.Context, k8s client.Client, node string) (*aiv1alpha2.GamingSession, error) {
	if node == "" {
		return nil, nil
	}
	list := &aiv1alpha2.GamingSessionList{}
	if err := k8s.List(c, list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing gaming sessions: %w", err)
	}
	for i := range list.Items {
		s := &list.Items[i]
		if s.Spec.NodeName == node && s.DeletionTimestamp.IsZero() && s.Status.Phase != aiv1alpha2.GamingSessionExpired {
			return s, nil
		}
	}
	return nil, nil
}

// leasePreflight checks that a lease on the group can free its card and
// returns the group view and the node the lease will name.
func leasePreflight(c context.Context, k8s client.Client, group, name string) (*groupView, string, error) {
	v, err := loadGroupView(c, k8s, group)
	if err != nil {
		return nil, "", err
	}
	if len(v.Models) == 0 {
		return nil, "", fmt.Errorf("no Model in namespace %s has gpu.shared=%q", namespace, group)
	}
	if hi := v.outranking(leasePriority); len(hi) > 0 {
		names := make([]string, 0, len(hi))
		for _, m := range hi {
			names = append(names, fmt.Sprintf("%s (%d)", m.Name, m.Spec.GetPriority()))
		}
		return nil, "", fmt.Errorf("a lease at priority %d would not free the card: %s at or above it keep it (raise --priority or pick another group)",
			leasePriority, strings.Join(names, ", "))
	}
	node := leaseNode
	if node == "" {
		node = v.pinnedNode()
	}
	gs, err := activeGamingOn(c, k8s, node)
	if err != nil {
		return nil, "", err
	}
	if gs != nil {
		return nil, "", fmt.Errorf("node %s has gaming session %q (phase %s); end it first", node, gs.Name, gs.Status.Phase)
	}
	others, err := otherHolders(c, k8s, group, name, leaseNowFn())
	if err != nil {
		return nil, "", err
	}
	if len(others) > 0 {
		return nil, "", fmt.Errorf("group %s is already leased by %q (owner %q); release it first", group, others[0].Name, others[0].Spec.Owner)
	}
	return v, node, nil
}

// putLease creates the lease or extends it in place.
func putLease(c context.Context, k8s client.Client, name, group, node, owner string, ttl time.Duration) (*aiv1alpha2.GPULease, error) {
	exp := metav1.NewTime(leaseNowFn().Add(ttl).UTC().Truncate(time.Second))
	spec := aiv1alpha2.GPULeaseSpec{Group: group, Node: node, Owner: owner, ExpiresAt: &exp}
	if leasePriority != 0 {
		p := leasePriority
		spec.Priority = &p
	}
	existing := &aiv1alpha2.GPULease{}
	err := k8s.Get(c, types.NamespacedName{Namespace: namespace, Name: name}, existing)
	if apierrors.IsNotFound(err) {
		l := &aiv1alpha2.GPULease{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels:    map[string]string{constants.LabelGPULeaseGroup: group},
			},
			Spec: spec,
		}
		if err := k8s.Create(c, l); err != nil {
			return nil, fmt.Errorf("creating GPU lease %s: %w", name, err)
		}
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading GPU lease %s: %w", name, err)
	}
	if existing.Spec.Group != group {
		return nil, fmt.Errorf("GPU lease %s already holds group %q, not %q", name, existing.Spec.Group, group)
	}
	existing.Spec = spec
	if err := k8s.Update(c, existing); err != nil {
		return nil, fmt.Errorf("extending GPU lease %s: %w", name, err)
	}
	return existing, nil
}

// renewLease moves an existing lease's deadline forward. It never recreates a
// lease: a NotFound means someone took the card back on purpose.
func renewLease(c context.Context, k8s client.Client, name string, ttl time.Duration) error {
	l := &aiv1alpha2.GPULease{}
	if err := k8s.Get(c, types.NamespacedName{Namespace: namespace, Name: name}, l); err != nil {
		return err
	}
	exp := metav1.NewTime(leaseNowFn().Add(ttl).UTC().Truncate(time.Second))
	l.Spec.ExpiresAt = &exp
	return k8s.Update(c, l)
}

func deleteLease(c context.Context, k8s client.Client, name string) (bool, error) {
	l := &aiv1alpha2.GPULease{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	if err := k8s.Delete(c, l); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// waitForCard polls until nothing in the group holds the card.
func waitForCard(c context.Context, k8s client.Client, group string, timeout time.Duration, out io.Writer) error {
	deadline := leaseNowFn().Add(timeout)
	last := ""
	for {
		v, err := loadGroupView(c, k8s, group)
		if err != nil {
			return err
		}
		b := v.blockers()
		if len(b) == 0 {
			_, _ = fmt.Fprintf(out, "Card clear: no member of %s holds it\n", group)
			return nil
		}
		parts := make([]string, 0, len(b))
		for _, x := range b {
			parts = append(parts, x.What+" ("+x.Reason+")")
		}
		line := strings.Join(parts, ", ")
		if line != last {
			_, _ = fmt.Fprintf(out, "Waiting for the card: %s\n", line)
			last = line
		}
		if !leaseNowFn().Before(deadline) {
			return fmt.Errorf("card still held after %s: %s", timeout, line)
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-time.After(leasePollInterval):
		}
	}
}

func checkTTL() error {
	if leaseTTL < minLeaseTTL {
		return fmt.Errorf("--ttl %s is below the %s minimum", leaseTTL, minLeaseTTL)
	}
	return nil
}

func runLeaseStatus(cmd *cobra.Command, args []string) error {
	k8s, err := getClient()
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}
	c := ctx()
	out := cmd.OutOrStdout()
	now := leaseNowFn()

	leases := &aiv1alpha2.GPULeaseList{}
	if err := k8s.List(c, leases, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing GPU leases: %w", err)
	}
	groups := map[string]bool{}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "LEASE\tGROUP\tOWNER\tNODE\tPRIORITY\tEXPIRES\tACTIVE")
	shown := 0
	for _, l := range leases.Items {
		if len(args) == 1 && l.Spec.Group != args[0] {
			continue
		}
		groups[l.Spec.Group] = true
		prio, exp := "-", "never"
		if l.Spec.Priority != nil {
			prio = fmt.Sprint(*l.Spec.Priority)
		}
		active := true
		if l.Spec.ExpiresAt != nil {
			exp = l.Spec.ExpiresAt.UTC().Format(time.RFC3339)
			active = now.Before(l.Spec.ExpiresAt.Time)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%t\n", l.Name, l.Spec.Group, l.Spec.Owner, l.Spec.Node, prio, exp, active)
		shown++
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if shown == 0 {
		_, _ = fmt.Fprintln(out, "(no GPU leases)")
	}
	if len(args) == 1 {
		groups[args[0]] = true
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		v, err := loadGroupView(c, k8s, g)
		if err != nil {
			return err
		}
		b := v.blockers()
		if len(b) == 0 {
			_, _ = fmt.Fprintf(out, "\n%s: card clear (%d members, none holding it)\n", g, len(v.Models))
			continue
		}
		_, _ = fmt.Fprintf(out, "\n%s: card held by\n", g)
		for _, x := range b {
			_, _ = fmt.Fprintf(out, "  %s  %s\n", x.What, x.Reason)
		}
	}
	return nil
}

func runLeaseAcquire(cmd *cobra.Command, args []string) error {
	if err := checkTTL(); err != nil {
		return err
	}
	group := args[0]
	k8s, err := getClient()
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}
	c := ctx()
	out := cmd.OutOrStdout()
	owner := resolvedLeaseOwner()
	name := resolvedLeaseName(owner, group)

	_, node, err := leasePreflight(c, k8s, group, name)
	if err != nil {
		return err
	}
	l, err := putLease(c, k8s, name, group, node, owner, leaseTTL)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "GPU lease %s holds %s until %s\n", l.Name, group, l.Spec.ExpiresAt.UTC().Format(time.RFC3339))
	if !leaseWait {
		return nil
	}
	return waitForCard(c, k8s, group, leaseWaitTimeout, out)
}

func runLeaseRelease(cmd *cobra.Command, args []string) error {
	group := args[0]
	k8s, err := getClient()
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}
	name := resolvedLeaseName(resolvedLeaseOwner(), group)
	gone, err := deleteLease(ctx(), k8s, name)
	if err != nil {
		return fmt.Errorf("deleting GPU lease %s: %w", name, err)
	}
	if !gone {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "No GPU lease %s (already released)\n", name)
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Released GPU lease %s; serving on %s can take the card back\n", name, group)
	return nil
}

// childProc is the running command under a hold. Tests replace startChildFn.
type childProc interface {
	Wait() error
	Signal(os.Signal) error
}

type execChild struct{ cmd *exec.Cmd }

func (e *execChild) Wait() error              { return e.cmd.Wait() }
func (e *execChild) Signal(s os.Signal) error { return e.cmd.Process.Signal(s) }

var startChildFn = func(argv []string, env []string, stdin io.Reader, stdout, stderr io.Writer) (childProc, error) {
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the operator's own command line
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execChild{cmd: cmd}, nil
}

var errLeaseRevoked = errors.New("GPU lease was deleted while the command ran; command stopped")

func runLeaseHold(cmd *cobra.Command, args []string) error {
	if err := checkTTL(); err != nil {
		return err
	}
	dash := cmd.ArgsLenAtDash()
	if dash != 1 || len(args) < 2 {
		return fmt.Errorf("usage: flexinfer lease hold <group> [flags] -- <command> [args...]")
	}
	group, argv := args[0], args[1:]

	k8s, err := getClient()
	if err != nil {
		return fmt.Errorf("failed to create client: %w", err)
	}
	c := ctx()
	out := cmd.OutOrStdout()
	owner := resolvedLeaseOwner()
	name := resolvedLeaseName(owner, group)

	_, node, err := leasePreflight(c, k8s, group, name)
	if err != nil {
		return err
	}
	l, err := putLease(c, k8s, name, group, node, owner, leaseTTL)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "GPU lease %s holds %s (node %s) until %s, renewed every %s\n",
		l.Name, group, node, l.Spec.ExpiresAt.UTC().Format(time.RFC3339), leaseRenewEvery(leaseTTL))

	// From here on the lease exists: every exit path releases it.
	release := func() {
		rc, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		gone, err := deleteLease(rc, k8s, name)
		switch {
		case err != nil:
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: could not delete GPU lease %s (%v); it expires at its TTL\n", name, err)
		case gone:
			_, _ = fmt.Fprintf(out, "Released GPU lease %s; serving can take the card back\n", name)
		}
	}

	if err := waitForCard(c, k8s, group, leaseWaitTimeout, out); err != nil {
		release()
		return err
	}
	if leaseSettle > 0 {
		select {
		case <-c.Done():
			release()
			return c.Err()
		case <-time.After(leaseSettle):
		}
	}

	env := append(os.Environ(),
		"FLEXINFER_LEASE_NAME="+name,
		"FLEXINFER_LEASE_GROUP="+group,
		"FLEXINFER_LEASE_NODE="+node,
	)
	child, err := startChildFn(argv, env, cmd.InOrStdin(), out, cmd.ErrOrStderr())
	if err != nil {
		release()
		return fmt.Errorf("starting %s: %w", argv[0], err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	stop := func(why string) error {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Stopping %s: %s\n", argv[0], why)
		_ = child.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			return err
		case <-time.After(leaseStopGrace):
			_ = child.Signal(syscall.SIGKILL)
			return <-done
		}
	}

	renew := time.NewTicker(leaseRenewEvery(leaseTTL))
	defer renew.Stop()
	var maxHold <-chan time.Time
	if leaseMaxHold > 0 {
		t := time.NewTimer(leaseMaxHold)
		defer t.Stop()
		maxHold = t.C
	}

	var result error
loop:
	for {
		select {
		case err := <-done:
			result = err
			break loop
		case <-renew.C:
			err := renewLease(c, k8s, name, leaseTTL)
			if apierrors.IsNotFound(err) {
				_ = stop("the GPU lease was deleted")
				return errLeaseRevoked
			}
			if err != nil {
				// Keep going: the TTL is three renewal periods long, so one
				// failed renewal does not lose the card.
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: renewing GPU lease %s: %v\n", name, err)
			}
		case <-maxHold:
			result = stop(fmt.Sprintf("--max-hold %s reached", leaseMaxHold))
			if result == nil {
				result = fmt.Errorf("stopped after --max-hold %s", leaseMaxHold)
			}
			break loop
		case <-c.Done():
			result = stop("interrupted")
			break loop
		}
	}
	release()
	return result
}

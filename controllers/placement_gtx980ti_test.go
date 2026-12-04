package controllers

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// The GTX 980 Ti holds one lane at a time: one nvidia.com/gpu, no multiModel
// on the sm-52 GPUProfile, a 6,144 MB budget. The warm image lane and the OCR
// witness share it by turns at equal priority, so the witness takes the card
// only between renders and a render waits for a batch to go quiet. These
// tests run the election over the real deploy/models manifests.

const (
	layoutGTX980TiBudgetMB = 6144 // deploy/gpuprofiles/sm_52.yaml vramMB
	layoutImageLane        = "dreamshaper8-imagegen-gtx980ti"
	layoutOCRWitness       = "ocr-witness-gtx980ti"
)

func loadGTX980TiGroup(t *testing.T) map[string]*aiv1alpha2.Model {
	t.Helper()
	return loadLayoutGroup(t, layoutImageLane, layoutOCRWitness)
}

func gtx980tiLeader(t *testing.T, group map[string]*aiv1alpha2.Model, now time.Time) string {
	t.Helper()
	got := chooseSharedGroupLeaders(layoutMembers(group), now, false, layoutGTX980TiBudgetMB, false)
	if len(got) != 1 {
		t.Fatalf("the 980 Ti holds one lane at a time, election gave %v", layoutNames(got))
	}
	return got[0].Name
}

func TestPlacementGTX980TiManifestsShareTheCardAtEqualPriority(t *testing.T) {
	group := loadGTX980TiGroup(t)
	image, witness := group[layoutImageLane], group[layoutOCRWitness]
	for name, m := range group {
		if m.Spec.GPU.Shared != "gtx980ti-models" {
			t.Errorf("%s: gpu.shared = %q, want gtx980ti-models", name, m.Spec.GPU.Shared)
		}
		if got := m.Spec.NodeSelector["kubernetes.io/hostname"]; got != "cblevins-gtx980ti" {
			t.Errorf("%s: nodeSelector hostname = %q", name, got)
		}
	}
	if image.Spec.GPU.Priority == nil || witness.Spec.GPU.Priority == nil ||
		image.Spec.GPU.VRAMEstimateMB == nil || witness.Spec.GPU.VRAMEstimateMB == nil {
		t.Fatalf("both lanes must set gpu.priority and gpu.vramEstimateMB")
	}
	if *image.Spec.GPU.Priority != *witness.Spec.GPU.Priority {
		t.Errorf("priorities differ: image %d, witness %d", *image.Spec.GPU.Priority, *witness.Spec.GPU.Priority)
	}
	if image.Spec.GetMinReplicas() < 1 {
		t.Errorf("the image lane must stay the card's warm tenant")
	}
	if witness.Spec.GetMinReplicas() != 0 {
		t.Errorf("the witness must scale to zero")
	}
	if est := *image.Spec.GPU.VRAMEstimateMB + *witness.Spec.GPU.VRAMEstimateMB; est <= layoutGTX980TiBudgetMB {
		t.Errorf("estimates sum to %d MB, within the %d MB card: the election assumes they cannot co-reside", est, layoutGTX980TiBudgetMB)
	}
	// Equal priority keeps the witness off the "primary/" static park, so the
	// proxy records its demand instead of answering 503 at once.
	if staticallyParkedInGroup(witness, image, []*aiv1alpha2.Model{image}, false, layoutGTX980TiBudgetMB) {
		t.Errorf("the witness is statically parked behind the warm image lane")
	}
}

func TestPlacementGTX980TiWitnessWaitsForAQuietImageLane(t *testing.T) {
	now := time.Now()

	busy := loadGTX980TiGroup(t)
	last := now.Add(-10 * time.Second)
	layoutReady(busy[layoutImageLane], &last)
	layoutDemanded(busy[layoutOCRWitness], now)
	if got := gtx980tiLeader(t, busy, now); got != layoutImageLane {
		t.Fatalf("the witness took the card during a render: leader %s", got)
	}

	quiet := loadGTX980TiGroup(t)
	last = now.Add(-3 * time.Minute)
	layoutReady(quiet[layoutImageLane], &last)
	layoutDemanded(quiet[layoutOCRWitness], now)
	if got := gtx980tiLeader(t, quiet, now); got != layoutOCRWitness {
		t.Fatalf("the witness did not take a quiet card: leader %s", got)
	}
}

func TestPlacementGTX980TiImageLaneWaitsForTheBatchThenReturns(t *testing.T) {
	now := time.Now()

	batch := loadGTX980TiGroup(t)
	last := now.Add(-10 * time.Second)
	layoutReady(batch[layoutOCRWitness], &last)
	layoutDemanded(batch[layoutImageLane], now)
	if got := gtx980tiLeader(t, batch, now); got != layoutOCRWitness {
		t.Fatalf("an image request broke into a running batch: leader %s", got)
	}

	// The witness scaled to zero after its idle timeout: the warm image lane
	// returns with or without a request of its own.
	for _, demand := range []bool{false, true} {
		back := loadGTX980TiGroup(t)
		back[layoutOCRWitness].Status.Phase = aiv1alpha2.ModelPhaseIdle
		back[layoutOCRWitness].Status.LastActiveTime = &metav1.Time{Time: now.Add(-20 * time.Minute)}
		back[layoutImageLane].Status.Phase = aiv1alpha2.ModelPhasePreempted
		if demand {
			back[layoutImageLane].Status.LastActiveTime = &metav1.Time{Time: now}
		}
		if got := gtx980tiLeader(t, back, now); got != layoutImageLane {
			t.Fatalf("demand=%v: the image lane did not return: leader %s", demand, got)
		}
	}
}

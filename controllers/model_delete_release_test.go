package controllers

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// KT-DIAR window 2 (2026-12-01): the rollback pruned the Model
// pyannote-diarization-radeonvii, the controller deleted its Service and
// released the finalizer, and the lane's process stayed loaded in the gfx906
// runtime pod with three hardware queues. The shared-GPU election counts only
// Models that exist, so the card held 20 of its 24 queues while the election
// budgeted for 17.

// deletedRuntimeLane is the live gte lane, Ready in the runtime pod, deleted
// age ago and waiting on its finalizer.
func deletedRuntimeLane(t *testing.T, age time.Duration) *aiv1alpha2.Model {
	t.Helper()
	gte := refusedFitGTE(t, 2600)
	deleted := metav1.NewTime(time.Now().Add(-age))
	gte.DeletionTimestamp = &deleted
	return gte
}

func modelExists(t *testing.T, cl client.Client, model *aiv1alpha2.Model) (*aiv1alpha2.Model, bool) {
	t.Helper()
	got := &aiv1alpha2.Model{}
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(model), got)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("Get(Model) error = %v", err)
	}
	return got, true
}

func serviceExists(t *testing.T, cl client.Client, model *aiv1alpha2.Model) bool {
	t.Helper()
	err := cl.Get(context.Background(), client.ObjectKeyFromObject(model), &corev1.Service{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("Get(Service) error = %v", err)
	}
	return err == nil
}

func TestReconcile_DeletedModelIsUnloadedFromItsRuntime(t *testing.T) {
	gte := deletedRuntimeLane(t, time.Second)
	mutating, result, cl := reconcileRuntimeLane(t, gte, http.StatusNotFound)

	if len(mutating) != 1 || mutating[0] != "DELETE /api/v1/models/"+gte.Name {
		t.Fatalf("runtime received %v, want exactly the unload of %s", mutating, gte.Name)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("RequeueAfter = %s, want none once the runtime let go", result.RequeueAfter)
	}
	if _, ok := modelExists(t, cl, gte); ok {
		t.Fatal("the Model still exists: the finalizer was not released")
	}
	if serviceExists(t, cl, gte) {
		t.Fatal("the lane's Service was not deleted")
	}
}

// A runtime that is still answering requests it accepted refuses the unload
// with 409. The deletion waits for it: releasing the finalizer now would
// leave the engine loaded with nothing left to unload it.
func TestReconcile_DeletedModelWaitsForADrainingRuntime(t *testing.T) {
	gte := deletedRuntimeLane(t, 10*time.Minute)
	mutating, result, cl := reconcileRuntimeLane(t, gte, http.StatusConflict)

	if len(mutating) != 1 {
		t.Fatalf("runtime received %v, want one unload attempt", mutating)
	}
	if result.RequeueAfter != requeueShort {
		t.Fatalf("RequeueAfter = %s, want %s", result.RequeueAfter, requeueShort)
	}
	got, ok := modelExists(t, cl, gte)
	if !ok || !slices.Contains(got.Finalizers, aiv1alpha2.ModelFinalizer) {
		t.Fatal("the finalizer was released while the runtime still holds the Model")
	}
	if !serviceExists(t, cl, gte) {
		t.Fatal("the Service was deleted while accepted requests drain")
	}
}

// A runtime that fails the unload holds the deletion for the grace, then lets
// it go with a warning: a broken runtime must not keep a Model for ever.
func TestReconcile_DeletedModelOutlastsABrokenRuntime(t *testing.T) {
	t.Run("within the grace it waits", func(t *testing.T) {
		gte := deletedRuntimeLane(t, time.Second)
		_, result, cl := reconcileRuntimeLane(t, gte, http.StatusInternalServerError)
		if result.RequeueAfter != requeueShort {
			t.Fatalf("RequeueAfter = %s, want %s", result.RequeueAfter, requeueShort)
		}
		if _, ok := modelExists(t, cl, gte); !ok {
			t.Fatal("the Model is gone before the grace is over")
		}
	})
	t.Run("after the grace it is deleted", func(t *testing.T) {
		gte := deletedRuntimeLane(t, modelDeleteReleaseGrace+time.Second)
		_, result, cl := reconcileRuntimeLane(t, gte, http.StatusInternalServerError)
		if result.RequeueAfter != 0 {
			t.Fatalf("RequeueAfter = %s, want none", result.RequeueAfter)
		}
		if _, ok := modelExists(t, cl, gte); ok {
			t.Fatal("the Model is still held by a runtime that does not answer")
		}
	})
}

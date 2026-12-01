package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	aiv1alpha1 "github.com/flexinfer/flexinfer/api/v1alpha1"
	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type countingActivator struct {
	touches int
}

func (a *countingActivator) TriggerScaleUp(context.Context, string) error { return nil }

func (a *countingActivator) TouchLastActiveTime(_ context.Context, _ string) {
	a.touches++
}

func (a *countingActivator) GetColdStartTimeout(context.Context, string) time.Duration {
	return time.Millisecond
}

func (a *countingActivator) IsNodeTerminating(context.Context, string) bool { return false }

func TestCalculateBackoff(t *testing.T) {
	p := &Proxy{
		backoffInitialWait: 1 * time.Second,
		backoffMaxWait:     30 * time.Second,
	}

	t.Run("exponential growth", func(t *testing.T) {
		// With jitter in [0.5x, 1.5x], attempt 0 base = 1s, attempt 3 base = 8s.
		// After enough samples, average should trend toward base value.
		for attempt := 0; attempt < 5; attempt++ {
			d := p.calculateBackoff(attempt)
			base := p.backoffInitialWait * time.Duration(1<<uint(attempt))
			if base > p.backoffMaxWait {
				base = p.backoffMaxWait
			}
			// Jitter is [0.5x, 1.5x] of base
			minExpected := time.Duration(float64(base) * 0.5)
			maxExpected := time.Duration(float64(base) * 1.5)
			assert.GreaterOrEqual(t, d, minExpected, "attempt %d: backoff %v < min %v", attempt, d, minExpected)
			assert.LessOrEqual(t, d, maxExpected, "attempt %d: backoff %v > max %v", attempt, d, maxExpected)
		}
	})

	t.Run("capped at max", func(t *testing.T) {
		// Attempt 10: base = 1s * 2^10 = 1024s, should cap at 30s.
		// With jitter [0.5x, 1.5x] of 30s = [15s, 45s].
		d := p.calculateBackoff(10)
		assert.LessOrEqual(t, d, time.Duration(float64(30*time.Second)*1.5))
	})
}

func TestHandleColdStartRefreshesDemandForExistingQueue(t *testing.T) {
	activator := &countingActivator{}
	p := &Proxy{
		client:       setupTestProxy(t).client,
		activator:    activator,
		maxQueueSize: 10,
		queueTimeout: time.Millisecond,
	}
	p.queues.Store("test-model", &RequestQueue{
		model:   "test-model",
		items:   make(chan *QueuedRequest, 10),
		created: time.Now(),
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()
	err := p.handleColdStart(req.Context(), rec, req, "test-model", time.Now())

	require.Error(t, err)
	assert.Equal(t, 1, activator.touches)
}

func TestHandleColdStartConsumesCanceledQueuedRequest(t *testing.T) {
	activator := &countingActivator{}
	queue := &RequestQueue{
		model:   "test-model",
		items:   make(chan *QueuedRequest, 1),
		created: time.Now(),
	}
	p := &Proxy{
		client:       setupTestProxy(t).client,
		activator:    activator,
		maxQueueSize: 1,
		queueTimeout: time.Minute,
	}
	p.queues.Store("test-model", queue)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil).WithContext(ctx)
	err := p.handleColdStart(req.Context(), httptest.NewRecorder(), req, "test-model", time.Now())

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, takeQueued(queue), "a canceled request leaves the queue at once, so a drain cannot forward it and its slot is free")
}

func TestQueuedRequestKeepsDemandUntilItsLifetimeEnds(t *testing.T) {
	for _, ending := range []string{"canceled", "timed out", "forwarded"} {
		t.Run(ending, func(t *testing.T) {
			idle := 2 * time.Second
			p, model := connectionActivityTestProxy(t, idle)
			model.Spec.GPU = &aiv1alpha2.GPUSpec{Shared: "blocked-group"}
			model.Spec.Serverless.ColdStartTimeout = &metav1.Duration{Duration: 6 * time.Second}
			require.NoError(t, p.client.Update(context.Background(), model))
			model.Status.Phase = aiv1alpha2.ModelPhasePending
			model.Status.SharedGroup = &aiv1alpha2.SharedGroupStatus{State: "Active"}
			waitReason := "RuntimeDraining"
			if ending == "timed out" {
				waitReason = "RuntimeCapacity"
			}
			model.Status.Conditions = []metav1.Condition{{
				Type: aiv1alpha2.ConditionModelReady, Status: metav1.ConditionFalse,
				Reason: waitReason, Message: "Waiting for accepted requests on the incumbent to finish",
				LastTransitionTime: metav1.Now(),
			}}
			require.NoError(t, p.client.Status().Update(context.Background(), model))
			p.maxQueueSize = 1
			p.queueTimeout = 6 * time.Second
			p.activator = NewK8sModelActivator(p.client, model.Namespace, p.queueTimeout)
			requestCtx, cancelRequest := context.WithCancel(context.Background())
			defer cancelRequest()
			finished := make(chan error, 1)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"rewrite"}]}`, model.Name))).WithContext(requestCtx)
			go func() {
				finished <- p.handleColdStart(requestCtx, rec, req, model.Name, time.Now())
			}()
			require.Eventually(t, func() bool {
				queue, ok := p.queues.Load(model.Name)
				return ok && len(queue.items) == 1
			}, time.Second, 10*time.Millisecond)
			// Activation remains blocked beyond the model's short idle timer.
			// There are no subsequent requests to refresh its demand.
			time.Sleep(idle + time.Second)
			updated := &aiv1alpha2.Model{}
			require.NoError(t, p.client.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
			require.NotNil(t, updated.Status.LastActiveTime)
			assert.Less(t, time.Since(updated.Status.LastActiveTime.Time), idle, "the one live queued request must retain demand while the incumbent blocks activation")
			assert.Equal(t, aiv1alpha2.ModelPhasePending, updated.Status.Phase)
			select {
			case err := <-finished:
				t.Fatalf("request stopped waiting before the incumbent drained: %v", err)
			default:
			}

			switch ending {
			case "canceled":
				cancelRequest()
			case "forwarded":
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"rewritten":"complete"}`))
				}))
				defer server.Close()
				p.directLoadTargets.Store(model.Name, server.URL)
				// The queued request keeps stamping status.lastActiveTime, so a
				// write of the copy read above can lose to a stamp ("object was
				// modified": three red race_test runs on master, 2026-11-30 and
				// 12-01). Write on a fresh read.
				require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
					fresh := &aiv1alpha2.Model{}
					if err := p.client.Get(context.Background(), client.ObjectKeyFromObject(model), fresh); err != nil {
						return err
					}
					fresh.Status.Phase = aiv1alpha2.ModelPhaseReady
					return p.client.Status().Update(context.Background(), fresh)
				}))
			}
			select {
			case err := <-finished:
				switch ending {
				case "canceled":
					require.ErrorIs(t, err, context.Canceled)
				case "timed out":
					require.ErrorContains(t, err, "queue timeout")
				case "forwarded":
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, rec.Code)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("request did not finish after cancellation, timeout, or readiness")
			}
			heartbeat, ok := p.lastAccessHeartbeats.Load(model.Name)
			require.True(t, ok)
			heartbeat.mu.Lock()
			active := heartbeat.requests
			heartbeat.mu.Unlock()
			assert.Zero(t, active, "queued and forwarding references must both be released")
			// The release refresh is written asynchronously; snapshot after it lands.
			require.Eventually(t, heartbeat.settled, 2*time.Second, 10*time.Millisecond)
			require.NoError(t, p.client.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
			lastDemand := updated.Status.LastActiveTime.DeepCopy()
			// A still-waiting queue processor must not keep a canceled or timed-out
			// request demanded. Wait for two possible ticks after release.
			time.Sleep(2 * time.Second)
			require.NoError(t, p.client.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
			assert.True(t, lastDemand.Equal(updated.Status.LastActiveTime), "demand heartbeat must stop with the queued request")
		})
	}
}

func TestDrainQueue(t *testing.T) {
	p := setupTestProxy(t)

	t.Run("serves all pending requests", func(t *testing.T) {
		queue := &RequestQueue{
			model: "test-model",
			items: make(chan *QueuedRequest, 10),
		}

		// Enqueue 3 requests
		requests := make([]*QueuedRequest, 3)
		for i := range requests {
			requests[i] = &QueuedRequest{
				w:          httptest.NewRecorder(),
				r:          httptest.NewRequest("POST", "/v1/chat/completions", nil),
				modelName:  "test-model",
				done:       make(chan struct{}),
				enqueuedAt: time.Now(),
			}
			queue.items <- requests[i]
		}

		// Drain should process all and close done channels.
		// Note: trackAndServe will fail (no backend), but the channel should still close.
		p.drainQueue(queue)

		for i, qr := range requests {
			select {
			case <-qr.done:
				// Done channel closed as expected
			default:
				t.Errorf("request %d done channel not closed", i)
			}
		}
	})

	t.Run("skips already responded", func(t *testing.T) {
		queue := &RequestQueue{
			model: "test-model",
			items: make(chan *QueuedRequest, 10),
		}

		qr := &QueuedRequest{
			w:          httptest.NewRecorder(),
			r:          httptest.NewRequest("POST", "/v1/chat/completions", nil),
			modelName:  "test-model",
			done:       make(chan struct{}),
			enqueuedAt: time.Now(),
		}
		// Mark as already responded (e.g., timeout already wrote response)
		qr.responded.Store(true)
		queue.items <- qr

		p.drainQueue(queue)

		select {
		case <-qr.done:
			// Done channel closed
		default:
			t.Error("done channel not closed for already-responded request")
		}
	})
}

func TestDrainQueueWithError(t *testing.T) {
	p := setupTestProxy(t)

	queue := &RequestQueue{
		model: "test-model",
		items: make(chan *QueuedRequest, 10),
	}

	requests := make([]*QueuedRequest, 3)
	for i := range requests {
		requests[i] = &QueuedRequest{
			w:          httptest.NewRecorder(),
			r:          httptest.NewRequest("POST", "/v1/chat/completions", nil),
			modelName:  "test-model",
			done:       make(chan struct{}),
			enqueuedAt: time.Now(),
		}
		queue.items <- requests[i]
	}

	testErr := fmt.Errorf("activation failed")
	p.drainQueueWithError(queue, testErr)

	for i, qr := range requests {
		select {
		case <-qr.done:
			assert.Equal(t, testErr, qr.err, "request %d should have error set", i)
		default:
			t.Errorf("request %d done channel not closed", i)
		}
	}

	// Queue should be cleaned up
	_, loaded := p.queues.Load("test-model")
	assert.False(t, loaded, "queue should be deleted after drain with error")
}

// TestDrainQueueWithError_NotFound: queued clients whose model has no backing
// CR get a 404 (matching the front door), not a retryable 503.
func TestDrainQueueWithError_NotFound(t *testing.T) {
	p := setupTestProxy(t)

	queue := &RequestQueue{
		model: "ghost-model",
		items: make(chan *QueuedRequest, 10),
	}
	rec := httptest.NewRecorder()
	qr := &QueuedRequest{
		w:          rec,
		r:          httptest.NewRequest("POST", "/v1/chat/completions", nil),
		modelName:  "ghost-model",
		done:       make(chan struct{}),
		enqueuedAt: time.Now(),
	}
	queue.items <- qr

	p.drainQueueWithError(queue, &ModelNotFoundError{Model: "ghost-model", Age: time.Minute})

	select {
	case <-qr.done:
	default:
		t.Fatal("done channel not closed")
	}
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "ghost-model")
}

func TestWaitForReady_V1Alpha2Ready(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
		},
		Status: aiv1alpha2.ModelStatus{
			Phase: aiv1alpha2.ModelPhaseReady,
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 5 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 5*time.Second)

	err := p.waitForReady(context.Background(), "test-model")
	assert.NoError(t, err)
}

func TestWaitForReady_V1Alpha2Timeout(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	// Model exists but is not ready
	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
		},
		Status: aiv1alpha2.ModelStatus{
			Phase: aiv1alpha2.ModelPhasePending,
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 500 * time.Millisecond,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 500*time.Millisecond)

	err := p.waitForReady(context.Background(), "test-model")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
}

func TestWaitForReady_V1Alpha2FailedModel(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "failed-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "pvc://missing/model",
		},
		Status: aiv1alpha2.ModelStatus{
			Phase:   aiv1alpha2.ModelPhaseFailed,
			Message: "no matching ready nodes",
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 5 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 5*time.Second)

	err := p.waitForReady(context.Background(), "failed-model")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no matching ready nodes")
}

func TestWaitForReady_V1Alpha1Fallback(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	// Only v1alpha1 ModelDeployment exists (no v1alpha2 Model)
	one := int32(1)
	md := &aiv1alpha1.ModelDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha1.ModelDeploymentSpec{
			Replicas: &one,
		},
		Status: aiv1alpha1.ModelDeploymentStatus{
			Conditions: []metav1.Condition{
				{
					Type:               "Ready",
					Status:             metav1.ConditionTrue,
					LastTransitionTime: metav1.Now(),
					Reason:             "Ready",
				},
			},
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(md).
		WithStatusSubresource(md).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 5 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 5*time.Second)

	err := p.waitForReady(context.Background(), "test-model")
	assert.NoError(t, err)
}

// TestWaitForReady_NotFoundFastFail: when neither a Model nor a
// ModelDeployment CR exists for the name, waitForReady must fail once the
// not-found grace window elapses instead of polling out the full cold-start
// timeout (observed in prod: 1h of once-per-second not-found warnings
// stranding 9 queued requests).
func TestWaitForReady_NotFoundFastFail(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	// No CRs at all.
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	coldStart := 60 * time.Second
	p := &Proxy{
		client:                  k8sClient,
		namespace:               "default",
		coldStartTimeout:        coldStart,
		activationNotFoundGrace: 500 * time.Millisecond,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", coldStart)

	start := time.Now()
	err := p.waitForReady(context.Background(), "ghost-model")
	elapsed := time.Since(start)

	require.Error(t, err)
	nf, ok := isModelNotFoundError(err)
	require.True(t, ok, "expected *ModelNotFoundError, got %T: %v", err, err)
	assert.Equal(t, "ghost-model", nf.Model)
	assert.Contains(t, err.Error(), "not found")
	assert.Less(t, elapsed, coldStart/2,
		"not-found fast-fail should return well before the cold-start timeout")
}

// TestWaitForReady_NotFoundGraceToleratesCreationRace: a Model CR that
// appears within the grace window must still activate normally.
func TestWaitForReady_NotFoundGraceToleratesCreationRace(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	// Starts empty; the Model CR is created after the first not-found poll.
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	p := &Proxy{
		client:                  k8sClient,
		namespace:               "default",
		coldStartTimeout:        10 * time.Second,
		activationNotFoundGrace: 5 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 10*time.Second)

	created := make(chan struct{})
	go func() {
		defer close(created)
		// Land between the first poll (1s, not found) and the grace expiry.
		time.Sleep(readyPollInterval + 200*time.Millisecond)
		model := &aiv1alpha2.Model{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "late-model",
				Namespace: "default",
			},
			Spec: aiv1alpha2.ModelSpec{
				Backend: "vllm",
				Source:  "HF://org/model",
			},
			Status: aiv1alpha2.ModelStatus{
				Phase: aiv1alpha2.ModelPhaseReady,
			},
		}
		// No status subresource registered on this builder, so Create
		// preserves Status.
		if err := k8sClient.Create(context.Background(), model); err != nil {
			t.Errorf("failed to create late model: %v", err)
		}
	}()

	err := p.waitForReady(context.Background(), "late-model")
	<-created
	assert.NoError(t, err, "model created within the grace window should activate")
}

// TestWaitForReady_TransientErrorKeepsRetrying: non-NotFound errors from the
// API server must NOT trip the not-found fast-fail; the loop keeps retrying
// until the cold-start deadline as before.
func TestWaitForReady_TransientErrorKeepsRetrying(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return fmt.Errorf("etcdserver: leader changed")
			},
		}).
		Build()

	coldStart := 2500 * time.Millisecond
	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: coldStart,
		// Aggressive grace: would fire on the very first not-found poll,
		// proving transient errors never advance the not-found clock.
		activationNotFoundGrace: time.Nanosecond,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", coldStart)

	err := p.waitForReady(context.Background(), "flaky-model")
	require.Error(t, err)
	_, ok := isModelNotFoundError(err)
	assert.False(t, ok, "transient errors must not be classified as not-found: %v", err)
	assert.Contains(t, err.Error(), "timeout")
}

func TestTriggerScaleUp_V1Alpha2(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:    k8sClient,
		namespace: "default",
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	err := p.activator.TriggerScaleUp(context.Background(), "test-model")
	require.NoError(t, err)

	// Verify LastActiveTime was set
	updated := &aiv1alpha2.Model{}
	require.NoError(t, k8sClient.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
	assert.NotNil(t, updated.Status.LastActiveTime)
}

func TestTriggerScaleUp_V1Alpha1Fallback(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	zero := int32(0)
	md := &aiv1alpha1.ModelDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha1.ModelDeploymentSpec{
			Replicas: &zero,
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(md).
		WithStatusSubresource(md).
		Build()

	p := &Proxy{
		client:    k8sClient,
		namespace: "default",
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	err := p.activator.TriggerScaleUp(context.Background(), "test-model")
	require.NoError(t, err)

	// Verify replicas were scaled to 1
	updated := &aiv1alpha1.ModelDeployment{}
	require.NoError(t, k8sClient.Get(context.Background(), client.ObjectKeyFromObject(md), updated))
	require.NotNil(t, updated.Spec.Replicas)
	assert.Equal(t, int32(1), *updated.Spec.Replicas)
}

func TestGetColdStartTimeout_V1Alpha2Custom(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	customTimeout := metav1.Duration{Duration: 120 * time.Second}
	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
			Serverless: &aiv1alpha2.ServerlessSpec{
				ColdStartTimeout: &customTimeout,
			},
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 60 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	timeout := p.activator.GetColdStartTimeout(context.Background(), "test-model")
	assert.Equal(t, 120*time.Second, timeout)
}

func TestGetColdStartTimeout_FallbackToDefault(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 60 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	timeout := p.activator.GetColdStartTimeout(context.Background(), "test-model")
	assert.Equal(t, 60*time.Second, timeout)
}

func TestGetColdStartTimeout_V1Alpha1Custom(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	customTimeout := int32(90)
	md := &aiv1alpha1.ModelDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha1.ModelDeploymentSpec{
			ColdStartTimeoutSeconds: &customTimeout,
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(md).
		Build()

	p := &Proxy{
		client:           k8sClient,
		namespace:        "default",
		coldStartTimeout: 60 * time.Second,
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	timeout := p.activator.GetColdStartTimeout(context.Background(), "test-model")
	assert.Equal(t, 90*time.Second, timeout)
}

func TestLoadOnRuntime_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Contains(t, r.URL.Path, "/api/v1/models/test-model/load")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Parse server address to get IP and port
	addr := server.Listener.Addr().String()
	ep := parseTestEndpoint(addr)

	p := &Proxy{}
	err := p.loadOnRuntime(context.Background(), ep, "test-model", []byte(`{"backend":"vllm"}`))
	assert.NoError(t, err)
}

func TestLoadOnRuntime_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal error"))
	}))
	defer server.Close()

	ep := parseTestEndpoint(server.Listener.Addr().String())

	p := &Proxy{}
	err := p.loadOnRuntime(context.Background(), ep, "test-model", []byte(`{}`))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "status 500")
	assert.Contains(t, err.Error(), "internal error")
}

func TestWaitForRuntimeReady_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "Ready", "port": 8001})
	}))
	defer server.Close()

	ep := parseTestEndpoint(server.Listener.Addr().String())

	p := &Proxy{coldStartTimeout: 5 * time.Second}
	port, err := p.waitForRuntimeReady(context.Background(), ep, "test-model")
	assert.NoError(t, err)
	assert.Equal(t, int32(8001), port, "should return the runtime-reported per-model port")
}

func TestWaitForRuntimeReady_Failed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "Failed", "error": "out of memory"})
	}))
	defer server.Close()

	ep := parseTestEndpoint(server.Listener.Addr().String())

	p := &Proxy{coldStartTimeout: 5 * time.Second}
	_, err := p.waitForRuntimeReady(context.Background(), ep, "test-model")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "out of memory")
}

func TestWaitForRuntimeReady_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"state": "Loading"})
	}))
	defer server.Close()

	ep := parseTestEndpoint(server.Listener.Addr().String())

	p := &Proxy{coldStartTimeout: 500 * time.Millisecond}
	_, err := p.waitForRuntimeReady(context.Background(), ep, "test-model")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
}

func TestTouchLastActiveTime(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:    k8sClient,
		namespace: "default",
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 60*time.Second)

	p.activator.TouchLastActiveTime(context.Background(), "test-model")

	updated := &aiv1alpha2.Model{}
	require.NoError(t, k8sClient.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
	assert.NotNil(t, updated.Status.LastActiveTime)
}

func TestProcessQueueTouchesLastActiveTimeBeforeDirectRuntimeLoad(t *testing.T) {
	RegisterMetrics()

	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, aiv1alpha1.AddToScheme(scheme))
	require.NoError(t, aiv1alpha2.AddToScheme(scheme))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/models/test-model/load":
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/models/test-model/health":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"state": "Loading"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	host, port := splitHostPort(server.Listener.Addr().String())

	model := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-model",
			Namespace: "default",
		},
		Spec: aiv1alpha2.ModelSpec{
			Backend: "vllm",
			Source:  "HF://org/model",
			NodeSelector: map[string]string{
				"kubernetes.io/hostname": "test-node",
			},
		},
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "test-node",
			Labels: map[string]string{"kubernetes.io/hostname": "test-node"},
		},
	}
	runtimePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "runtime-pod",
			Namespace: "default",
			Labels: map[string]string{
				"app.kubernetes.io/component": "flexinfer-runtime",
				"flexinfer.ai/gpu-arch":       "gfx1100",
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "test-node",
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: host,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(model, node, runtimePod).
		WithStatusSubresource(model).
		Build()

	p := &Proxy{
		client:               k8sClient,
		namespace:            "default",
		coldStartTimeout:     25 * time.Millisecond,
		directRuntimeEnabled: true,
		runtimeCache:         NewRuntimeCache(k8sClient, "default", time.Hour),
	}
	p.activator = NewK8sModelActivator(k8sClient, "default", 25*time.Millisecond)
	p.resolver = NewModelResolver(k8sClient, "default")
	p.runtimeCache.endpoints = []*pkgrt.RuntimeEndpoint{{
		PodName:  "runtime-pod",
		PodIP:    host,
		Port:     int32(port),
		NodeName: "test-node",
		GPUArch:  "gfx1100",
		Ready:    true,
	}}
	p.runtimeCache.lastFetch = time.Now()

	queue := &RequestQueue{
		model: "test-model",
		items: make(chan *QueuedRequest, 1),
	}

	p.processQueue(queue)

	updated := &aiv1alpha2.Model{}
	require.NoError(t, k8sClient.Get(context.Background(), client.ObjectKeyFromObject(model), updated))
	assert.NotNil(t, updated.Status.LastActiveTime)
}

// parseTestEndpoint extracts host:port from a test server address into a RuntimeEndpoint.
func parseTestEndpoint(addr string) *pkgrt.RuntimeEndpoint {
	// addr is "127.0.0.1:PORT" or "[::1]:PORT"
	host, port := splitHostPort(addr)
	return &pkgrt.RuntimeEndpoint{
		PodName:  "test-pod",
		PodIP:    host,
		Port:     int32(port),
		NodeName: "test-node",
		Ready:    true,
	}
}

func splitHostPort(addr string) (string, int) {
	// Simple parsing for test addresses
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			port := 0
			for _, c := range addr[i+1:] {
				port = port*10 + int(c-'0')
			}
			host := addr[:i]
			// Strip brackets from IPv6
			if len(host) > 0 && host[0] == '[' {
				host = host[1 : len(host)-1]
			}
			return host, port
		}
	}
	return addr, 0
}

func TestDirectRuntimeLoadWaitsForSharedElection(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, aiv1alpha2.AddToScheme(s))
	m := &aiv1alpha2.Model{ObjectMeta: metav1.ObjectMeta{Name: "humanizer", Namespace: "default"}, Spec: aiv1alpha2.ModelSpec{Backend: "llamacpp", GPU: &aiv1alpha2.GPUSpec{Shared: "radeonvii-models"}}, Status: aiv1alpha2.ModelStatus{SharedGroup: &aiv1alpha2.SharedGroupStatus{State: "Queued"}}}
	p := &Proxy{client: fake.NewClientBuilder().WithScheme(s).WithObjects(m).Build(), namespace: "default"}
	// No runtime discovery is configured: a queued member must return before
	// touching a runtime, irrespective of priority or available VRAM.
	require.False(t, p.tryDirectRuntimeLoad(context.Background(), m.Name))
}

func TestWaitForRuntimeReadyDoesNotRouteDrainingModel(t *testing.T) {
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "Ready", "port": 8004, "draining": polls == 1})
	}))
	defer server.Close()
	ep := parseTestEndpoint(server.Listener.Addr().String())
	p := &Proxy{coldStartTimeout: 5 * time.Second}
	port, err := p.waitForRuntimeReady(context.Background(), ep, "humanizer")
	require.NoError(t, err)
	require.Equal(t, int32(8004), port)
	require.Equal(t, 2, polls)
}

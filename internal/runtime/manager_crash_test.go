package runtime

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/flexinfer/flexinfer/backend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The controller tells a backend that exited on its own from every other
// Failed instance by this pair: state Failed with a closed (draining) ingress.
// It restarts such a lane a bounded number of times and then fails the Model
// (controllers/model_runtime_crash.go). If an exited backend stops reading as
// draining, the controller needs another signal before that changes.
func TestExitedBackendReportsFailedAndDraining(t *testing.T) {
	m := NewManager(ManagerConfig{})
	ingress, err := newModelIngress(0, 1)
	require.NoError(t, err)
	ingress.start()

	cmd := exec.Command("sh", "-c", "exit 1")
	require.NoError(t, cmd.Start())
	loaded := &LoadedModel{
		Name:     "lane",
		Backend:  backend.NameLlamaCpp,
		State:    ModelStateLoading,
		PID:      cmd.Process.Pid,
		LoadedAt: time.Now(),
		cmd:      cmd,
		done:     make(chan error, 1),
		ingress:  ingress,
	}
	m.mu.Lock()
	m.models[loaded.Name] = loaded
	m.mu.Unlock()

	m.monitorProcess(context.Background(), loaded)

	summary, ok := m.Model("lane")
	require.True(t, ok, "an exited backend stays listed until it is unloaded")
	assert.Equal(t, string(ModelStateFailed), summary.State)
	assert.True(t, summary.Draining)
	assert.Contains(t, summary.Error, "exit status 1")
	assert.Equal(t, loaded.PID, summary.PID)
	assert.False(t, summary.LoadedAt.IsZero())
}

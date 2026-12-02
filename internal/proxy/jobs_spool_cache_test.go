package proxy

import (
	"bufio"
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/stretchr/testify/require"
)

// KT-JOBS-LARGE live half (2026-12-02): the 240 MiB diarize job peaked at a
// 226 MiB working set against the 160 MiB bar. The heap stayed near 30 MiB;
// the rest was the ASR step's spool file on the page cache's active list for
// the whole whisper.cpp forward. The harness half had missed it: under its
// 256M limit the kernel kept deactivating file pages, and its on-disk store
// cached a copy of its own. This case runs as the pod does: a store that
// leaves no page cache behind (as MinIO does), no memory pressure, and the
// cgroup's working set read as cAdvisor reads it. The audio is noise, not
// zeros: the multipart reader drains a buffer of zeros whole and reads the
// next page-aligned 4 KiB, and the kernel does not mark a page read that way
// as accessed, so an upload of zeros never shows the double read below.

// uncachedStore is the PVC store with its files dropped from the page cache
// once written and once read, so the store is not in the working set: the
// live proxy stores to MinIO.
type uncachedStore struct{ *pvcStore }

func (s uncachedStore) Put(ctx context.Context, key string, body io.ReadSeeker, size int64, sum, contentType string) (string, error) {
	uri, err := s.pvcStore.Put(ctx, key, body, size, sum, contentType)
	if err == nil {
		dropStoredCache(s.pvcStore, uri)
	}
	return uri, err
}

func (s uncachedStore) Get(ctx context.Context, uri string) (io.ReadCloser, error) {
	rc, err := s.pvcStore.Get(ctx, uri)
	if err != nil {
		return nil, err
	}
	return dropOnClose{ReadCloser: rc, store: s.pvcStore, uri: uri}, nil
}

type dropOnClose struct {
	io.ReadCloser
	store *pvcStore
	uri   string
}

func (d dropOnClose) Close() error {
	err := d.ReadCloser.Close()
	dropStoredCache(d.store, d.uri)
	return err
}

func dropStoredCache(s *pvcStore, uri string) {
	path, err := s.uriPath(uri)
	if err != nil {
		return
	}
	if f, err := os.Open(path); err == nil {
		dropSpoolCache(f)
		_ = f.Close()
	}
}

// noise is a cheap, repeatable stream of pseudo-random bytes (xorshift64*):
// audio-like content for the page-cache case without holding it.
type noise struct{ x uint64 }

func newNoise() io.Reader { return &noise{x: 0x9e3779b97f4a7c15} }

func (n *noise) Read(p []byte) (int, error) {
	for i := 0; i < len(p); i += 8 {
		n.x ^= n.x >> 12
		n.x ^= n.x << 25
		n.x ^= n.x >> 27
		v := n.x * 0x2545f4914f6cdd1d
		for k := 0; k < 8 && i+k < len(p); k++ {
			p[i+k] = byte(v >> (8 * k))
		}
	}
	return len(p), nil
}

// cgroupMemory samples this process's cgroup v2 memory every 20 ms: the peak
// working set (memory.current − inactive_file, as cAdvisor computes
// container_memory_working_set_bytes), anon and active_file. ok is false off
// Linux or without cgroup v2.
type cgroupMemory struct {
	dir                          string
	stop                         chan struct{}
	done                         sync.WaitGroup
	workingSet, anon, activeFile uint64
}

func sampleCgroupMemory(t *testing.T) (*cgroupMemory, bool) {
	t.Helper()
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, false
	}
	path, found := strings.CutPrefix(strings.TrimSpace(string(raw)), "0::")
	if !found {
		return nil, false
	}
	c := &cgroupMemory{dir: "/sys/fs/cgroup" + path, stop: make(chan struct{})}
	if _, err := os.Stat(c.dir + "/memory.current"); err != nil {
		return nil, false
	}
	c.done.Add(1)
	go func() {
		defer c.done.Done()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			c.sample()
			select {
			case <-c.stop:
				c.sample()
				return
			case <-tick.C:
			}
		}
	}()
	return c, true
}

func (c *cgroupMemory) sample() {
	raw, err := os.ReadFile(c.dir + "/memory.current")
	if err != nil {
		return
	}
	current, _ := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	f, err := os.Open(c.dir + "/memory.stat")
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	stat := map[string]uint64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " "); ok {
			stat[k], _ = strconv.ParseUint(v, 10, 64)
		}
	}
	ws := current - min(current, stat["inactive_file"])
	c.workingSet = max(c.workingSet, ws)
	c.anon = max(c.anon, stat["anon"])
	c.activeFile = max(c.activeFile, stat["active_file"])
}

func (c *cgroupMemory) finish() {
	close(c.stop)
	c.done.Wait()
}

// TestStreamedJobLeavesItsSpoolOffTheActiveList runs one large diarize job
// through a whisper.cpp ASR lane (the field check is in the forward's path)
// and the diarization lane. With FLEXINFER_TEST_WORKING_SET_BAR_MIB set, on
// Linux with cgroup v2 (the KT-JOBS-LARGE harness: a 512M scope, as the pod,
// FLEXINFER_TEST_UPLOAD_BYTES=251658240), the cgroup's peak working set must
// stay within the bar.
func TestStreamedJobLeavesItsSpoolOffTheActiveList(t *testing.T) {
	size := largeUploadBytes(t)
	asTheProxy(t)
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.drain.Store(true)
	f.allowInputs(size + 4096)
	pvc, ok := f.p.jobs.cfg.Store.(*pvcStore)
	require.True(t, ok)
	f.p.jobs.cfg.Store = uncachedStore{pvc}

	mem, sampled := sampleCgroupMemory(t)
	j := f.runClaimedJob(t, f.submitJob(t, streamedUploadOf(t, diarizeFields, size, newNoise)))
	if sampled {
		mem.finish()
	}
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	require.Empty(t, spoolEntries(t, f))
	if !sampled {
		t.Log("no cgroup v2 memory files: the working set is not read")
		return
	}
	mib := func(b uint64) float64 { return float64(b) / (1 << 20) }
	t.Logf("upload %d bytes: peak working set %.1f MiB, anon %.1f MiB, active_file %.1f MiB",
		size, mib(mem.workingSet), mib(mem.anon), mib(mem.activeFile))
	if v := os.Getenv("FLEXINFER_TEST_WORKING_SET_BAR_MIB"); v != "" {
		bar, err := strconv.ParseFloat(v, 64)
		require.NoError(t, err)
		require.LessOrEqual(t, mib(mem.workingSet), bar, "peak working set (memory.current - inactive_file)")
	}
}

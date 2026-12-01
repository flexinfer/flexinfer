// Package memlimit sets the Go runtime's soft memory limit from the
// container's memory limit, so the collector works harder as the process
// nears the limit instead of letting garbage carry it over.
//
// Go sizes its heap from what is live (GOGC), not from what the container
// may use: a process whose live heap is half its limit can still be killed by
// the garbage of its next large allocation. The proxy holds whole request
// bodies in memory, and on 2026-12-01 one upload took a 256Mi proxy past its
// limit (KT-DIAR window 2).
package memlimit

import (
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

// headroomPercent is the share of the container's limit left to what the Go
// runtime does not count: the page cache of spool files, socket buffers and
// the kernel's own accounting.
const headroomPercent = 10

// Apply sets the soft memory limit to the cgroup's limit less the headroom
// and returns it. It does nothing, and reports false, when GOMEMLIMIT is set
// (the operator's value wins) or the process has no cgroup memory limit.
func Apply() (int64, bool) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0, false
	}
	cgroup, _ := os.ReadFile("/proc/self/cgroup")
	limit, ok := cgroupLimit("/sys/fs/cgroup", string(cgroup))
	if !ok {
		return 0, false
	}
	soft := limit - limit*headroomPercent/100
	debug.SetMemoryLimit(soft)
	return soft, true
}

// cgroupLimit is the smallest memory limit on the process's cgroup and its
// ancestors under root. procCgroup is the content of /proc/self/cgroup.
func cgroupLimit(root, procCgroup string) (int64, bool) {
	limit := int64(math.MaxInt64)
	note := func(path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return
		}
		// "max" (v2) does not parse; v1 reports no limit as a huge number.
		n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err == nil && n > 0 && n < 1<<60 && n < limit {
			limit = n
		}
	}
	for _, line := range strings.Split(procCgroup, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		switch {
		case parts[0] == "0" && parts[1] == "":
			// v2: walk from the process's cgroup up to the root.
			for dir := filepath.Clean("/" + parts[2]); ; dir = filepath.Dir(dir) {
				note(filepath.Join(root, dir, "memory.max"))
				if dir == "/" {
					break
				}
			}
		case strings.Contains(","+parts[1]+",", ",memory,"):
			note(filepath.Join(root, "memory", parts[2], "memory.limit_in_bytes"))
			note(filepath.Join(root, "memory", "memory.limit_in_bytes"))
		}
	}
	// Inside a container's own cgroup namespace the limit is at the root.
	note(filepath.Join(root, "memory.max"))
	return limit, limit != math.MaxInt64
}

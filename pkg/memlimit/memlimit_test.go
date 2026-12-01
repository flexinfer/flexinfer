package memlimit

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, root, path, content string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCgroupLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		files  map[string]string
		cgroup string
		want   int64
		ok     bool
	}{
		"a container sees its limit at the root (v2)": {
			files: map[string]string{"memory.max": "268435456\n"}, cgroup: "0::/\n", want: 256 << 20, ok: true,
		},
		"a host process takes the tightest ancestor (v2)": {
			files: map[string]string{
				"memory.max":                          "max\n",
				"system.slice/memory.max":             "max\n",
				"system.slice/run-1.scope/memory.max": "268435456\n",
			},
			cgroup: "0::/system.slice/run-1.scope\n", want: 256 << 20, ok: true,
		},
		"an ancestor's smaller limit wins": {
			files: map[string]string{
				"kubepods/memory.max":      "134217728\n",
				"kubepods/pod1/memory.max": "268435456\n",
			},
			cgroup: "0::/kubepods/pod1\n", want: 128 << 20, ok: true,
		},
		"no limit anywhere": {
			files: map[string]string{"memory.max": "max\n"}, cgroup: "0::/\n",
		},
		"v1": {
			files:  map[string]string{"memory/kubepods/pod1/memory.limit_in_bytes": "536870912\n", "memory/memory.limit_in_bytes": "9223372036854771712\n"},
			cgroup: "11:cpu,cpuacct:/kubepods/pod1\n5:memory:/kubepods/pod1\n", want: 512 << 20, ok: true,
		},
		"no cgroup file at all": {},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for path, content := range tc.files {
				write(t, root, path, content)
			}
			got, ok := cgroupLimit(root, tc.cgroup)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Fatalf("cgroupLimit = %d, %v; want %d, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestApplyLeavesAnExplicitLimitAlone(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "1GiB")
	if limit, ok := Apply(); ok || limit != 0 {
		t.Fatalf("Apply = %d, %v with GOMEMLIMIT set", limit, ok)
	}
}

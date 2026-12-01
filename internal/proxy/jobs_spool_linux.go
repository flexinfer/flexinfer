//go:build linux

package proxy

import (
	"os"

	"golang.org/x/sys/unix"
)

// dropSpoolCache writes a finished spool file to disk and drops its pages
// from the page cache. A file written and then read once would otherwise sit
// on the active list, which a pod's working set counts although the kernel
// can reclaim it: a 240 MiB input would read as 240 MiB of proxy memory. Read
// again, the pages come back on the inactive list.
func dropSpoolCache(f *os.File) {
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = unix.Fdatasync(int(fd))
		_ = unix.Fadvise(int(fd), 0, 0, unix.FADV_DONTNEED)
	})
}

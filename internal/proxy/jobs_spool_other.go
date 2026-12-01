//go:build !linux

package proxy

import "os"

// dropSpoolCache is a no-op off Linux (jobs_spool_linux.go).
func dropSpoolCache(*os.File) {}

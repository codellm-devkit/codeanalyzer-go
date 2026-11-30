package utils

import (
	"os"
	"strconv"
	"strings"
)

// cgroupMemoryMax is the cgroup v2 memory limit of the process's container.
const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

// memoryLimitShare is the part of the cgroup limit the Go heap may use. The
// rest covers the page cache, goroutine stacks and the runtime's own use.
const memoryLimitShare = 0.85

// CgroupMemoryLimit returns the Go memory limit for this process: 85 % of the
// cgroup's memory.max (#62). It returns false when the user set GOMEMLIMIT
// (which wins), or when there is no cgroup limit (no file, or "max"), as on
// macOS or a plain host.
func CgroupMemoryLimit(getenv func(string) string, readFile func(string) ([]byte, error)) (int64, bool) {
	if getenv("GOMEMLIMIT") != "" {
		return 0, false
	}
	data, err := readFile(cgroupMemoryMax)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || n <= 0 {
		return 0, false // "max": no limit
	}
	return int64(float64(n) * memoryLimitShare), true
}

// SystemCgroupMemoryLimit is CgroupMemoryLimit for this process.
func SystemCgroupMemoryLimit() (int64, bool) {
	return CgroupMemoryLimit(os.Getenv, os.ReadFile)
}

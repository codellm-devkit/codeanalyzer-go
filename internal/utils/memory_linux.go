package utils

import "syscall"

// peakRSS is the process's peak resident memory; Linux reports ru_maxrss in KiB.
func peakRSS() uint64 {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return uint64(ru.Maxrss) * 1024
}

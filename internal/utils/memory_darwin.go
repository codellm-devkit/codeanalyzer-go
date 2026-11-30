package utils

import "syscall"

// peakRSS is the process's peak resident memory; macOS reports ru_maxrss in bytes.
func peakRSS() uint64 {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return uint64(ru.Maxrss)
}

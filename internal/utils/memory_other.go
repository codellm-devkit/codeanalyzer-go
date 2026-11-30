//go:build !linux && !darwin

package utils

// peakRSS is not read on this platform; LogMemory then leaves it out.
func peakRSS() uint64 { return 0 }

package utils

import (
	"fmt"
	"runtime/metrics"
)

// memorySamples are the runtime metrics LogMemory reads.
var memorySamples = []string{
	"/gc/heap/live:bytes",                 // live heap after the last GC
	"/memory/classes/total:bytes",         // everything the runtime mapped
	"/memory/classes/heap/released:bytes", // of that, returned to the OS
}

// LogMemory logs, under -v, the live heap and the memory the process holds
// from the OS after stage, and the process's peak resident memory so far, so
// a run's log shows which stage reaches the peak (#62).
func LogMemory(stage string) {
	if verbosity < 1 {
		return
	}
	s := make([]metrics.Sample, len(memorySamples))
	for i, name := range memorySamples {
		s[i].Name = name
	}
	metrics.Read(s)
	live, total, released := s[0].Value.Uint64(), s[1].Value.Uint64(), s[2].Value.Uint64()
	msg := fmt.Sprintf("memory after %s: live heap %s, from the OS %s", stage, FormatBytes(live), FormatBytes(total-released))
	if peak := peakRSS(); peak > 0 {
		msg += ", peak RSS " + FormatBytes(peak)
	}
	Info("%s", msg)
}

// FormatBytes renders n in GiB, or in MiB below 1 GiB.
func FormatBytes(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
}

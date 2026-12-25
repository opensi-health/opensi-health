//go:build unix

package vitals

import "syscall"

// processTime is the processor time this process has used, in seconds.
func processTime() (float64, bool) {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		return 0, false
	}

	sec := func(t syscall.Timeval) float64 { return float64(t.Sec) + float64(t.Usec)/1e6 }

	return sec(u.Utime) + sec(u.Stime), true
}

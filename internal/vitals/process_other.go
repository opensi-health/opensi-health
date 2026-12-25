//go:build !unix

package vitals

// processTime is not read on a system we never run a server on.
func processTime() (float64, bool) { return 0, false }

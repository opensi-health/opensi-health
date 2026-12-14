// Package itest holds the process-level integration tests: they build
// ./cmd/opensi and run it as real processes against a real MySQL. Everything
// is behind the `integration` build tag and is started by scripts/itest.sh.
package itest

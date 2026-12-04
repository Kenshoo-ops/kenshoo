//go:build !(linux || darwin)

package main

import "github.com/Kenshoo-ops/kenshoo/internal/doctor"

// freeSpace cannot be answered here: syscall.Statfs does not exist on this platform. The doctor
// turns this into a warning, not a failure.
func freeSpace(string) (uint64, error) { return 0, doctor.ErrUnsupported }

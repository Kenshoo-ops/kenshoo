//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// openReportFile opens path for writing without following a symbolic link (O_NOFOLLOW) and
// without ever blocking on a named pipe (O_NONBLOCK: with no reader the open fails at once).
func openReportFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errSymlink
		}
		return nil, err
	}
	return f, nil
}

//go:build !unix

package main

import "os"

// openReportFile opens path for writing. Without O_NOFOLLOW the symbolic link check is made on
// the path just before the open, which is weaker, but these platforms are not where kenshoo runs.
func openReportFile(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errSymlink
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
}

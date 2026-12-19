//go:build windows

package objectstore

import "os"

// SyncDir verifies the directory exists. NTFS does not allow FlushFileBuffers
// on ordinary directory handles without backup privileges.
func SyncDir(dir string) error {
	_, err := os.Stat(dir)
	return err
}

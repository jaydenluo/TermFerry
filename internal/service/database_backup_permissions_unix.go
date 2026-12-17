//go:build !windows

package service

// os.MkdirTemp creates a directory with owner-only access on Unix.
func makeDatabaseBackupDirectoryPrivate(string) error { return nil }

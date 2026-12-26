//go:build !darwin

package storage

import "os"

func syncActivity(f *os.File) error { return f.Sync() }

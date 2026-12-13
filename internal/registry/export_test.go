package registry

import "os"

// SetSyncFile swaps the file sync used by Journal.
func SetSyncFile(f *FS, fn func(*os.File) error) { f.syncFile = fn }

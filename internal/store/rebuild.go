package store

import (
	"log/slog"
	"os"
)

// OpenOrRebuild opens a database that is only an index over files kept
// elsewhere, such as the ability catalog or memory's notes, at path with
// open. Such an index can always be made again from its source, so a file
// that cannot be opened does not stop anything: it and its journal are
// deleted and open is tried once more, which rebuilds it.
func OpenOrRebuild[T any](logger *slog.Logger, path string, open func(path string) (T, error)) (T, error) {
	opened, err := open(path)
	if err == nil {
		return opened, nil
	}
	logger.Warn("an index could not be opened and is rebuilt", "file", path, "error", err)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	return open(path)
}

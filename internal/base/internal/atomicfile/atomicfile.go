// Package atomicfile replaces files in one step, so that a reader (the
// owner's editor, an instance, the next index sync) sees either the old
// content or the new one and never a half-written file.
package atomicfile

import (
	"bytes"
	"crypto/rand"
	"io"
	"io/fs"
	"os"
)

// TempPrefix starts the name of every temporary file. It makes them hidden
// files, which directory scans skip, so one left behind by a crash is never
// mistaken for content.
const TempPrefix = ".tmp-"

// Write replaces the file called name in root with data.
func Write(root *os.Root, name string, data []byte, perm fs.FileMode) error {
	return Copy(root, name, bytes.NewReader(data), perm)
}

// Copy replaces the file called name in root with everything read from src.
//
// The content goes to a temporary file in the same directory, which is then
// renamed over the target: a rename within one directory is atomic. Working
// through an os.Root means a symbolic link planted in the directory cannot
// redirect the write to somewhere outside it.
func Copy(root *os.Root, name string, src io.Reader, perm fs.FileMode) (err error) {
	temp := TempPrefix + rand.Text()
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			file.Close()
			root.Remove(temp)
		}
	}()
	if _, err = io.Copy(file, src); err != nil {
		return err
	}
	// Without the sync a power cut shortly after the rename could leave an
	// empty file under the final name.
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return root.Rename(temp, name)
}

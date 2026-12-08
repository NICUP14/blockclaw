package abilities

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"blockclaw/internal/paths"
)

// sourceFile is one file of a source folder, by its path inside it.
type sourceFile struct {
	rel        string
	path       string
	executable bool
	size       int64
}

// sourceFiles lists the regular files under dir, sorted by path. Anything
// else (a link, a device) is refused: the folder is copied into an
// instance as it is, and a link would point somewhere else there.
func sourceFiles(dir string) ([]sourceFile, error) {
	var files []sourceFile
	err := filepath.WalkDir(dir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file; a source folder holds files and folders only", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files = append(files, sourceFile{rel: filepath.ToSlash(rel), path: p, executable: info.Mode()&0o111 != 0, size: info.Size()})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	return files, err
}

// hashSource adds a source folder to a fingerprint: each file's path,
// whether it is executable, and its content.
func hashSource(h hash.Hash, dir string) {
	files, err := sourceFiles(dir)
	if err != nil {
		fmt.Fprintf(h, "unreadable %s: %v\n", dir, err)
		return
	}
	for _, file := range files {
		fmt.Fprintf(h, "%s %v %d\n", file.rel, file.executable, file.size)
		if content, err := os.ReadFile(file.path); err == nil {
			h.Write(content)
		}
	}
}

// sourceDestination is where a script's source folder is put inside the
// instance: the recipe's at InstanceSource, a step's in a folder of the
// step's name below it.
func sourceDestination(box *Box, script string) string {
	if script == box.Recipe {
		return paths.InstanceSource
	}
	return path.Join(paths.InstanceSource, strings.TrimSuffix(filepath.Base(script), ".sh"))
}

// pushScript replaces the folder $1 with the archive on standard input,
// root's, readable by everyone and writable by no one else.
const pushScript = `set -eu
rm -rf "$1"
mkdir -p "$1"
tar -x --no-same-owner -C "$1"
chown -R 0:0 "$1"
chmod -R u+rwX,go+rX,go-w "$1"`

// pushSource copies a source folder into the instance at dest, as an
// archive through the command's standard input: a copy, never a mount, so
// the instance sees exactly what was there when it was built.
func (s *Service) pushSource(ctx context.Context, box, dir, dest string) error {
	files, err := sourceFiles(dir)
	if err != nil {
		return err
	}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, file := range files {
		mode := int64(0o644)
		if file.executable {
			mode = 0o755
		}
		if err := writer.WriteHeader(&tar.Header{Name: file.rel, Mode: mode, Size: file.size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		content, err := os.Open(file.path)
		if err != nil {
			return err
		}
		_, err = io.Copy(writer, content)
		content.Close()
		if err != nil {
			return fmt.Errorf("copying %s: %w", file.path, err)
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	output, err := s.instances.Exec(ctx, box, ExecRequest{
		Root:  true,
		Argv:  []string{"sh", "-c", pushScript, "sh", dest},
		Stdin: &archive,
	})
	if err != nil {
		return fmt.Errorf("copying %s into %s: %w", dir, box, err)
	}
	if output.ExitCode != 0 {
		return fmt.Errorf("copying %s into %s failed with exit status %d: %s", dir, box, output.ExitCode,
			strings.TrimSpace(string(output.Stdout)+string(output.Stderr)))
	}
	return nil
}

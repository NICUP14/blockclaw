package abilities

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The kernel runs as its own user and cannot read the owner's files, so
// `claw abilities add ./folder` packs the folder and sends it along. Packing
// and unpacking live together here, so the two sides always agree.

// MaxArchive bounds a packed source.
const MaxArchive = 256 << 20

// PackSource packs a local file or folder into the archive form the
// control socket accepts.
func PackSource(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var packed bytes.Buffer
	compressor := gzip.NewWriter(&packed)
	archive := tar.NewWriter(compressor)
	base := filepath.Base(filepath.Clean(path))

	add := func(file string, info fs.FileInfo) error {
		relative, err := filepath.Rel(path, file)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(filepath.Join(base, relative))
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s is a symbolic link, which cannot be installed", file)
		case info.IsDir():
			return archive.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		case !info.Mode().IsRegular():
			return nil
		}
		mode := int64(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: info.Size()}); err != nil {
			return err
		}
		content, err := os.Open(file)
		if err != nil {
			return err
		}
		defer content.Close()
		_, err = io.Copy(archive, content)
		return err
	}

	if !info.IsDir() {
		err = add(path, info)
	} else {
		err = filepath.WalkDir(path, func(file string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() && entry.Name() == ".git" {
				return filepath.SkipDir
			}
			entryInfo, err := entry.Info()
			if err != nil {
				return err
			}
			return add(file, entryInfo)
		})
	}
	if err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := compressor.Close(); err != nil {
		return nil, err
	}
	if packed.Len() > MaxArchive {
		return nil, fmt.Errorf("%s is larger than %d MB packed", path, MaxArchive>>20)
	}
	return packed.Bytes(), nil
}

// unpackArchive extracts an uploaded archive into dir and returns the path
// of its single top-level entry. Entries that would land outside dir, and
// anything that is not a plain file or folder, are refused.
func unpackArchive(data []byte, dir string) (string, error) {
	decompressor, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	archive := tar.NewReader(io.LimitReader(decompressor, MaxArchive*4))
	top := ""
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := filepath.Clean(filepath.FromSlash(header.Name))
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("the archive entry %q points outside the archive", header.Name)
		}
		first := strings.Split(name, string(filepath.Separator))[0]
		if top == "" {
			top = first
		} else if first != top {
			return "", errors.New("the archive has more than one top-level entry")
		}
		target := filepath.Join(dir, name)
		// The folders are the kernel's own, below its state folder.
		switch header.Typeflag {
		case tar.TypeDir:
			if err := ensureDir(target); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := ensureDir(filepath.Dir(target)); err != nil {
				return "", err
			}
			mode := os.FileMode(0o644)
			if header.Mode&0o111 != 0 {
				mode = 0o755
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
			if err != nil {
				return "", err
			}
			_, copyErr := io.Copy(file, archive)
			closeErr := file.Close()
			if copyErr != nil {
				return "", copyErr
			}
			if closeErr != nil {
				return "", closeErr
			}
		default:
			return "", fmt.Errorf("the archive entry %q is not a plain file or folder", header.Name)
		}
	}
	if top == "" {
		return "", errors.New("the archive is empty")
	}
	return filepath.Join(dir, top), nil
}

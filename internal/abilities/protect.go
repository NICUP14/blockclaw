package abilities

import (
	"context"
	_ "embed"
	"fmt"
	"path"
	"strings"
	"time"

	"blockclaw/internal/paths"
)

// Protected configuration: paths of a box's state that its recipe
// declared with claw-protect (protect.sh). Inside the instance they are
// locked against the agent user; only root changes them, and Claw asks
// it to only after the owner said yes to exactly that write.

// protectScript is installed into every instance by the base setup, in
// place of the line protectSlot in base.sh.
//
//go:embed protect.sh
var protectScript string

const (
	protectSlot = "# protect.sh\n"
	// protectTimeout bounds reading the list and writing a file.
	protectTimeout = time.Minute
)

// baseSetup is what runs first in every fresh instance: base.sh with the
// helper in its place.
var baseSetup = strings.Replace(baseScript, protectSlot, protectScript, 1)

// lockScript locks every protected path. It runs at the end of a build;
// the instance's own unit does the same at every start.
const lockScript = paths.InstanceProtectHelper + " lock"

// lockProtected locks a box's protected configuration, as root
// inside its instance, before a server starts there. The instance's own
// unit does the same at every boot, but in a virtual machine the shared
// folders arrive whenever its agent mounts them, so the kernel does not
// count on the unit having found them: no server of the kernel's starts
// on configuration that is not locked. Locking what is locked already
// changes nothing.
func (s *Service) lockProtected(ctx context.Context, box string) error {
	if box == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, protectTimeout+30*time.Second)
	defer cancel()
	output, err := s.instances.Exec(ctx, box, ExecRequest{Root: true, Argv: []string{paths.InstanceProtectHelper, "lock"}})
	if err != nil {
		return fmt.Errorf("locking the protected configuration of %s before its server starts: %w", box, err)
	}
	if output.ExitCode != 0 {
		return fmt.Errorf("the protected configuration of %s could not be locked (exit status %d: %s), so no server starts there; "+
			"rebuild the box: claw abilities rebuild %s", box, output.ExitCode, strings.TrimSpace(string(output.Stderr)+string(output.Stdout)), box)
	}
	return nil
}

// ProtectedPaths lists a box's protected paths, relative to its
// state, as root inside the instance reads them from its own list. The
// list changes only with a build, so it is kept until the next one.
func (s *Service) ProtectedPaths(ctx context.Context, box string) ([]string, error) {
	s.mu.RLock()
	list, known := s.protected[box]
	s.mu.RUnlock()
	if known {
		return list, nil
	}
	if err := s.protectedReady(box); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, protectTimeout)
	defer cancel()
	output, err := s.instances.Exec(ctx, box, ExecRequest{Root: true, Argv: []string{paths.InstanceProtectHelper, "list"}})
	if err != nil {
		return nil, fmt.Errorf("reading the protected paths of %s: %w", box, err)
	}
	if output.ExitCode != 0 {
		return nil, fmt.Errorf("reading the protected paths of %s: exit status %d: %s", box, output.ExitCode, strings.TrimSpace(string(output.Stderr)))
	}
	list = []string{}
	for _, line := range strings.Split(string(output.Stdout), "\n") {
		if line = strings.TrimSpace(line); validProtectedPath(line) {
			list = append(list, line)
		}
	}
	s.mu.Lock()
	s.protected[box] = list
	s.mu.Unlock()
	return list, nil
}

// WriteProtected replaces a protected path of a box's state, or a
// file inside a protected folder, with content, through root inside the
// instance, and locks it again. Only the owner's answer about exactly this
// write, read by the classifier as approving it, leads here. The
// box's servers are restarted, so they read the new file.
func (s *Service) WriteProtected(ctx context.Context, box, file, content string) error {
	if !validProtectedPath(file) {
		return fmt.Errorf("%q is not a path inside the state of %s", file, box)
	}
	if err := s.protectedReady(box); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, protectTimeout)
	defer cancel()
	output, err := s.instances.Exec(ctx, box, ExecRequest{
		Root: true, Argv: []string{paths.InstanceProtectHelper, "write", file}, Stdin: strings.NewReader(content),
	})
	if err != nil {
		return fmt.Errorf("writing %s in %s: %w", file, box, err)
	}
	if output.ExitCode != 0 {
		return fmt.Errorf("writing %s in %s: exit status %d: %s", file, box, output.ExitCode, strings.TrimSpace(string(output.Stderr)))
	}
	if found, ok := s.box(box); ok {
		for _, manifest := range found.Manifests {
			s.disconnect(manifest.Name)
		}
	}
	return nil
}

// protectedReady refuses a box that is not there to ask.
func (s *Service) protectedReady(box string) error {
	switch {
	case !s.boxKnown(box):
		return fmt.Errorf("there is no box %q", box)
	case s.building(box):
		return fmt.Errorf("the %s box is still being built; try again in a few minutes", box)
	case !s.Ready(box):
		return fmt.Errorf("the %s box's instance is not ready; try again in a few minutes", box)
	}
	return nil
}

func (s *Service) boxKnown(name string) bool {
	_, ok := s.box(name)
	return ok
}

// forgetProtected drops what was read of a box's list, at a build.
func (s *Service) forgetProtected(box string) {
	s.mu.Lock()
	delete(s.protected, box)
	s.mu.Unlock()
}

// validProtectedPath holds a path to what protect.sh accepts: relative to
// the state, clean, and no part of it "." or "..".
func validProtectedPath(file string) bool {
	return file != "" && !strings.ContainsAny(file, "\n\r\x00") && !strings.HasPrefix(file, "/") &&
		path.Clean(file) == file && file != "." && file != ".." && !strings.HasPrefix(file, "../")
}

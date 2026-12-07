package abilities

import (
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// baseScript prepares every fresh instance before its recipe runs.
//
//go:embed base.sh
var baseScript string

const (
	// recipeTimeout bounds one recipe script; installs download a lot.
	recipeTimeout = 45 * time.Minute
	// recipeTail is how much of a failed script's output is reported.
	recipeTail = 2000
)

// buildLocks serialises builds of the same box.
type buildLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

var boxLocks = buildLocks{locks: map[string]*sync.Mutex{}}

func (b *buildLocks) lock(box string) func() {
	b.mu.Lock()
	lock, ok := b.locks[box]
	if !ok {
		lock = &sync.Mutex{}
		b.locks[box] = lock
	}
	b.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// VMPorts lists, by box, the ports each virtual machine box
// exposes. The kernel relays them from its start, so they answer as soon
// as the instance runs, not only once the box is next put to work.
func (s *Service) VMPorts() map[string][]int {
	ports := map[string][]int{}
	for _, box := range s.boxes() {
		if box.Spec.Type == InstanceVM && len(box.Spec.Expose) > 0 {
			ports[box.Name] = box.Spec.Expose
		}
	}
	return ports
}

// boxes returns the current boxes, sorted by name.
func (s *Service) boxes() []*Box {
	s.mu.RLock()
	defer s.mu.RUnlock()
	boxes := make([]*Box, 0, len(s.snapshot.Boxes))
	for _, name := range slices.Sorted(maps.Keys(s.snapshot.Boxes)) {
		boxes = append(boxes, s.snapshot.Boxes[name])
	}
	return boxes
}

// BoxNames lists the boxes, sorted.
func (s *Service) BoxNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Sorted(maps.Keys(s.snapshot.Boxes))
}

func (s *Service) box(name string) (*Box, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	box, ok := s.snapshot.Boxes[name]
	return box, ok
}

// buildMissing makes sure every box has a built, running instance.
// Boxes are built one after another: builds are heavy, and the order
// keeps the machine responsive. Instances whose box is gone are
// deleted first.
func (s *Service) buildMissing(ctx context.Context) {
	s.dropOrphans(ctx)
	for _, box := range s.boxes() {
		if ctx.Err() != nil {
			return
		}
		if err := s.ensureBox(ctx, box); err != nil && ctx.Err() == nil {
			s.logger.Error("box could not be built", "box", box.Name, "error", err)
			s.report(contract.Problem{
				Kind:     "tool-failure",
				Where:    box.Name,
				Summary:  fmt.Sprintf("the %s box could not be built from its recipe", box.Name),
				Evidence: s.redact(err.Error()),
			})
		}
	}
}

// InstanceLister is what an Instances also offers when it can list the
// boxes that have an instance in Claw's project. With it, the
// instance of a box that was removed (a block uninstalled, a
// folder deleted by hand) is deleted too, instead of running on forever.
type InstanceLister interface {
	Boxes(ctx context.Context) ([]string, error)
}

// dropOrphans deletes the instances whose box has neither a shipped
// nor a runtime folder any more. It looks again while holding the
// box's lock, so an install that has just made a new box's
// folder keeps its instance.
func (s *Service) dropOrphans(ctx context.Context) {
	lister, ok := s.instances.(InstanceLister)
	if !ok {
		return
	}
	names, err := lister.Boxes(ctx)
	if err != nil {
		s.logger.Debug("could not list the instances", "error", err)
		return
	}
	for _, name := range names {
		if ctx.Err() != nil || s.boxExists(name) {
			continue
		}
		func() {
			unlock := boxLocks.lock(name)
			defer unlock()
			if s.boxExists(name) {
				return
			}
			if err := s.instances.Delete(ctx, name); err != nil {
				s.logger.Error("could not delete the instance of a removed box", "box", name, "error", err)
				return
			}
			s.setReady(name, false)
			s.logger.Info("deleted the instance of a removed box", "box", name)
		}()
	}
}

// boxExists reports whether a box still has a folder, shipped
// or made at runtime, or is known to the last scan. Anything but a clear
// "not there" counts as there: an instance is never deleted on a doubt.
func (s *Service) boxExists(name string) bool {
	if _, known := s.box(name); known {
		return true
	}
	for _, dir := range []string{filepath.Join(s.layout.EtcBoxes(), name), s.runtimeBoxDir(name)} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// Ready reports whether a box's instance is built and running.
func (s *Service) Ready(box string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ready[box]
}

func (s *Service) setReady(box string, ready bool) {
	s.mu.Lock()
	s.ready[box] = ready
	s.mu.Unlock()
}

// ensureBox makes a box's instance exist, run and be fully
// built. A healthy instance costs one quick check.
func (s *Service) ensureBox(ctx context.Context, box *Box) error {
	unlock := boxLocks.lock(box.Name)
	defer unlock()

	err := s.ensureBuilt(ctx, box)
	s.setReady(box.Name, err == nil)
	return err
}

func (s *Service) ensureBuilt(ctx context.Context, box *Box) error {
	if box.Broken != nil {
		return fmt.Errorf("its box.yaml cannot be read, so its instance is kept as it is, neither built nor deleted, until the file is fixed: %w", box.Broken)
	}
	created, err := s.instances.Ensure(ctx, box.Name, box.Spec)
	if errors.Is(err, ErrInstanceMismatch) {
		built, checkErr := s.isBuilt(ctx, box)
		if checkErr != nil {
			return checkErr
		}
		if built {
			return fmt.Errorf("the %[1]s instance no longer matches its box definition; recreate it with: claw abilities rebuild %[1]s", box.Name)
		}
		// Not built and not matching: what an interrupted build leaves
		// behind, for example an offline box still on the internet.
		created, err = s.recreate(ctx, box)
	}
	if err != nil {
		return err
	}
	if !created {
		built, err := s.isBuilt(ctx, box)
		if err != nil {
			return err
		}
		if built {
			return nil
		}
		s.logger.Warn("instance was never finished or was built from an older recipe; rebuilding", "box", box.Name)
		if _, err := s.recreate(ctx, box); err != nil {
			return err
		}
	}
	return s.build(ctx, box)
}

// recreate deletes a box's instance and makes a fresh one.
func (s *Service) recreate(ctx context.Context, box *Box) (bool, error) {
	if err := s.instances.Delete(ctx, box.Name); err != nil {
		return false, err
	}
	return s.instances.Ensure(ctx, box.Name, box.Spec)
}

// isBuilt reports whether an instance carries the built mark of its
// box's current recipe. One built from an older recipe, steps or
// definition counts as unfinished and is rebuilt the same way; its
// state lives on the host, in the workspace, and is kept. An instance that
// cannot be asked is an error, not an unbuilt instance: rebuilding it from
// scratch would not help and would cost a full build.
func (s *Service) isBuilt(ctx context.Context, box *Box) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	output, err := s.instances.Exec(ctx, box.Name, ExecRequest{Root: true, Argv: []string{"cat", paths.InstanceBuiltMarker}})
	switch {
	case err != nil:
		return false, fmt.Errorf("checking whether the %[1]s instance is built: %[2]w; see: sudo claw status, then run: sudo claw abilities rebuild %[1]s", box.Name, err)
	case output.ExitCode == 0:
		return strings.TrimSpace(string(output.Stdout)) == recipeFingerprint(box), nil
	case output.ExitCode == 1: // cat's answer for a missing file
		return false, nil
	}
	return false, fmt.Errorf("checking whether the %s instance is built: cat exited with status %d: %s",
		box.Name, output.ExitCode, tail(string(output.Stderr), 200))
}

// build runs the base script, the box's recipe and its runtime steps
// in a fresh instance, then marks it built.
//
// Installs need the network, so a box without internet access is put
// online for the duration of its build and taken off again before it is
// marked built: an instance that is still online never counts as finished.
func (s *Service) build(ctx context.Context, box *Box) (err error) {
	s.setBuilding(box.Name, true)
	defer s.setBuilding(box.Name, false)
	defer s.forgetProtected(box.Name)
	defer func() { s.builtOrNot(box.Name, err) }()
	s.logger.Info("building box", "box", box.Name)
	started := time.Now()

	if err := s.ensureStateDir(box.Name); err != nil {
		return err
	}
	online := false
	if !box.Spec.Internet {
		if err := s.instances.SetInternet(ctx, box.Name, true); err != nil {
			return fmt.Errorf("putting %s online for its build: %w", box.Name, err)
		}
		online = true
		// Whatever happens from here, an offline box does not stay
		// online: not when the recipe fails, and not when the build is
		// cancelled (hence a context that cannot be).
		defer func() {
			if !online {
				return
			}
			if err := s.instances.SetInternet(context.WithoutCancel(ctx), box.Name, false); err != nil {
				s.logger.Error("could not take the box back off the internet", "box", box.Name, "error", err)
			}
		}()
	}
	if err := s.runRecipe(ctx, box); err != nil {
		return err
	}
	if online {
		if err := s.instances.SetInternet(ctx, box.Name, false); err != nil {
			return fmt.Errorf("taking %s off the internet: %w", box.Name, err)
		}
		online = false
	}

	if err := s.markBuilt(ctx, box); err != nil {
		return err
	}
	for _, manifest := range box.Manifests {
		s.disconnect(manifest.Name)
		s.markStale(manifest.Name)
	}
	s.logger.Info("box built", "box", box.Name, "took", time.Since(started).Round(time.Second))
	return nil
}

// markBuilt writes the built mark: the fingerprint of what the instance
// now holds (recipeFingerprint). First it takes off the mark the instance
// has carried since its creation (Instances.Finished), so an instance
// never has both: one stopped between the two has neither, is not built,
// and is made afresh like any unfinished one.
func (s *Service) markBuilt(ctx context.Context, box *Box) error {
	if err := s.instances.Finished(ctx, box.Name); err != nil {
		return fmt.Errorf("ending the build of %s: %w", box.Name, err)
	}
	mark := fmt.Sprintf("printf '%%s\\n' %s > %s", recipeFingerprint(box), paths.InstanceBuiltMarker)
	return s.runScript(ctx, box.Name, "marking the build", mark)
}

// runRecipe runs the base script, then the shipped recipe, then the steps
// added at runtime, and locks the protected configuration.
func (s *Service) runRecipe(ctx context.Context, box *Box) error {
	if err := s.runScript(ctx, box.Name, "base setup", baseSetup); err != nil {
		return err
	}
	for _, path := range box.scripts() {
		script, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// A script of root's that brings files gets them copied in first,
		// and $CLAW_SRC pointing at them.
		var extra map[string]string
		if dir, ok := box.Sources[path]; ok {
			dest := sourceDestination(box, path)
			if err := s.pushSource(ctx, box.Name, dir, dest); err != nil {
				return err
			}
			extra = map[string]string{"CLAW_SRC": dest}
		}
		if err := s.runScriptWith(ctx, box.Name, path, string(script), extra); err != nil {
			return err
		}
	}
	// What the recipe protected is locked before anything of the agent's
	// runs here; the instance's own unit locks it at every later start.
	return s.runScript(ctx, box.Name, "locking protected configuration", lockScript)
}

// recipeFingerprint identifies what an instance was built from: the base
// script, the recipe, the steps, the files they install from and the
// box's definition. The built mark holds it, and an instance whose
// mark differs is rebuilt.
func recipeFingerprint(box *Box) string {
	hash := sha256.New()
	hash.Write([]byte(baseSetup))
	for _, path := range box.scripts() {
		if content, err := os.ReadFile(path); err == nil {
			hash.Write(content)
		}
		if dir, ok := box.Sources[path]; ok {
			hashSource(hash, dir)
		}
	}
	// The parsed definition, not the file: a comment changes nothing.
	fmt.Fprintf(hash, "%+v", box.Spec)
	return hex.EncodeToString(hash.Sum(nil))[:16]
}

// runScript runs a shell script as root inside an instance. The shell
// stops at the first failing command.
func (s *Service) runScript(ctx context.Context, box, label, script string) error {
	return s.runScriptWith(ctx, box, label, script, nil)
}

// runScriptWith is runScript with more variables in the script's
// environment.
func (s *Service) runScriptWith(ctx context.Context, box, label, script string, extra map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, recipeTimeout)
	defer cancel()

	env := s.instanceEnv(box)
	scriptEnv := map[string]string{
		"CLAW_UID":        strconv.Itoa(os.Getuid()),
		"CLAW_GID":        strconv.Itoa(os.Getgid()),
		"CLAW_BOX":        box,
		"CLAW_WORKSPACE":  env["CLAW_WORKSPACE"],
		"CLAW_STATE":      env["CLAW_STATE"],
		"CLAW_SHARE":      env["CLAW_SHARE"],
		"CLAW_CACHE_DIR":  env["XDG_CACHE_HOME"],
		"CLAW_ENV":        envFile(env),
		"DEBIAN_FRONTEND": "noninteractive",
	}
	for key, value := range extra {
		scriptEnv[key] = value
	}
	output, err := s.instances.Exec(ctx, box, ExecRequest{
		Root:  true,
		Argv:  []string{"bash", "-euo", "pipefail", "-s"},
		Stdin: strings.NewReader(script),
		Env:   scriptEnv,
	})
	if err != nil {
		return fmt.Errorf("%s in %s: %w", label, box, err)
	}
	if output.ExitCode != 0 {
		return fmt.Errorf("%s in %s failed with exit status %d:\n%s", label, box, output.ExitCode,
			tail(string(output.Stdout)+string(output.Stderr), recipeTail))
	}
	return nil
}

// envFile writes an environment the way systemd's EnvironmentFile= reads
// it, one NAME=value per line, sorted.
func envFile(env map[string]string) string {
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(key + "=" + env[key] + "\n")
	}
	return b.String()
}

func tail(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return "…" + text[len(text)-limit:]
}

// Rebuild recreates a box's instance from its recipe. This is also
// how a box is cleaned. The box's state (settings, logins,
// caches, downloads, work folders) is kept unless resetState is set.
func (s *Service) Rebuild(ctx context.Context, name string, resetState bool) error {
	s.Refresh(false)
	box, ok := s.box(name)
	if !ok {
		return fmt.Errorf("there is no box named %q", name)
	}
	if box.Broken != nil {
		return fmt.Errorf("the %s box is not rebuilt: its box.yaml cannot be read (%v); fix the file first", name, box.Broken)
	}

	unlock := boxLocks.lock(name)
	// From the moment the instance goes, the box is being built: the
	// supervisor leaves it alone instead of taking the gap for a failure.
	// build clears the flag as it finishes; this is for a rebuild that
	// fails before it gets there.
	s.setBuilding(name, true)
	defer s.setBuilding(name, false)
	s.setReady(name, false)
	for _, manifest := range box.Manifests {
		s.disconnect(manifest.Name)
	}
	if err := s.instances.Delete(ctx, name); err != nil {
		unlock()
		return err
	}
	if resetState {
		if err := os.RemoveAll(s.layout.BoxState(name)); err != nil {
			unlock()
			return fmt.Errorf("wiping the settings of %s: %w", name, err)
		}
	}
	unlock()

	if err := s.ensureBox(ctx, box); err != nil {
		return err
	}
	s.recovered(name)
	return nil
}

// Shell runs a command line in a box, by default the one named by
// shell_box. It is never run on the host. Unless dir names another
// folder, it runs in the task's work folder of that box, so the files
// it makes stay there from one call to the next.
func (s *Service) Shell(ctx context.Context, box, command, dir string, taskID int64) (contract.Result, error) {
	name := box
	if name == "" {
		name = s.config().ShellBox
	}
	found, ok := s.box(name)
	if !ok {
		if box == "" {
			return contract.ErrorResult(fmt.Sprintf("the shell box %q does not exist; check shell_box in config.yaml", name)), nil
		}
		return contract.ErrorResult(fmt.Sprintf("there is no box %q; each box that holds abilities is a tool of that name", name)), nil
	}
	if found.Spec.AllowsSecrets() {
		return contract.ErrorResult(fmt.Sprintf("the %s box runs servers that hold secrets, so no command runs there; use another box. To get a file out of it, have its tool save the file into %s, if the tool lets you say where", name, s.layout.Share(name))), nil
	}
	if s.building(name) {
		return contract.ErrorResult(fmt.Sprintf("the %s box is still being built; try again in a few minutes", name)), nil
	}
	work, err := s.workFolder(name, taskID)
	if err != nil {
		return contract.Result{}, err
	}
	if dir == "" {
		dir = work
	}
	output, err := s.instances.Exec(ctx, name, ExecRequest{
		Argv: []string{"bash", "-c", command},
		Env:  s.instanceEnv(name),
		Dir:  dir,
	})
	if err != nil {
		return contract.Result{}, err
	}
	return commandResult(output), nil
}

// holdsSecrets reports whether a box allows secrets: its servers may
// hold them, so none of the agent's code runs there (InstanceSpec.Secrets).
func (s *Service) holdsSecrets(box string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil {
		return false
	}
	found, ok := s.snapshot.Boxes[box]
	return ok && found.Spec.AllowsSecrets()
}

// DropBox deletes a box's instance and its runtime folder. It is
// used when the last ability of a box made at runtime is removed.
func (s *Service) dropBox(ctx context.Context, name string) error {
	unlock := boxLocks.lock(name)
	defer unlock()
	s.forgetProtected(name)
	if err := s.instances.Delete(ctx, name); err != nil {
		return err
	}
	return os.RemoveAll(s.runtimeBoxDir(name))
}

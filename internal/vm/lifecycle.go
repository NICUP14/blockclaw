package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Ensure makes the box's instance exist and run, and returns once it
// can be used: commands execute in it (a virtual machine's agent takes a
// while to come up) and it has an IPv4 address.
//
// A missing instance is created from the spec's image, with its mounts
// (mounts.go), its interface on the online or offline network and isolated
// there, and the limits applied. created then is true, which tells the
// caller to run the box's recipe. If anything fails after the instance
// was made, it is deleted again, so a later Ensure starts over and reports
// created once more instead of handing out an instance that never got its
// recipe.
//
// An existing instance is started if it is stopped. If it differs from the
// spec in type or network, or has no workspace mount at all, nothing is
// changed and the error is ErrMismatch: the box has to be rebuilt
// (Delete, then Ensure). If only its mounts, exposed ports or network
// isolation are not what this version gives an instance, as after an
// update, they are brought up to date, which restarts it. Limits are only applied at creation.
//
// A new instance carries a mark until its caller says its build has
// finished (Finished). One that still carries it and differs from its
// spec was left by an interrupted creation: it is deleted and made
// afresh, and created is true.
//
// A spec for a virtual machine gets a hardened container where Incus
// cannot run virtual machines (machines.go). One made either way is a
// mismatch once the host can, or no longer can, run them: the box has to
// be rebuilt then.
func (m *Manager) Ensure(ctx context.Context, spec Spec) (created bool, err error) {
	name, err := m.instanceName(spec.Box)
	if err != nil {
		return false, err
	}
	if err := spec.check(); err != nil {
		return false, err
	}
	if spec, err = m.resolve(ctx, spec); err != nil {
		return false, err
	}
	network, err := m.networkFor(spec)
	if err != nil {
		return false, err
	}

	release, err := m.locks.acquire(ctx, spec.Box)
	if err != nil {
		return false, err
	}
	defer release()

	if err := m.prepareFolders(spec.Box); err != nil {
		return false, err
	}
	found, err := m.find(ctx, name)
	if err != nil {
		return false, err
	}
	if found == nil {
		if err := m.create(ctx, name, spec, network); err != nil {
			return false, err
		}
		m.log.Info("created instance", "instance", name, "type", spec.Type, "image", spec.Image, "network", network,
			"stands_in_for_a_vm", spec.standIn)
		return true, nil
	}

	if err := m.checkMatches(*found, spec, network); err != nil {
		if !found.unfinished() {
			return false, err
		}
		// Still marked as being built, and not what its spec makes: what
		// an interrupted creation leaves, such as an init Incus finished
		// on its own after Claw stopped, stopped and without its mounts.
		// It never got its recipe, so nothing in it is lost; its state
		// lives in the workspace.
		m.log.Warn("recreating an instance whose build never finished", "instance", name, "reason", err)
		if err := m.remove(ctx, name); err != nil {
			return false, err
		}
		if err := m.create(ctx, name, spec, network); err != nil {
			return false, err
		}
		m.log.Info("created instance", "instance", name, "type", spec.Type, "image", spec.Image, "network", network,
			"stands_in_for_a_vm", spec.standIn)
		return true, nil
	}
	if changes := m.changes(*found, spec); len(changes) > 0 {
		m.log.Info("bringing the instance's mounts and network isolation up to date", "instance", name, "changes", len(changes))
		return false, m.apply(ctx, *found, changes)
	}
	return false, m.startAndWait(ctx, *found)
}

// checkMatches compares an existing instance with what its spec asks for.
func (m *Manager) checkMatches(found instance, spec Spec, network string) error {
	var difference string
	switch {
	case found.specType() != spec.Type && spec.standIn:
		difference = fmt.Sprintf("it is a %s; Incus cannot run virtual machines here (no KVM), so a container stands in for one", found.specType())
	case found.specType() != spec.Type:
		difference = fmt.Sprintf("it is a %s, the spec asks for a %s", found.specType(), spec.Type)
	case spec.standIn && found.lacksStandIn() != "":
		// A container made for a box of type container stands in for no
		// virtual machine: it is not hardened as one.
		difference = fmt.Sprintf("it stands in for a virtual machine but lacks %s", found.lacksStandIn())
	case found.network() != network:
		difference = fmt.Sprintf("it is on network %q, the spec asks for %q", found.network(), network)
	case !found.mountsWorkspace():
		// This is what an interrupted creation leaves behind: an instance
		// that never got its recipe, which adding the mount would hide
		// (one made since the building mark is recreated by Ensure).
		// One that mounts the workspace elsewhere, or differently, was
		// made by an older version and is brought up to date instead.
		difference = fmt.Sprintf("it does not mount the workspace %s", m.workspace)
	default:
		return nil
	}
	return fmt.Errorf("%s: %w: %s; rebuild the box", found.Name, ErrMismatch, difference)
}

// create makes a new instance and brings it up. The order matters: the
// mounts are attached before the first start, because a virtual machine
// mounts what is added while it runs in the order it came.
func (m *Manager) create(ctx context.Context, name string, spec Spec, network string) (err error) {
	if err := m.ensureImageRemote(ctx, spec.Image); err != nil {
		return err
	}
	// A failed init is not followed by a deletion. Incus removes what it
	// began itself, and if it refused because the name is taken, the
	// instance belongs to whoever made it in the meantime. An init cut
	// short by the deadline may still finish inside Incus; the instance it
	// leaves carries the building mark and has no workspace mount, so the
	// next Ensure recreates it.
	if _, err := m.incus(ctx, lifecycleTimeout, m.initArgs(name, spec, network)...); err != nil {
		return err
	}
	// From here on a failure leaves an instance behind that is not usable,
	// and that a later Ensure would mistake for a finished one.
	defer func() {
		if err == nil {
			return
		}
		if cleanupErr := m.discard(ctx, name); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()

	made, err := m.find(ctx, name)
	if err != nil {
		return err
	}
	if made == nil {
		return fmt.Errorf("%s disappeared right after it was created: %w", name, ErrNotFound)
	}
	return m.apply(ctx, *made, m.changes(*made, spec))
}

// initArgs builds the "incus init" command for a spec.
func (m *Manager) initArgs(name string, spec Spec, network string) []string {
	args := []string{"init", spec.Image, name, "--network", network}
	if spec.Type == TypeVM {
		args = append(args, "--vm")
	}
	// The mark goes on in the same call that makes the instance, so one
	// that Incus finishes on its own carries it too (Finished).
	args = append(args, "--config", buildingKey+"=true")
	if spec.standIn {
		args = append(args, standInArgs()...)
	}
	if spec.CPU > 0 {
		args = append(args, "--config", "limits.cpu="+strconv.Itoa(spec.CPU))
	}
	if spec.Memory != "" {
		args = append(args, "--config", "limits.memory="+spec.Memory)
	}
	if spec.Disk != "" {
		// The root disk comes from the default profile; this overrides
		// its size for this instance only.
		args = append(args, "--device", "root,size="+spec.Disk)
	}
	return args
}

// The public image server. A fresh client configuration knows it already;
// it is only added again if it went missing.
const (
	imagesRemote = "images"
	imagesURL    = "https://images.linuxcontainers.org"
)

// ensureImageRemote makes sure the client knows the remote an image such as
// "images:debian/13" refers to.
func (m *Manager) ensureImageRemote(ctx context.Context, image string) error {
	if !strings.HasPrefix(image, imagesRemote+":") {
		return nil
	}
	out, err := m.incus(ctx, queryTimeout, "remote", "list", "--format", "json")
	if err != nil {
		return err
	}
	var remotes map[string]json.RawMessage
	if err := json.Unmarshal(out, &remotes); err != nil {
		return fmt.Errorf("reading the output of incus remote list: %w", err)
	}
	if _, known := remotes[imagesRemote]; known {
		return nil
	}
	_, err = m.incus(ctx, queryTimeout, "remote", "add", imagesRemote, imagesURL, "--protocol", "simplestreams", "--public")
	return err
}

// discard deletes an instance whose creation failed part-way. It runs even
// when the caller's context has ended, since that is a likely reason for the
// failure. It returns nil when the instance is gone.
func (m *Manager) discard(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := m.remove(ctx, name); err != nil {
		m.log.Error("could not delete a half-made instance", "instance", name, "err", err)
		return fmt.Errorf("the half-made instance %s could not be deleted: %w", name, err)
	}
	return nil
}

// remove force-deletes an instance; a missing one is fine.
func (m *Manager) remove(ctx context.Context, name string) error {
	_, err := m.incus(ctx, lifecycleTimeout, "delete", "--force", name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// startAndWait starts an instance unless it runs already, then waits until
// it can be used. Starting also resumes a frozen instance.
func (m *Manager) startAndWait(ctx context.Context, found instance) error {
	if found.Status != incusRunning {
		// "incus start" fails on a running instance, hence the check.
		if _, err := m.incus(ctx, lifecycleTimeout, "start", found.Name); err != nil {
			return err
		}
		m.log.Info("started instance", "instance", found.Name)
	}
	return m.waitReady(ctx, found.Name)
}

// Start starts a box's stopped instance and waits until it can be
// used. Starting a running instance only waits.
func (m *Manager) Start(ctx context.Context, box string) error {
	return m.withExisting(ctx, box, func(found instance) error {
		return m.startAndWait(ctx, found)
	})
}

// Restart restarts a box's instance and waits until it can be used
// again. With force, Incus does not wait for the instance to shut down
// cleanly but stops it at once, which is what recovers a virtual machine
// that hangs. A stopped instance is simply started.
func (m *Manager) Restart(ctx context.Context, box string, force bool) error {
	return m.withExisting(ctx, box, func(found instance) error {
		if found.Status != incusRunning && found.Status != incusFrozen {
			// "incus restart" refuses a stopped instance.
			return m.startAndWait(ctx, found)
		}
		args := []string{"restart", found.Name}
		if force {
			args = append(args, "--force")
		}
		if _, err := m.incus(ctx, lifecycleTimeout, args...); err != nil {
			return err
		}
		m.log.Info("restarted instance", "instance", found.Name, "force", force)
		return m.waitReady(ctx, found.Name)
	})
}

// withExisting runs an operation on a box's instance while holding the
// box's lock. It fails with ErrNotFound when there is no instance.
func (m *Manager) withExisting(ctx context.Context, box string, operate func(instance) error) error {
	name, err := m.instanceName(box)
	if err != nil {
		return err
	}
	release, err := m.locks.acquire(ctx, box)
	if err != nil {
		return err
	}
	defer release()

	found, err := m.find(ctx, name)
	if err != nil {
		return err
	}
	if found == nil {
		return fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	return operate(*found)
}

// buildingKey marks an instance from its creation until the box's
// build has finished (Finished). It is the instance's own Incus
// configuration, so it can be read while the instance is stopped, and one
// that carries it never counts as finished: Ensure recreates it when it
// does not match its spec, and its caller's build check finds no built
// mark in it, since Finished comes before that mark is written.
const buildingKey = "user.claw.building"

// unfinished reports whether the instance still carries the mark of a
// build that has not finished.
func (i instance) unfinished() bool { return i.ExpandedConfig[buildingKey] == "true" }

// Finished removes the mark a box's instance carries while it is being
// built (buildingKey). The caller calls it once the box's recipe has run
// and the instance is ready to be marked built. An instance without the
// mark, such as one made by an earlier version, is left as it is.
func (m *Manager) Finished(ctx context.Context, box string) error {
	return m.withExisting(ctx, box, func(found instance) error {
		if !found.unfinished() {
			return nil
		}
		_, err := m.incus(ctx, queryTimeout, "config", "unset", found.Name, buildingKey)
		return err
	})
}

// Delete removes a box's instance with everything installed in it,
// stopping it first if it runs. The workspace is untouched. Deleting an
// instance that does not exist is not an error.
func (m *Manager) Delete(ctx context.Context, box string) error {
	name, err := m.instanceName(box)
	if err != nil {
		return err
	}
	release, err := m.locks.acquire(ctx, box)
	if err != nil {
		return err
	}
	defer release()

	if err := m.remove(ctx, name); err != nil {
		return err
	}
	m.log.Info("deleted instance", "instance", name)
	return nil
}

// probeTimeout bounds one attempt to run a command in a starting instance.
// A guest that hangs lets the attempt wait, and the wait should go on to the
// next look instead of using up the whole deadline in one.
const probeTimeout = 30 * time.Second

// waitReady waits until an instance has an address and runs commands. It
// looks again after a pause that grows from pollStart to pollMax, until the
// context ends or the default deadline passes.
func (m *Manager) waitReady(ctx context.Context, name string) error {
	ctx, cancel := withDefaultTimeout(ctx, readyTimeout)
	defer cancel()

	missing := "it has not been looked at yet"
	for pause := m.pollStart; ; pause = min(pause*3/2, m.pollMax) {
		stillMissing, err := m.missingForReady(ctx, name)
		switch {
		case err == nil && stillMissing == "":
			return nil
		case ctx.Err() != nil:
			return fmt.Errorf("%s did not become ready, %s: %w", name, missing, context.Cause(ctx))
		case err != nil:
			return err
		}
		missing = stillMissing

		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// missingForReady looks at a starting instance once and says what it still
// lacks, or "" when it is ready.
func (m *Manager) missingForReady(ctx context.Context, name string) (string, error) {
	found, err := m.find(ctx, name)
	switch {
	case err != nil:
		return "", err
	case found == nil:
		return "", fmt.Errorf("%s disappeared while it was starting: %w", name, ErrNotFound)
	case found.Status != incusRunning:
		return "", fmt.Errorf("%s stopped while it was starting: %w", name, ErrNotRunning)
	case found.ipv4() == "":
		return "it has no IPv4 address", nil
	}
	answers, err := m.answers(ctx, name)
	if err != nil || answers {
		return "", err
	}
	return "it does not run commands (a virtual machine needs its agent for that)", nil
}

// answers reports whether a command can be executed in the instance right
// now, by running the smallest one there is.
func (m *Manager) answers(ctx context.Context, name string) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	_, _, err := m.run(probe, nil, "exec", name, "--force-noninteractive", "--", "true")
	var exit *ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit), ctx.Err() == nil && probe.Err() != nil:
		// Incus said no (the agent is not up), or the attempt hung.
		return false, nil
	}
	return false, err
}

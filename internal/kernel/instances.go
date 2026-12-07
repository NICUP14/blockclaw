package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"

	"blockclaw/internal/abilities"
	"blockclaw/internal/vm"
)

// instances adapts the Incus manager to what the ability system needs.
type instances struct {
	manager *vm.Manager
	relays  *relays
}

func (i instances) Ensure(ctx context.Context, box string, spec abilities.InstanceSpec) (bool, error) {
	created, err := i.manager.Ensure(ctx, vm.Spec{
		Box: box, Type: spec.Type, Image: spec.Image, Internet: spec.Internet,
		CPU: spec.CPU, Memory: spec.Memory, Disk: spec.Disk,
		WritableWorkspace: spec.WritableWorkspace(), Expose: spec.Expose,
	})
	if errors.Is(err, vm.ErrMismatch) {
		return false, fmt.Errorf("%w: %v", abilities.ErrInstanceMismatch, err)
	}
	if err == nil && spec.Type == abilities.InstanceVM {
		for _, port := range spec.Expose {
			i.relays.offer(box, port)
		}
	}
	return created, err
}

// offerPorts starts the relays of the virtual machines' exposed ports at
// the kernel's start. A port is otherwise offered only once its box
// is put to work, so after a restart the owner could not reach it, a
// remote view to sign in to a site, say, until the agent used it.
func (k *Kernel) offerPorts() {
	machines, ok := k.machines.(instances)
	if !ok {
		return
	}
	for box, ports := range k.abilities.VMPorts() {
		for _, port := range ports {
			machines.relays.offer(box, port)
		}
	}
}

// relays keeps one relay running for each port of a virtual machine that
// a box exposes (vm.Manager.Relay), for as long as the kernel runs.
type relays struct {
	lifetime context.Context
	run      func(ctx context.Context, box string, port int) error
	logger   *slog.Logger

	mu      sync.Mutex
	running map[string]bool // box:port
}

// offer starts the relay of a box's port unless it runs already. One
// that cannot listen is tried again at the next offer.
func (r *relays) offer(box string, port int) {
	if r == nil {
		return
	}
	key := box + ":" + strconv.Itoa(port)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[key] {
		return
	}
	if r.running == nil {
		r.running = map[string]bool{}
	}
	r.running[key] = true
	go func() {
		err := r.run(r.lifetime, box, port)
		if err != nil {
			r.logger.Error("a virtual machine's exposed port is not offered on the host", "box", box, "port", port, "error", err)
		}
		r.mu.Lock()
		delete(r.running, key)
		r.mu.Unlock()
	}()
}

func (i instances) Restart(ctx context.Context, box string, force bool) error {
	return i.manager.Restart(ctx, box, force)
}

func (i instances) Delete(ctx context.Context, box string) error {
	return i.manager.Delete(ctx, box)
}

func (i instances) Exec(ctx context.Context, box string, request abilities.ExecRequest) (abilities.ExecOutput, error) {
	result, err := i.manager.Exec(ctx, box, execOptions(request), request.Argv...)
	return abilities.ExecOutput{Stdout: result.Stdout, Stderr: result.Stderr, ExitCode: result.ExitCode}, err
}

func (i instances) Command(ctx context.Context, box string, request abilities.ExecRequest) *exec.Cmd {
	return i.manager.Command(ctx, box, execOptions(request), request.Argv...)
}

func (i instances) Address(ctx context.Context, box string) (string, error) {
	return i.manager.Address(ctx, box)
}

// Boxes lists the boxes that have an instance of this kernel's,
// one that mounts its workspace (abilities.InstanceLister). An instance another
// kernel made in the same project is not listed, so it is never taken for
// the instance of a removed box and deleted.
func (i instances) Boxes(ctx context.Context) ([]string, error) {
	statuses, err := i.manager.List(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(statuses))
	for _, status := range statuses {
		names = append(names, status.Box)
	}
	return names, nil
}

func (i instances) SetInternet(ctx context.Context, box string, on bool) error {
	return i.manager.SetInternet(ctx, box, on)
}

func (i instances) Finished(ctx context.Context, box string) error {
	return i.manager.Finished(ctx, box)
}

func execOptions(request abilities.ExecRequest) vm.ExecOptions {
	return vm.ExecOptions{Root: request.Root, Env: request.Env, Dir: request.Dir, Stdin: request.Stdin}
}

// CheckWorkspace verifies that a file written inside the box's
// instance belongs to the kernel's user on the host.
func (i instances) CheckWorkspace(ctx context.Context, box string) error {
	return i.manager.CheckWorkspace(ctx, box)
}

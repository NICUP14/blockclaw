package vm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Boxes without KVM. A box whose box.yaml asks for a virtual machine
// gets one where Incus can run virtual machines, which needs KVM. Where it
// cannot (a VPS without nested virtualisation, say), the box runs in a
// container instead, with everything else about it unchanged: its
// network, mounts, exposed ports and the rules of its box. The container
// is unprivileged, as every container here is, and also gets its own range
// of ids, so root in it maps to ids no other instance has, and no nesting.
// AppArmor and seccomp are what Incus applies to every container. It shares
// the host's kernel all the same: a kernel exploit inside it could reach
// the host (docs/security.md, Known limits).

// standIn is what a container standing in for a virtual machine is set
// to, besides what every container gets. A "false" also holds where the
// key is not set, as that is Incus's default.
var standIn = map[string]string{
	// Its own range of ids, apart from every other instance's.
	"security.idmap.isolated": "true",
	// No containers inside it, so it gets none of the access they need.
	"security.nesting": "false",
	// Root inside is never root outside; the project refuses it anyway.
	"security.privileged": "false",
}

// RunsVirtualMachines reads Incus's description of itself (incus query
// /1.0) and reports whether it can run virtual machines here: whether its
// qemu driver is among those it lists as working. It lists qemu only where
// KVM is there for it.
func RunsVirtualMachines(server []byte) (bool, error) {
	var info struct {
		Environment struct {
			Driver string `json:"driver"`
		} `json:"environment"`
	}
	if err := json.Unmarshal(server, &info); err != nil {
		return false, fmt.Errorf("reading what Incus says of itself: %w", err)
	}
	if info.Environment.Driver == "" {
		return false, errors.New("Incus does not say which kinds of instance it can run")
	}
	for _, driver := range strings.Split(info.Environment.Driver, "|") {
		if strings.TrimSpace(driver) == "qemu" {
			return true, nil
		}
	}
	return false, nil
}

// virtualMachines reports whether Incus runs virtual machines here. It asks
// once; an answer is kept for the manager's life, a failure is not.
func (m *Manager) virtualMachines(ctx context.Context) (bool, error) {
	m.machines.Lock()
	defer m.machines.Unlock()
	if m.machines.known {
		return m.machines.yes, nil
	}
	server, err := m.incus(ctx, queryTimeout, "query", "/1.0")
	if err != nil {
		return false, err
	}
	yes, err := RunsVirtualMachines(server)
	if err != nil {
		return false, err
	}
	m.machines.known, m.machines.yes = true, yes
	if !yes {
		m.log.Warn("Incus cannot run virtual machines here (no KVM): boxes that ask for one run in a hardened container instead")
	}
	return yes, nil
}

// resolve turns a spec that asks for a virtual machine into one for a
// container standing in for it, where Incus cannot run virtual machines.
func (m *Manager) resolve(ctx context.Context, spec Spec) (Spec, error) {
	if spec.Type != TypeVM {
		return spec, nil
	}
	vms, err := m.virtualMachines(ctx)
	if err != nil {
		return spec, fmt.Errorf("asking Incus whether it can run virtual machines: %w", err)
	}
	if !vms {
		spec.Type, spec.standIn = TypeContainer, true
	}
	return spec, nil
}

// standInArgs are the settings "incus init" gives a stand-in, in a fixed
// order.
func standInArgs() []string {
	keys := make([]string, 0, len(standIn))
	for key := range standIn {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var args []string
	for _, key := range keys {
		args = append(args, "--config", key+"="+standIn[key])
	}
	return args
}

// lacksStandIn names the first setting of a stand-in an existing container
// does not have, or returns "".
func (i instance) lacksStandIn() string {
	keys := make([]string, 0, len(standIn))
	for key := range standIn {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		want, have := standIn[key], i.ExpandedConfig[key]
		if (want == "false" && have == "true") || (want != "false" && have != want) {
			return key + "=" + want
		}
	}
	return ""
}

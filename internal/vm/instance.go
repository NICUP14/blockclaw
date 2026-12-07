package vm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Spec describes the instance of one box. Another package loads it
// from the box's box.yaml.
type Spec struct {
	// Box names the box: lower-case letters, digits and dashes.
	Box string
	// Type is TypeContainer or TypeVM.
	Type string
	// Image is the image the instance is created from, such as
	// "images:debian/13".
	Image string
	// Internet puts the instance on the online network instead of the
	// offline one.
	Internet bool
	// CPU limits the number of processors; 0 leaves Incus's default.
	CPU int
	// Memory limits the memory, such as "4GiB"; empty leaves the default.
	Memory string
	// Disk sizes the root disk, such as "20GiB"; empty leaves the default.
	Disk string
	// WritableWorkspace mounts the workspace writable instead of
	// read-only. The caller decides who may ask for it.
	WritableWorkspace bool
	// Expose lists ports of the instance that are offered on the host's
	// 127.0.0.1 at the same number, so a view inside survives a rebuild
	// at the same address: a container's by a proxy device Ensure adds, a
	// virtual machine's by Relay, which the caller runs.
	Expose []int

	// standIn marks a spec that asked for a virtual machine where Incus
	// cannot run one: Type is TypeContainer, and the container gets the
	// stand-in's settings (machines.go). Set by resolve, never by a caller.
	standIn bool
}

// Status is what Incus reports about one box's instance.
type Status struct {
	// Box is the box the instance belongs to.
	Box string
	// Name is the instance name, whether or not the instance exists.
	Name string
	// Exists reports whether there is such an instance. The fields below
	// are only meaningful when it is true.
	Exists bool
	// Running is false for a stopped instance and for a frozen one.
	Running bool
	// Type is TypeContainer or TypeVM.
	Type string
	// IPv4 is the address the kernel reaches the instance at, or "" while
	// it has none.
	IPv4 string
	// Network is the Incus network the instance is attached to, which
	// tells an online instance from an offline one.
	Network string
}

var (
	// A box.yaml written at runtime comes from the agent, and these
	// two fields end up in command arguments, so they are held to a strict
	// shape. Image must not look like an option, and a size must not be
	// able to smuggle further device settings in after a comma.
	validImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,127}$`)
	validSize  = regexp.MustCompile(`^[0-9]{1,9}(%|B|[kKMGTPE]i?B)?$`)
)

// check validates a spec before anything is created from it.
func (s Spec) check() error {
	switch {
	case s.Type != TypeContainer && s.Type != TypeVM:
		return fmt.Errorf("box %s: type %q must be %s or %s", s.Box, s.Type, TypeContainer, TypeVM)
	case !validImage.MatchString(s.Image):
		return fmt.Errorf("box %s: image %q is not an image name", s.Box, s.Image)
	case s.CPU < 0:
		return fmt.Errorf("box %s: cpu cannot be negative", s.Box)
	case s.Memory != "" && !validSize.MatchString(s.Memory):
		return fmt.Errorf("box %s: memory %q is not a size such as 4GiB", s.Box, s.Memory)
	case s.Disk != "" && !validSize.MatchString(s.Disk):
		return fmt.Errorf("box %s: disk %q is not a size such as 20GiB", s.Box, s.Disk)
	}
	seen := map[int]bool{}
	for _, port := range s.Expose {
		if port < 1 || port > 65535 || seen[port] {
			return fmt.Errorf("box %s: expose %d is not a port, or is listed twice", s.Box, port)
		}
		seen[port] = true
	}
	return nil
}

// networkFor picks the bridge a spec's instance is attached to.
func (m *Manager) networkFor(spec Spec) (string, error) {
	if spec.Internet {
		return m.onlineNetwork, nil
	}
	if m.offlineNetwork == "" {
		// Falling back to the online bridge would give internet access to
		// a box that was declared to have none.
		return "", fmt.Errorf("box %s has no internet access, but no offline network is configured", spec.Box)
	}
	return m.offlineNetwork, nil
}

// instance is the part of an entry of "incus list --format json" that this
// package reads.
type instance struct {
	Name            string                       `json:"name"`
	Status          string                       `json:"status"`
	Type            string                       `json:"type"`
	ExpandedConfig  map[string]string            `json:"expanded_config"`
	ExpandedDevices map[string]map[string]string `json:"expanded_devices"`
	// State is null in the listing of an instance whose state Incus could
	// not read.
	State *struct {
		Network map[string]networkInterface `json:"network"`
	} `json:"state"`
}

// networkInterface is one interface as seen from inside the instance.
type networkInterface struct {
	Hwaddr    string `json:"hwaddr"`
	Addresses []struct {
		Family  string `json:"family"`
		Address string `json:"address"`
		Scope   string `json:"scope"`
	} `json:"addresses"`
}

// Incus's own words for an instance's type and state.
const (
	incusContainer = "container"
	incusVM        = "virtual-machine"
	incusRunning   = "Running"
	incusFrozen    = "Frozen"
	incusNIC       = "nic"
)

// status translates an entry of Incus's listing.
func (m *Manager) status(i instance) Status {
	status := Status{
		Box:     strings.TrimPrefix(i.Name, m.prefix),
		Name:    i.Name,
		Exists:  true,
		Running: i.Status == incusRunning,
		Type:    i.specType(),
		Network: i.network(),
	}
	if status.Running {
		status.IPv4 = i.ipv4()
	}
	return status
}

// specType spells the instance's type the way a Spec does. A type this
// package does not know is passed on as Incus names it.
func (i instance) specType() string {
	switch i.Type {
	case incusContainer:
		return TypeContainer
	case incusVM:
		return TypeVM
	}
	return i.Type
}

// mountsWorkspace reports whether the instance has a workspace mount at all,
// the same path as on the host.
func (i instance) mountsWorkspace() bool {
	return i.ExpandedDevices[workspaceDevice]["type"] == "disk"
}

// mountsWorkspaceOf reports whether the instance's workspace mount is the
// given folder on the host.
func (i instance) mountsWorkspaceOf(workspace string) bool {
	return i.mountsWorkspace() && i.ExpandedDevices[workspaceDevice]["source"] == workspace
}

// network returns the Incus network of the instance's interface, or "" when
// it has none.
func (i instance) network() string {
	for _, name := range sortedKeys(i.ExpandedDevices) {
		if device := i.ExpandedDevices[name]; device["type"] == incusNIC {
			return device["network"]
		}
	}
	return ""
}

// ipv4 returns the instance's address on the Incus network.
//
// An instance can have other global addresses, a Docker bridge inside it for
// one, and the interface is named differently in containers (eth0) and
// virtual machines (enp5s0). So the interface is recognised by the hardware
// address Incus gave it. Only if none matches does the first global address
// stand in.
func (i instance) ipv4() string {
	if i.State == nil {
		return ""
	}
	ours := i.hardwareAddresses()
	fallback := ""
	for _, name := range sortedKeys(i.State.Network) {
		nic := i.State.Network[name]
		address := nic.globalIPv4()
		if address == "" {
			continue
		}
		if slices.Contains(ours, nic.Hwaddr) {
			return address
		}
		if fallback == "" {
			fallback = address
		}
	}
	return fallback
}

// hardwareAddresses lists the MAC addresses Incus assigned to the instance's
// interfaces. It records them as volatile.<device>.hwaddr.
func (i instance) hardwareAddresses() []string {
	var addresses []string
	for key, value := range i.ExpandedConfig {
		if strings.HasPrefix(key, "volatile.") && strings.HasSuffix(key, ".hwaddr") {
			addresses = append(addresses, value)
		}
	}
	return addresses
}

func (n networkInterface) globalIPv4() string {
	for _, address := range n.Addresses {
		if address.Family == "inet" && address.Scope == "global" {
			return address.Address
		}
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// listInstances asks Incus for the instances whose names match filter, a
// regular expression. JSON is the one output format that carries the full
// state and is meant for programs.
func (m *Manager) listInstances(ctx context.Context, filter string) ([]instance, error) {
	out, err := m.incus(ctx, queryTimeout, "list", filter, "--format", "json")
	if err != nil {
		return nil, err
	}
	var instances []instance
	if err := json.Unmarshal(out, &instances); err != nil {
		return nil, fmt.Errorf("reading the output of incus list: %w", err)
	}
	return instances, nil
}

// find looks one instance up by name and returns nil when there is none,
// which Incus reports as an empty list rather than as an error.
func (m *Manager) find(ctx context.Context, name string) (*instance, error) {
	// Names consist of letters, digits and dashes, so they need no
	// escaping inside the expression.
	instances, err := m.listInstances(ctx, "^"+name+"$")
	if err != nil {
		return nil, err
	}
	for _, i := range instances {
		if i.Name == name {
			return &i, nil
		}
	}
	return nil, nil
}

// Status reports on a box's instance. A box without an instance
// gives Exists false and no error.
func (m *Manager) Status(ctx context.Context, box string) (Status, error) {
	name, err := m.instanceName(box)
	if err != nil {
		return Status{}, err
	}
	found, err := m.find(ctx, name)
	if err != nil {
		return Status{}, err
	}
	if found == nil {
		return Status{Box: box, Name: name}, nil
	}
	return m.status(*found), nil
}

// List reports on every instance of this manager, sorted by name: those
// that carry its prefix and mount its workspace. Other instances in the
// same Incus project are left out, also those of another kernel that
// shares the project and the prefix (a test run beside the owner's, or two
// test runs), so that nothing that acts on the list touches another's
// instance. One that mounts no workspace yet, half-made, is left out too.
func (m *Manager) List(ctx context.Context) ([]Status, error) {
	instances, err := m.listInstances(ctx, "^"+m.prefix)
	if err != nil {
		return nil, err
	}
	var statuses []Status
	for _, i := range instances {
		box, ours := strings.CutPrefix(i.Name, m.prefix)
		if ours && validBox.MatchString(box) && i.mountsWorkspaceOf(m.workspace) {
			statuses = append(statuses, m.status(i))
		}
	}
	sort.Slice(statuses, func(a, b int) bool { return statuses[a].Name < statuses[b].Name })
	return statuses, nil
}

// Address returns the IPv4 address of a box's instance, for reaching
// the HTTP MCP servers in it.
func (m *Manager) Address(ctx context.Context, box string) (string, error) {
	status, err := m.runningStatus(ctx, box)
	if err != nil {
		return "", err
	}
	if status.IPv4 == "" {
		return "", fmt.Errorf("%s has no IPv4 address yet", status.Name)
	}
	return status.IPv4, nil
}

// runningStatus returns the status of an instance that has to be running,
// and says which of the two ways it is not.
func (m *Manager) runningStatus(ctx context.Context, box string) (Status, error) {
	status, err := m.Status(ctx, box)
	switch {
	case err != nil:
		return status, err
	case !status.Exists:
		return status, fmt.Errorf("%s: %w", status.Name, ErrNotFound)
	case !status.Running:
		return status, fmt.Errorf("%s: %w", status.Name, ErrNotRunning)
	}
	return status, nil
}

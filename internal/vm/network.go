package vm

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// SetInternet moves a box's instance to the network with outside
// access, or back to the one without, and restarts it so that it takes an
// address there.
//
// A box without internet still has to install its tools from
// somewhere: builds and installs run with access switched on for their
// duration, and this is the switch. Moving to the network the instance is
// already on does nothing.
func (m *Manager) SetInternet(ctx context.Context, box string, online bool) error {
	network, err := m.networkFor(Spec{Box: box, Internet: online})
	if err != nil {
		return err
	}
	return m.withExisting(ctx, box, func(found instance) error {
		if found.network() == network {
			return nil
		}
		device := found.interfaceDevice()
		if device == "" {
			return fmt.Errorf("%s has no network interface to move", found.Name)
		}
		if _, err := m.incus(ctx, queryTimeout, "config", "device", "set", found.Name, device, "network="+network); err != nil {
			return err
		}
		m.log.Info("moved instance to another network", "instance", found.Name, "network", network)

		if found.Status != incusRunning && found.Status != incusFrozen {
			return nil
		}
		// A restart is the dependable way to make every kind of guest ask
		// for an address on the new network.
		if _, err := m.incus(ctx, lifecycleTimeout, "restart", found.Name, "--force"); err != nil {
			return err
		}
		return m.waitReady(ctx, found.Name)
	})
}

// interfaceDevice returns the name of the instance's network device, or ""
// when it has none.
func (i instance) interfaceDevice() string {
	for _, name := range slices.Sorted(maps.Keys(i.ExpandedDevices)) {
		if i.ExpandedDevices[name]["type"] == incusNIC {
			return name
		}
	}
	return ""
}

// OfflineNetworkName is the Incus bridge without outside access that
// `claw bootstrap` creates for boxes that need no internet.
const OfflineNetworkName = "claw-offline"

// UserNetworkName is the bridge Incus creates for a restricted user's own
// project. It has outside access and is the "online" network.
func UserNetworkName(uid int) string { return fmt.Sprintf("incusbr-%d", uid) }

// UserProjectName is the confined Incus project of a restricted user.
func UserProjectName(uid int) string { return fmt.Sprintf("user-%d", uid) }

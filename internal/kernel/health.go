// What the kernel knows about its own health, for claw doctor and the
// system module.

package kernel

import (
	"context"
	"fmt"
	"strings"
	"time"

	"blockclaw/internal/contract"
)

// Health describes the kernel's own state and, when available, the host's.
func (k *Kernel) Health(ctx context.Context) string {
	if k.health == nil {
		return k.RuntimeHealth(ctx)
	}
	return strings.TrimSpace(k.health(ctx)) + "\n" + k.RuntimeHealth(ctx)
}

// RuntimeHealth reports what only the running kernel can see: its
// boxes, the shared folder, its loaded secrets, its chat channels and
// what the modules say about themselves.
// `claw doctor` prints this below its own checks of the host.
func (k *Kernel) RuntimeHealth(ctx context.Context) string {
	var report strings.Builder
	building := map[string]bool{}
	for _, unit := range k.abilities.HealthReport() {
		switch {
		case unit.Building:
			building[unit.Unit] = true
			fmt.Fprintf(&report, "info  the %s box is being built\n", unit.Unit)
		case unit.Degraded:
			fmt.Fprintf(&report, "FAIL  %s is degraded since %s: %s\n", unit.Unit, unit.Since.Format("Jan 2 15:04"), unit.Error)
		case unit.BuildFailed:
			fmt.Fprintf(&report, "FAIL  the %s box could not be built (it is retried): %s\n", unit.Unit, unit.Error)
		}
	}
	k.checkWorkspaces(ctx, &report, building)
	if missing := k.secrets.Missing(k.config.SecretNames()); len(missing) > 0 {
		fmt.Fprintf(&report, "FAIL  secrets not loaded: %s\n", strings.Join(missing, ", "))
	}
	for name := range k.config.Channels {
		health, built := k.hub.ChannelHealth(name)
		switch {
		case !built:
			fmt.Fprintf(&report, "FAIL  chat channel %s could not be set up; the kernel's log says why (journalctl -u claw)\n", name)
		case health.Healthy():
			fmt.Fprintf(&report, "ok    chat channel %s is running\n", name)
		default:
			fmt.Fprintf(&report, "FAIL  chat channel %s: %s\n", name, health)
		}
	}
	for _, line := range k.settings.Health() {
		report.WriteString(line + "\n")
	}
	for _, line := range k.moduleHealth(ctx) {
		report.WriteString(line + "\n")
	}
	return strings.TrimRight(report.String(), "\n")
}

// checkWorkspaces writes a file inside every box's instance and
// checks that the kernel can read it back as its own. A result the kernel
// cannot read is filed as an issue instead of failing silently later.
func (k *Kernel) checkWorkspaces(ctx context.Context, report *strings.Builder, building map[string]bool) {
	checker, ok := k.machines.(workspaceChecker)
	if !ok {
		return
	}
	for _, box := range k.abilities.BoxNames() {
		if !k.abilities.Ready(box) {
			if !building[box] {
				fmt.Fprintf(report, "info  the %s box is not built yet\n", box)
			}
			continue
		}
		checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := checker.CheckWorkspace(checkCtx, box)
		cancel()
		if err != nil {
			fmt.Fprintf(report, "FAIL  shared folder in %s: %v\n", box, err)
			k.fileIssue(contract.Problem{Kind: "tool-failure", Where: box,
				Summary: "files in the shared workspace are not usable from the " + box + " box", Evidence: err.Error()})
			continue
		}
		fmt.Fprintf(report, "ok    shared folder in %s: files belong to the kernel's user on both sides\n", box)
	}
}

// workspaceChecker is implemented by an instance manager that can verify
// file ownership across the shared workspace.
type workspaceChecker interface {
	CheckWorkspace(ctx context.Context, box string) error
}

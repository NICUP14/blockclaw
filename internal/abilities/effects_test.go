package abilities

import (
	"strings"
	"testing"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
)

// The classes of an ability the agent installed are its own claim: none
// of its tools only looks, and one that sends counts as external. The
// owner vouches for them by installing the same source themselves.
func TestTheEffectsOfWhatTheAgentInstallsAreNotTakenAtItsWord(t *testing.T) {
	h := newHarness(t, nil)
	h.withBox("cad", "type: container\nimage: images:debian/13\n")
	if _, err := h.install(InstallRequest{
		Kind: store.CapMCP, Source: "joinery-server", By: store.InstalledByAgent, Box: "cad",
		Name: "joinery", Command: "joinery-server --stdio",
	}); err != nil {
		t.Fatal(err)
	}
	effects := func() map[string]guard.Effect {
		got := map[string]guard.Effect{}
		for _, tool := range []string{"echo", "save_note", "send_message"} {
			hit, found, err := h.service.lookup("joinery", tool)
			if err != nil || !found {
				t.Fatalf("lookup %s: %v, %v", tool, found, err)
			}
			got[tool] = hit.Effect
		}
		return got
	}
	// The server says echo only reads; the agent's install does not count it so.
	if got := effects(); got["echo"] != guard.Local || got["save_note"] != guard.Local || got["send_message"] != guard.External {
		t.Errorf("effects of the agent's install = %v", got)
	}
	if err := h.service.Looking(contract.Call{Tool: "joinery.echo"}); err == nil || !strings.Contains(err.Error(), "it is local") {
		t.Errorf("a job's check could call the agent's tool as a read: %v", err)
	}

	// The owner installs the same source: the record is theirs, under the
	// same name, and the classes count as written.
	report, err := h.install(InstallRequest{Kind: store.CapMCP, Source: "joinery-server", By: store.InstalledByOwner, Command: "joinery-server --stdio"})
	if err != nil {
		t.Fatalf("the owner's install of the same source: %v", err)
	}
	if report.Name != "joinery" || !strings.Contains(report.Summary(), "it is now yours") {
		t.Errorf("report = %+v\n%s", report, report.Summary())
	}
	if info, _ := h.service.Info("joinery"); info.InstalledBy != store.InstalledByOwner {
		t.Errorf("installed by %q, want the owner", info.InstalledBy)
	}
	if got := effects(); got["echo"] != guard.Read || got["save_note"] != guard.Local || got["send_message"] != guard.External {
		t.Errorf("effects of the owner's install = %v", got)
	}
}

package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

var switching = guard.Origin{Intent: []string{"switch off the daily digest for now"}}

// labels returns the labels of the tasks started so far.
func (c *clock) labels() []string {
	var labels []string
	for _, task := range c.host.Tasks() {
		labels = append(labels, task.Label)
	}
	return labels
}

// A shipped job switched off in chat neither runs on its schedule nor when
// Claw is idle, and stays off after a restart, while its file on the
// host is left as it was. Switched on again, it runs at its next slot, not
// at once for the slot it missed.
func TestSwitchingOffAShippedJobStopsItsRunsAndSurvivesARestart(t *testing.T) {
	c := newClock(t, "18:00")
	shipped := installShipped(t, c.host)
	c.at("18:00")
	for _, name := range []string{"daily-digest", "retention"} {
		off := run(t, c.jobs, switching, "switch", `{"name":"`+name+`","on":false}`)
		if off.IsError || !strings.HasPrefix(off.Text(), "Switched off job "+name) || len(off.Reverse) != 1 {
			t.Fatalf("switch off %s = %q, reverse %v", name, off.Text(), off.Reverse)
		}
	}

	// A new module over the same folders, as after a restart.
	reopened, err := open(c.host)
	if err != nil {
		t.Fatal(err)
	}
	c.jobs = reopened.(*Jobs)
	if overview := c.jobs.overview(); !strings.Contains(overview, "job daily-digest (0 19 * * *, switched off in chat, in Digest, protected: the owner's)") ||
		!strings.Contains(overview, "job retention (idle 24h, switched off in chat, protected: the owner's)") {
		t.Errorf("the list does not say the jobs are switched off:\n%s", overview)
	}
	c.at("19:00")
	c.jobs.Idle(context.Background())
	for _, label := range c.labels() {
		if label == "daily-digest" || label == "retention" {
			t.Errorf("%s ran while switched off: %v", label, c.labels())
		}
	}
	for name, content := range shipped {
		if data, _ := os.ReadFile(filepath.Join(c.host.EtcDir(), name+".yaml")); string(data) != content {
			t.Errorf("switching changed the owner's file of %s: %q", name, data)
		}
	}

	c.at("19:30")
	on := run(t, c.jobs, guard.Origin{Intent: []string{"switch the digest back on"}}, "switch", `{"name":"daily-digest","on":true}`)
	if on.IsError || !strings.HasPrefix(on.Text(), "Switched on job daily-digest (0 19 * * *, next Tue 1 Dec 19:00, in Digest, protected: the owner's): ") {
		t.Errorf("switch on = %q", on.Text())
	}
	c.at("19:31")
	if strings.Contains(strings.Join(c.labels(), " "), "daily-digest") {
		t.Errorf("switched on, the job ran at once for the slot it missed: %v", c.labels())
	}
	c.host.Clock = time.Date(2026, 12, 1, 19, 0, 0, 0, time.Local)
	c.jobs.startDue(context.Background())
	if !strings.Contains(strings.Join(c.labels(), " "), "daily-digest") {
		t.Errorf("switched on, the job did not run at its next slot: %v", c.labels())
	}
}

// The Undo of a switch is its Reverse call, which switches the job back;
// the Undo of that switches it again.
func TestASwitchIsUndoneByItsReverseCall(t *testing.T) {
	j, host := openJobs(t)
	installShipped(t, host)
	off := run(t, j, switching, "switch", `{"name":"daily-digest","on":false}`)
	if job, _ := j.files.Get("daily-digest"); !job.off {
		t.Fatal("the job was not switched off")
	}
	undo(t, j, off.Reverse)
	if job, _ := j.files.Get("daily-digest"); job.off {
		t.Fatal("Undo did not switch the job on again")
	}
	if started := run(t, j, switching, "run", `{"name":"daily-digest"}`); started.IsError {
		t.Errorf("after Undo the job does not run: %q", started.Text())
	}

	// Switching to where a job already is changes nothing to undo.
	if again := run(t, j, switching, "switch", `{"name":"daily-digest","on":true}`); again.IsError || again.Text() != "daily-digest is already on." || len(again.Reverse) != 0 {
		t.Errorf("switch on again = %q, reverse %v", again.Text(), again.Reverse)
	}
	if missing := run(t, j, switching, "switch", `{"name":"daily-digest"}`); !missing.IsError {
		t.Errorf("a switch without on was taken: %q", missing.Text())
	}
}

// An empty file of the owner's on the host always wins: such a job is not
// switched on from chat, and the answer says how the owner switches it on
// there.
func TestTheHostsEmptyFileWinsOverTheSwitchInChat(t *testing.T) {
	j, host := openJobs(t)
	installShipped(t, host)
	switchOff(t, host, "retention")
	on := run(t, j, switching, "switch", `{"name":"retention","on":true}`)
	if !on.IsError || !strings.Contains(on.Text(), "retention was switched off on the host, so it cannot be switched on from chat") ||
		!strings.Contains(on.Text(), "sudo rm /etc/claw/jobs/retention.yaml, then sudo claw bootstrap") {
		t.Errorf("switch on = %q", on.Text())
	}
	if off := run(t, j, switching, "switch", `{"name":"retention","on":false}`); off.IsError || len(off.Reverse) != 0 ||
		off.Text() != "retention is already switched off on the host: its file in /etc/claw/jobs is empty." {
		t.Errorf("switch off = %q, reverse %v", off.Text(), off.Reverse)
	}

	// Switched off in chat, then on the host: the host's answer comes first.
	run(t, j, switching, "switch", `{"name":"daily-digest","on":false}`)
	switchOff(t, host, "daily-digest")
	if result := run(t, j, switching, "switch", `{"name":"daily-digest","on":true}`); !result.IsError || !strings.Contains(result.Text(), "switched off on the host") {
		t.Errorf("switch on = %q", result.Text())
	}
}

// A job switched off in chat runs once when jobs.run or /jobs run asks,
// and stays switched off; the agent's own jobs switch the same way, and
// the Undo of a delete brings one back switched off, as it was.
func TestARunByHandRunsAJobSwitchedOffInChatOnceAndItStaysOff(t *testing.T) {
	j, host := openJobs(t)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	run(t, j, switching, "switch", `{"name":"digest","on":false}`)
	want := "Started a run of digest now; it reports in the chat villa. It stays switched off."
	if started := run(t, j, owner, "run", `{"name":"digest"}`); started.IsError || started.Text() != want {
		t.Errorf("run = %q", started.Text())
	}
	j.TaskEnded(context.Background(), contract.TaskEnd{ID: 1, Module: Name, Label: "digest", Chat: "villa"})
	if answer, _ := j.Commands()[0].Run(context.Background(), contract.CommandRequest{Argument: "run digest"}); answer != want {
		t.Errorf("/jobs run digest = %q", answer)
	}
	if len(host.Tasks()) != 2 {
		t.Errorf("runs = %+v, want one by the tool and one by the command", host.Tasks())
	}
	if job, _ := j.files.Get("digest"); !job.off {
		t.Error("a run by hand switched the job on")
	}
	j.TaskEnded(context.Background(), contract.TaskEnd{ID: 2, Module: Name, Label: "digest", Chat: "villa"})

	deleted := run(t, j, owner, "delete", `{"name":"digest"}`)
	undo(t, j, deleted.Reverse)
	if job, err := j.files.Get("digest"); err != nil || !job.off {
		t.Errorf("after Undo of the delete: %+v, %v", job, err)
	}
	// A new job of the same name starts on.
	run(t, j, owner, "delete", `{"name":"digest"}`)
	run(t, j, owner, "save", `{"name":"digest","schedule":"30 20 * * *","prompt":"Summarise the day."}`)
	if job, _ := j.files.Get("digest"); job.off {
		t.Error("a new job inherited the switch of an old one")
	}
}

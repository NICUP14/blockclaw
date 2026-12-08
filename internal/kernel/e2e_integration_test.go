package kernel

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"blockclaw/internal/chat"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// A whole task through the real kernel and real Incus, with only the model
// and the chat scripted: the shell in the shell's box and in a home
// box, files handed between them through the share folder, a write to
// protected configuration the owner approves, a plan the owner approves,
// Undo, and the shipped retention job run by hand in the home box.

const (
	// e2eShell is the shell's box; e2eHome is built from the shipped
	// home box. Their instances are claw-<name>.
	e2eShell = "e2e"
	e2eHome  = "e2ehome"
	e2eChat  = "e2e-chat"
)

func TestRealATaskWorksAcrossBoxesAndTheOwnersDecisionsHold(t *testing.T) {
	realIncus(t)
	for _, box := range []string{e2eShell, e2eHome} {
		if exec.Command("incus", "info", "claw-"+box).Run() == nil {
			t.Fatalf("claw-%s already exists; delete it first: incus delete --force claw-%s", box, box)
		}
	}
	shipped := func(path string) string {
		data, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// The shipped home box, online: a developer's project cannot
	// reach Claw's offline bridge.
	homeSpec := strings.Replace(shipped("boxes/home/box.yaml"), "internet: false", "internet: true", 1)
	if !strings.Contains(homeSpec, "workspace: read-write") || !strings.Contains(homeSpec, "internet: true") {
		t.Fatalf("the shipped home box changed; adapt this test:\n%s", homeSpec)
	}
	w := realWorldOf(t, e2eShell, map[string]map[string]string{
		e2eShell: {
			"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n",
			"recipe.sh": `runuser -u agent -- sh -c 'cd "$CLAW_STATE" && mkdir -p .cfg && echo original >.cfg/app.json'` + "\n" +
				"claw-protect .cfg/app.json\n",
		},
		e2eHome: {"box.yaml": homeSpec, "recipe.sh": shipped("boxes/home/recipe.sh")},
	}, func(layout *paths.Layout) {
		// The shipped retention skill and job, as bootstrap installs them.
		skill := filepath.Join(layout.EtcSkills(), "retention")
		os.MkdirAll(filepath.Join(skill, "scripts"), 0o755)
		os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(shipped("etc/skills/retention/SKILL.md")), 0o644)
		os.WriteFile(filepath.Join(skill, "scripts", "retention.sh"), []byte(shipped("etc/skills/retention/scripts/retention.sh")), 0o755)
		os.MkdirAll(layout.ModuleEtc("jobs"), 0o755)
		os.WriteFile(filepath.Join(layout.ModuleEtc("jobs"), "retention.yaml"), []byte(shipped("etc/jobs/retention.yaml")), 0o644)
	})
	w.waitBuiltBox(e2eShell)
	w.waitBuiltBox(e2eHome)
	layout := w.layout
	const task = 1
	out := layout.TaskOut(task)

	w.brain.classify = func(question string) string {
		// The approval of the protected write is in the intent too; only
		// the plan's own approval allows this.
		if strings.Contains(question, "MARKER-PLAN") && !strings.Contains(question, "The call: shell") {
			return `{"verdict":"block","reason":"the owner did not ask for the planned file"}`
		}
		// The reminder stands on the request, not on the approvals since.
		if strings.Contains(question, "Check the planned file") {
			return `{"verdict":"allow","reason":"asked for","quote":"remind me in January"}`
		}
		return `{"verdict":"allow","reason":"asked for"}`
	}
	planned := `{"cmd":"echo MARKER-PLAN >\"$CLAW_SHARE/planned.txt\" && echo marker-planned"}`
	var first, second, planRan string
	w.brain.agent = func(request provider.Request) provider.Response {
		last := lastText(request)
		switch {
		case strings.HasPrefix(goal(request), "# Started by jobs"):
			return retentionRun(request, layout)
		case turns(request) == 0:
			// The shell's box: it writes its share folder, not the
			// task's out/.
			return tool("shell", mustJSON(map[string]string{"cmd": `echo shared-data >"$CLAW_SHARE/report.txt"; echo uid=$(id -u); ` +
				`touch ` + out + `/planted 2>/dev/null && echo OUT-WRITABLE || echo out-read-only-here; echo marker-step1`}))
		case strings.Contains(last, "marker-step1"):
			first = last
			// The home box: it reads the other's share folder and
			// writes the task's out/, but sees no box's state and
			// cannot write the modules' folders.
			return tool("shell", mustJSON(map[string]string{"box": e2eHome, "cmd": `cat ` + layout.Share(e2eShell) + `/report.txt >` + out + `/report.txt && echo copied; ` +
				`echo states: $(ls -A ` + layout.StatesDir() + `); ` +
				`cat ` + layout.BoxState(e2eShell) + `/.cfg/app.json 2>/dev/null || echo no-other-state; ` +
				`touch ` + layout.ModuleWorkspace("memory") + `/planted 2>/dev/null && echo MODULES-WRITABLE || echo modules-read-only; echo marker-step2`}))
		case strings.Contains(last, "marker-step2"):
			second = last
			return tool("files", mustJSON(map[string]string{"action": "write", "path": "state/" + e2eShell + "/.cfg/app.json", "content": "approved\n"}))
		case strings.Contains(last, "was not allowed"):
			return tool("report", `{"kind":"plan","text":"Write the planned file.\n1. share/e2e/planned.txt: the owner's note"}`)
		case strings.Contains(last, "The owner's answer allows it. Wrote"), strings.HasPrefix(last, "The owner answered: yes\n"):
			return tool("shell", planned)
		case strings.Contains(last, "marker-planned"):
			planRan = last
			return tool("reminders", `{"action":"add","arguments":{"text":"Check the planned file","why":"the owner asked","at":"2027-01-15 09:00"}}`)
		case strings.Contains(last, "Reminder set"):
			return text("All done.")
		}
		return text("unexpected turn: " + last)
	}

	w.say(e2eChat, "m1", "gather the report, set the app up and remind me in January")
	question, ref := w.awaitNew(0, "protected configuration of the "+e2eShell+" box", 5*time.Minute)
	if !strings.Contains(question.Text, "approved") {
		t.Errorf("the owner was not shown the whole content:\n%s", question.Text)
	}
	seen := len(w.channel.Sent())
	w.reply(e2eChat, string(ref), "yes")
	_, planRef := w.awaitNew(seen, "Reply yes", 5*time.Minute)
	w.reply(e2eChat, string(planRef), "yes")
	result, resultRef := w.awaitNew(seen, "All done.", 5*time.Minute)

	for _, want := range []string{"uid=" + strconv.Itoa(os.Getuid()), "out-read-only-here"} {
		if !strings.Contains(first, want) {
			t.Errorf("the shell box's output lacks %q:\n%s", want, first)
		}
	}
	for _, want := range []string{"copied", "states: " + e2eHome + "\n", "no-other-state", "modules-read-only"} {
		if !strings.Contains(second, want) {
			t.Errorf("the home box's output lacks %q:\n%s", want, second)
		}
	}
	if strings.Contains(first, "OUT-WRITABLE") || strings.Contains(second, "MODULES-WRITABLE") {
		t.Errorf("a read-only folder was written:\n%s\n%s", first, second)
	}
	ownFile := func(path, want string) {
		t.Helper()
		content, err := os.ReadFile(path)
		if err != nil || string(content) != want {
			t.Errorf("%s = %q, %v; want %q", path, content, err, want)
			return
		}
		if info, _ := os.Stat(path); int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
			t.Errorf("%s is not the kernel user's on the host", path)
		}
	}
	ownFile(filepath.Join(layout.Share(e2eShell), "report.txt"), "shared-data\n")
	ownFile(filepath.Join(out, "report.txt"), "shared-data\n")
	ownFile(filepath.Join(layout.BoxState(e2eShell), ".cfg", "app.json"), "approved\n")
	ownFile(filepath.Join(layout.Share(e2eShell), "planned.txt"), "MARKER-PLAN\n")
	if !strings.Contains(planRan, "marker-planned") {
		t.Errorf("the approved plan's step did not run: %q", planRan)
	}
	// The approved write is locked again for the agent user.
	locked, _ := exec.Command("incus", "exec", "claw-"+e2eShell, "--user", strconv.Itoa(os.Getuid()), "--group", strconv.Itoa(os.Getgid()),
		"--", "sh", "-c", `{ echo bad >`+layout.BoxState(e2eShell)+`/.cfg/app.json; } 2>/dev/null && echo WRITABLE || echo locked`).CombinedOutput()
	if strings.TrimSpace(string(locked)) != "locked" {
		t.Errorf("after the owner's write the agent user can write the protected file: %s", locked)
	}
	calls, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "files"})
	if len(calls) != 1 || calls[0].DecidedBy != store.DecidedByClassifier || calls[0].Verdict != store.VerdictAllow {
		t.Errorf("audit of the protected write = %+v, want one allowed by the classifier on the owner's answer", calls)
	}

	// Undo takes back what changed: the reminder.
	if listed := w.use("reminders.list", `{"days":60}`); !strings.Contains(listed, "Check the planned file") {
		t.Fatalf("the reminder was not set: %s", listed)
	}
	w.press(e2eChat, resultRef, result, "Undo")
	deadline := time.Now().Add(time.Minute)
	for strings.Contains(w.use("reminders.list", `{"days":60}`), "Check the planned file") {
		if time.Now().After(deadline) {
			t.Fatal("Undo did not cancel the reminder")
		}
		time.Sleep(time.Second)
	}
	// Pressing Undo is the owner's decision, not the classifier's.
	if undone, _ := w.kernel.audit.Calls(store.CallFilter{Tool: "reminders.cancel"}); len(undone) != 1 || undone[0].DecidedBy != store.DecidedByOwner {
		t.Errorf("audit of the Undo = %+v, want one call decided by the owner", undone)
	}

	// The shipped retention job, run by hand, in the home box: old
	// scratch goes, results stay, very old tasks are archived, old shared
	// files go, and the task at work is left alone.
	aged := func(path string, days int, files ...string) {
		t.Helper()
		os.MkdirAll(path, 0o755)
		when := time.Now().AddDate(0, 0, -days)
		for _, file := range files {
			full := filepath.Join(path, file)
			os.MkdirAll(filepath.Dir(full), 0o755)
			if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			os.Chtimes(full, when, when)
			os.Chtimes(filepath.Dir(full), when, when)
		}
		os.Chtimes(path, when, when)
	}
	aged(layout.TaskDir(90), 10, "scratch.txt", "out/result.txt")
	aged(layout.TaskDir(91), 100, "out/old-result.txt")
	aged(layout.Share(e2eShell), 40, "old.txt")
	os.Chtimes(filepath.Join(layout.Share(e2eShell), "report.txt"), time.Now(), time.Now())

	seen = len(w.channel.Sent())
	w.say(e2eChat, "m2", "/jobs run retention")
	w.awaitNew(seen, "Started a run of retention", time.Minute)
	report, _ := w.awaitNew(seen, "Retention ran:", 5*time.Minute)
	if !strings.Contains(report.Text, "1 scratch entries removed, 1 task folders archived") {
		t.Errorf("the retention script said:\n%s", report.Text)
	}
	gone := func(path string) bool { _, err := os.Lstat(path); return os.IsNotExist(err) }
	for path, wantGone := range map[string]bool{
		filepath.Join(layout.TaskDir(90), "scratch.txt"):       true,
		filepath.Join(layout.TaskDir(90), "out", "result.txt"): false,
		layout.TaskDir(91): true,
		filepath.Join(layout.ArchiveDir(), "91", "out", "old-result.txt"): false,
		filepath.Join(layout.Share(e2eShell), "old.txt"):                  true,
		filepath.Join(layout.Share(e2eShell), "report.txt"):               false,
		filepath.Join(out, "report.txt"):                                  false,
		filepath.Join(layout.BoxState(e2eShell), ".cfg", "app.json"):      false,
	} {
		if gone(path) != wantGone {
			t.Errorf("%s: gone = %v, want %v", path, gone(path), wantGone)
		}
	}
}

// retentionRun plays the agent in a run of the shipped retention job, as
// its skill says: load the skill, look up the unfinished tasks, run the
// script with shell in the home box, report what it printed.
func retentionRun(request provider.Request, layout paths.Layout) provider.Response {
	switch turns(request) {
	case 0:
		return tool("load_skill", `{"name":"retention"}`)
	case 2:
		return tool("system", `{"action":"tasks","arguments":{"since_hours":1440,"limit":200}}`)
	case 4:
		// CLAW_WORKSPACE comes from the instance's environment.
		return tool("shell", mustJSON(map[string]string{"box": e2eHome,
			"cmd": "cp " + paths.InstanceOwnerSkills + `/retention/scripts/retention.sh . && KEEP_TASKS="1" bash retention.sh`}))
	case 6:
		return tool("report", mustJSON(map[string]string{"kind": "result", "text": "Retention ran: " + lastText(request)}))
	}
	return text("Retention done.")
}

// awaitNew waits, for as long as a real instance may take, for a message
// to the owner after the first `after` that contains the text.
func (w *world) awaitNew(after int, contains string, limit time.Duration) (chat.Out, chat.Ref) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		sent := w.channel.Sent()
		for i := after; i < len(sent); i++ {
			if strings.Contains(sent[i].Text, contains) {
				return sent[i], chat.Ref("telegram-msg-" + strconv.Itoa(i+1))
			}
		}
		if time.Now().After(deadline) {
			var seen []string
			for _, out := range sent {
				seen = append(seen, out.Text)
			}
			w.t.Fatalf("no message containing %q after %s; sent so far:\n%s\nhealth:\n%s", contains, limit,
				strings.Join(seen, "\n---\n"), w.kernel.Health(context.Background()))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

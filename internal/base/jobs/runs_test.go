package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/guard"
)

// ask calls one of the module's tools as the owner's task, and returns
// its text; it fails the test on an error.
func ask(t *testing.T, j *Jobs, tool, args string) string {
	t.Helper()
	result := run(t, j, guard.Origin{Chat: "villa", Intent: []string{"set it up"}}, tool, args)
	if result.IsError {
		t.Fatalf("%s %s: %s", tool, args, result.Text())
	}
	return result.Text()
}

// Every way a run can go is recorded, with the judge's reason, and the
// two read-only actions list the runs, newest first, and read one whole.
func TestEveryRunIsRecordedWithHowItWent(t *testing.T) {
	model := &judgeModel{}
	j, output, host, _ := watching(t, model)
	j.files.Save(offerWatch)
	ctx := context.Background()
	verdict := func(relevant, needsRun bool, summary, reason string) string {
		data, _ := json.Marshal(map[string]any{"relevant": relevant, "urgent": false, "done": false, "needs_run": needsRun, "summary": summary, "reason": reason})
		return string(data)
	}
	step := func(out, judged string) {
		t.Helper()
		*output, model.verdict = out, judged
		host.Clock = host.Clock.Add(15 * time.Minute)
		j.start(ctx, offerWatch)
	}
	step(`{"messages":["ad"]}`, verdict(false, false, "", "only the ad changed"))
	step(`{"messages":["ad"]}`, "")
	step(`{"messages":["offer"]}`, verdict(true, false, "The supplier's offer arrived.", "the offer the owner waits for"))
	step(`{"messages":["reply"]}`, verdict(false, true, "", "a reply that should be read in full"))
	step("fail", "")
	step("fail", "")
	model.err = errors.New("the model is down")
	step(`{"messages":["other"]}`, "")
	host.FailTask = errors.New("the task has nowhere to report")
	host.Clock = host.Clock.Add(15 * time.Minute)
	j.start(ctx, Job{Name: "offer", Prompt: "Look for the offer."})

	listed := ask(t, j, "runs", `{"name":"offer"}`)
	want := []string{
		"#8 Tue 1 Dec 09:30: could not go on: the task has nowhere to report",
		"#7 Tue 1 Dec 09:15: started a task, task #3: the check's output changed, and judging it failed",
		"#6 Tue 1 Dec 09:00: check broken, waiting: mail.imap_get_latest_emails failed: IMAP login failed; a full run started Tue 1 Dec 08:45, and the next may start from Tue 1 Dec 14:45",
		"#5 Tue 1 Dec 08:45: check broken, task #2: mail.imap_get_latest_emails failed: IMAP login failed; a full run started instead",
		"#4 Tue 1 Dec 08:30: started a task, task #1: the check's output changed, and the judge asked for a full run: a reply that should be read in full",
		"#3 Tue 1 Dec 08:15: told the owner: The supplier's offer arrived.",
		"#2 Tue 1 Dec 08:00: unchanged",
		"#1 Tue 1 Dec 07:45: not worth telling: only the ad changed",
	}
	at := -1
	for _, line := range want {
		next := strings.Index(listed, line)
		if next < 0 || next < at {
			t.Errorf("runs lacks %q, or lists it out of order:\n%s", line, listed)
		}
		at = next
	}

	if one := ask(t, j, "run_info", `{"name":"offer","run":4}`); !strings.Contains(one, "Run #4 of offer") ||
		!strings.Contains(one, "a reply that should be read in full") || !strings.Contains(one, "task #1: read it with system action task") {
		t.Errorf("run_info #4 = %q", one)
	}
	if limited := ask(t, j, "runs", `{"name":"offer","limit":2}`); strings.Count(limited, "\n- #") != 2 || !strings.Contains(limited, "#8 ") {
		t.Errorf("runs with limit 2 = %q", limited)
	}
	if result, _ := j.Call(ctx, "run_info", json.RawMessage(`{"name":"offer","run":9}`)); !result.IsError || !strings.Contains(result.Text(), "#1 to #8") {
		t.Errorf("a run that does not exist = %q", result.Text())
	}
}

// A run started by hand is recorded too, and a job that is deleted takes
// its runs with it: a new job of its name starts with none.
func TestARunByHandIsRecordedAndADeletedJobTakesItsRuns(t *testing.T) {
	j, _ := newJobs(t)
	ctx := context.Background()
	ask(t, j, "save", `{"name":"digest","schedule":"0 18 * * *","prompt":"Sum up the day."}`)
	if text, started := j.runNow(ctx, "digest", "jobs.list", asked{}); !started {
		t.Fatal(text)
	}
	if listed := ask(t, j, "runs", `{"name":"digest"}`); !strings.Contains(listed, "#1 Tue 1 Dec 07:30: started a task, task #1: started by hand") {
		t.Errorf("runs = %q", listed)
	}
	ask(t, j, "delete", `{"name":"digest"}`)
	if result, _ := j.Call(ctx, "runs", json.RawMessage(`{"name":"digest"}`)); !result.IsError {
		t.Errorf("the runs of a deleted job = %q", result.Text())
	}
	ask(t, j, "save", `{"name":"digest","schedule":"0 18 * * *","prompt":"Sum up the day."}`)
	if listed := ask(t, j, "runs", `{"name":"digest"}`); listed != "digest has not run yet." {
		t.Errorf("a new job of the same name = %q", listed)
	}
}

package jobs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"blockclaw/internal/contract"
)

func TestParseJob(t *testing.T) {
	job, err := parseJob([]byte(`
name: morning-mail
schedule: "40 7 * * 1-5"
chat: inbox
prompt: Triage new mail since the last run and report what needs me today.
`))
	if err != nil {
		t.Fatal(err)
	}
	if job.Name != "morning-mail" || job.Chat != "inbox" || job.Mode != ModeDefault || job.Notify != NotifyJobReport {
		t.Errorf("job = %+v", job)
	}

	tests := []struct{ name, yaml, want string }{
		{"empty", "", "the job file is empty"},
		{"unknown key", "name: x\nschedule: '* * * * *'\nprompt: p\nwhen: now\n", "field when not found"},
		{"bad name", "name: Morning Mail\nschedule: '* * * * *'\nprompt: p\n", `job name "Morning Mail" must be`},
		{"no schedule", "name: x\nprompt: p\n", "schedule is required"},
		{"bad schedule", "name: x\nschedule: every day\nprompt: p\n", `schedule "every day" is not a cron expression`},
		{"six fields", "name: x\nschedule: '0 30 20 * * *'\nprompt: p\n", "is not a cron expression"},
		{"every", "name: x\nschedule: '@every 1s'\nprompt: p\n", "is not a cron expression"},
		{"descriptor", "name: x\nschedule: '@daily'\nprompt: p\n", "is not a cron expression"},
		{"time zone", "name: x\nschedule: 'CRON_TZ=UTC 0 9 * * *'\nprompt: p\n", "is not a cron expression"},
		{"idle without how often", "name: x\nschedule: idle\nprompt: p\n", `write it as "idle 24h"`},
		{"idle in days", "name: x\nschedule: idle 1d\nprompt: p\n", "such as 24h or 168h"},
		{"no prompt", "name: x\nschedule: '* * * * *'\n", "prompt is required"},
		{"bad mode", "name: x\nschedule: '* * * * *'\nprompt: p\nmode: write\n", `mode "write" must be left out or be read`},
		{"bad notify", "name: x\nschedule: '* * * * *'\nprompt: p\nnotify: loudly\n", `notify "loudly" must be left out or be digest`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseJob([]byte(tt.yaml)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestJobFiles(t *testing.T) {
	files := jobFiles{dir: filepath.Join(t.TempDir(), "jobs")}

	// A job saved before, with the words it was judged on then, still loads.
	digest := Job{Name: "evening-digest", Schedule: "30 20 * * *", Prompt: "Summarise today.", Notify: NotifyDigest,
		Intent: []string{"send me a digest every evening"}}
	if err := files.Save(digest); err != nil {
		t.Fatal(err)
	}
	if err := files.Save(Job{Name: "bad", Schedule: "nope", Prompt: "p"}); err == nil {
		t.Error("an invalid job was saved")
	}

	got, err := files.Get("evening-digest")
	if err != nil || got.Notify != NotifyDigest || len(got.Intent) != 1 || got.Intent[0] != "send me a digest every evening" {
		t.Errorf("Get = %+v, %v", got, err)
	}

	// A broken file and a misnamed one are reported without hiding the rest.
	os.WriteFile(filepath.Join(files.dir, "broken.yaml"), []byte("name: ["), 0o600)
	os.WriteFile(filepath.Join(files.dir, "other.yaml"), []byte("name: different\nschedule: '* * * * *'\nprompt: p\n"), 0o600)
	list, problems := files.List()
	var own []Job
	for _, job := range list {
		if !job.protected { // the defaults are listed too
			own = append(own, job)
		}
	}
	if len(own) != 1 || own[0].Name != "evening-digest" || len(problems) != 2 {
		t.Errorf("List = %+v with problems %v", list, problems)
	}

	if err := files.Delete("evening-digest"); err != nil {
		t.Fatal(err)
	}
	if err := files.Delete("evening-digest"); err == nil || !strings.Contains(err.Error(), "there is no job named") {
		t.Errorf("deleting twice: %v", err)
	}
	for _, name := range []string{"../escape", "", "UPPER"} {
		if _, err := files.Get(name); err == nil {
			t.Errorf("Get(%q) did not fail", name)
		}
		if err := files.Delete(name); err == nil {
			t.Errorf("Delete(%q) did not fail", name)
		}
	}
}

func TestAJobsCheckAndNotebookSurviveTheFile(t *testing.T) {
	files := jobFiles{dir: t.TempDir()}
	job := Job{
		Name: "mail", Schedule: "*/15 * * * *", Prompt: "Tell me about mail that needs me.", Mode: ModeRead, Role: "fast",
		Until:    "the supplier's offer has arrived",
		Check:    []contract.Call{{Tool: "mail.imap_get_latest_emails", Args: json.RawMessage(`{"count":15,"folder":"INBOX"}`)}},
		Notebook: "Newsletters come from noreply addresses; ignore them.",
	}
	if err := files.Save(job); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(files.dir, "mail.yaml"))
	if text := string(data); !strings.Contains(text, "      args:\n        count: 15\n        folder: INBOX") {
		t.Errorf("the check's arguments are not written as a mapping:\n%s", data)
	}
	loaded, err := files.Get("mail")
	if err != nil {
		t.Fatal(err)
	}
	if string(loaded.Check[0].Args) != `{"count":15,"folder":"INBOX"}` || loaded.Notebook != job.Notebook || loaded.Role != "fast" || !loaded.Watches() {
		t.Errorf("loaded = %+v", loaded)
	}
	if (Job{Name: "digest"}).Watches() {
		t.Error("a chore counts as a watch")
	}
	bad := job
	bad.Check = []contract.Call{{Tool: "shell"}}
	if err := files.Save(bad); err == nil || !strings.Contains(err.Error(), "is not an ability.tool name") {
		t.Errorf("err = %v", err)
	}
}

func TestTheShippedJobsLoadAndNameNoTool(t *testing.T) {
	byName := map[string]Job{}
	for name, content := range shippedJobs(t) {
		job, err := parseNamed(name+".yaml", name, []byte(content))
		if err != nil {
			t.Error(err)
			continue
		}
		byName[job.Name] = job
	}
	if digest := byName["daily-digest"]; digest.Notify != NotifyDigest {
		t.Errorf("daily-digest = %+v", digest)
	}
	// A shipped job runs whatever is installed: it asks for what it needs in
	// plain words and takes it from the catalog, naming no ability's tool.
	for name, job := range byName {
		if call := regexp.MustCompile(`\b[a-z][a-z0-9-]*\.[a-z][a-z0-9_]*\b`).FindString(job.Prompt); call != "" {
			t.Errorf("the shipped job %s names the tool %s", name, call)
		}
	}
	if _, ok := byName["retention"]; !ok {
		t.Error("the retention job is not shipped")
	}
}

// Blocks bring jobs of their own (blocks/<name>/jobs), which the
// installer puts in the owner's folder as they are.
func TestEveryBlocksJobsParse(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "blocks", "*", "jobs", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no block jobs found: %v", err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		job, err := parseJob(data)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if job.Name+".yaml" != filepath.Base(file) {
			t.Errorf("%s holds a job named %s", file, job.Name)
		}
		// A watch that only reads: it runs unattended, on whatever it finds.
		if job.Watches() && job.Mode != ModeRead {
			t.Errorf("%s watches in mode %q; a block's watch only reads", file, job.Mode)
		}
	}
}

// The guide's job template, and the job in its block skeleton, are
// what the owner copies into /etc/claw/jobs: each must load as a job
// and show every field a person writes.
func TestTheGuidesJobTemplatesLoad(t *testing.T) {
	templates := filepath.Join("..", "..", "..", "etc", "skills", "claw-guide", "templates")
	data, err := os.ReadFile(filepath.Join(templates, "job.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	job, err := parseJob(data)
	if err != nil {
		t.Fatalf("job.yaml: %v", err)
	}
	if job.Chat == "" || job.Mode != ModeRead || job.Role == "" || job.Notify != NotifyDigest ||
		job.KeepNotebook == nil || job.Until == "" || len(job.Check) == 0 {
		t.Errorf("job.yaml leaves out a field a person writes: %+v", job)
	}
	if !strings.Contains(string(data), "schedule: idle") {
		t.Error("job.yaml does not show an idle schedule")
	}
	blocks, _ := filepath.Glob(filepath.Join(templates, "block", "jobs", "*.yaml"))
	if len(blocks) == 0 {
		t.Fatal("the block skeleton has no job")
	}
	for _, path := range blocks {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseNamed(path, strings.TrimSuffix(filepath.Base(path), ".yaml"), data); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

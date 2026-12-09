package jobs

import (
	"context"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
)

// A job file of the owner's naming a role config.yaml does not have still
// runs, on fast, as one naming none does, and health says so.
func TestAJobNamingAnUnconfiguredRoleRunsOnFastAndIsReported(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	ownerWrites(t, host, "digest", "name: digest\nschedule: \"30 20 * * *\"\nprompt: Summarise the day.\nrole: deep\n")
	ownerWrites(t, host, "brief", "name: brief\nschedule: \"0 7 * * *\"\nprompt: Brief me.\nrole: default\n")
	ownerWrites(t, host, "tidy", "name: tidy\nschedule: \"0 3 * * *\"\nprompt: Tidy up.\n")

	jobs, problems := j.files.List()
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, job := range jobs {
		if err := j.start(context.Background(), job); err != nil {
			t.Fatalf("start %s: %v", job.Name, err)
		}
	}
	roles := map[string]string{}
	for _, task := range host.Tasks() {
		roles[task.Label] = task.Role
	}
	if roles["digest"] != "fast" || roles["brief"] != "default" || roles["tidy"] != "fast" {
		t.Errorf("roles the runs got = %v; want digest and tidy on fast, brief on default", roles)
	}

	health := strings.Join(j.Health(context.Background()), "\n")
	if !strings.Contains(health, `warn  job digest names the role "deep", which config.yaml does not have (it has default, fast, smart); it runs on fast`) {
		t.Errorf("health does not name the job:\n%s", health)
	}
	if strings.Contains(health, "job brief") || strings.Contains(health, "job tidy") || strings.Contains(health, "FAIL") {
		t.Errorf("health reports more than the one job:\n%s", health)
	}
}

// The jobs' settings may name a role config.yaml lacks: a job naming no
// role then runs on the task's own default, and health says so, as it
// does for a job naming one.
func TestAJobsRoleSettingConfigLacksIsReported(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	host.WriteSettings(t, "role: deep\n")
	ownerWrites(t, host, "tidy", "name: tidy\nschedule: \"0 3 * * *\"\nprompt: Tidy up.\n")
	ownerWrites(t, host, "digest", "name: digest\nschedule: \"30 20 * * *\"\nprompt: Summarise the day.\nrole: huge\n")
	jobs, _ := j.files.List()
	for _, job := range jobs {
		if err := j.start(context.Background(), job); err != nil {
			t.Fatalf("start %s: %v", job.Name, err)
		}
	}
	for _, task := range host.Tasks() {
		if task.Role != "" {
			t.Errorf("%s runs on %q, want the task's own default", task.Label, task.Role)
		}
	}
	health := strings.Join(j.Health(context.Background()), "\n")
	for _, want := range []string{`warn  the jobs' settings name the role "deep", which config.yaml does not have`,
		`warn  job digest names the role "huge", which config.yaml does not have (it has default, fast, smart); it runs on the default role`} {
		if !strings.Contains(health, want) {
			t.Errorf("health lacks %q:\n%s", want, health)
		}
	}
}

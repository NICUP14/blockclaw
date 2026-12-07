package jobs

import (
	"context"
	"strings"
	"testing"

	"blockclaw/internal/base/internal/hosttest"
)

// A job file of the owner's naming a role config.yaml does not have still
// runs, on default, and health says so.
func TestAJobNamingAnUnconfiguredRoleRunsOnDefaultAndIsReported(t *testing.T) {
	j, _ := newJobs(t)
	host := j.host.(*hosttest.Host)
	ownerWrites(t, host, "digest", "name: digest\nschedule: \"30 20 * * *\"\nprompt: Summarise the day.\nrole: deep\n")
	ownerWrites(t, host, "brief", "name: brief\nschedule: \"0 7 * * *\"\nprompt: Brief me.\nrole: fast\n")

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
	if roles["digest"] != "" || roles["brief"] != "fast" {
		t.Errorf("roles the runs got = %v; want digest on default, brief on fast", roles)
	}

	health := strings.Join(j.Health(context.Background()), "\n")
	if !strings.Contains(health, `warn  job digest names the role "deep", which config.yaml does not have (it has default, fast, smart); it runs on default`) {
		t.Errorf("health does not name the job:\n%s", health)
	}
	if strings.Contains(health, "job brief") || strings.Contains(health, "FAIL") {
		t.Errorf("health reports more than the one job:\n%s", health)
	}
}

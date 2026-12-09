package jobs

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
	"blockclaw/internal/textutil"
)

// Name is the module's name.
const Name = "jobs"

// Chat is the named chat a job reports in when its file names none.
const Chat = "Jobs"

// Module plugs the jobs module into the kernel.
var Module = contract.Module{Name: Name, Open: open, Commands: []string{Name}, Guide: guide, Prompts: prompts}

// open starts the module: the agent's jobs in its folder, and the owner's
// in its folder in /etc/claw, with the module's settings beside them.
func open(host contract.Host) (contract.Builtin, error) {
	j := &Jobs{host: host, files: jobFiles{dir: host.Dir(), owner: host.EtcDir()}, firstSeen: map[string]time.Time{}, running: map[string]time.Time{},
		config: settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger())}
	return j, nil
}

// Commands implements contract.Commander. "jobs run <name>" is the
// owner's own decision, so it starts the run without asking anyone.
func (j *Jobs) Commands() []contract.Command {
	return []contract.Command{{
		Name: "jobs", Chat: true, Help: "the scheduled jobs and watches; with run <name>, starts one now",
		Run: func(ctx context.Context, request contract.CommandRequest) (string, error) {
			fields := strings.Fields(request.Argument)
			switch {
			case len(fields) == 0:
				if jobs, _ := j.files.List(); len(jobs) > 0 {
					return j.overview() + "\n\n" + runHint(request), nil
				}
				return j.overview(), nil
			case len(fields) == 2 && fields[0] == "run":
				text, _ := j.runNow(ctx, fields[1], request.Command("jobs"), asked{})
				return text, nil
			}
			return "Say " + request.Command("jobs") + " for the list, or " + runHint(request), nil
		},
	}}
}

// runHint closes the answer to the jobs command.
func runHint(request contract.CommandRequest) string {
	return request.Command("jobs run <name>") + " starts a job now."
}

// TaskEnded implements contract.TaskListener: a run of a watch that
// reports the watch is done ends it. A run that reports records the chat
// its result went to, where the job's own reports follow (reportChat).
func (j *Jobs) TaskEnded(_ context.Context, task contract.TaskEnd) string {
	if task.Module != Name {
		return ""
	}
	j.ended(task.Label)
	if task.PostedIn != "" {
		// A result in the run's own chat is in the job's chat: nothing
		// to remember beyond the job itself.
		postedIn := task.PostedIn
		if postedIn == task.Chat {
			postedIn = ""
		}
		if err := j.files.writeState(task.Label, "thread", postedIn); err != nil {
			j.host.Logger().Warn("could not remember where a job reported", "job", task.Label, "error", err)
		}
	}
	if task.Done && j.end(task.Label) {
		return watchEnded
	}
	return ""
}

// Health implements contract.HealthReporter: job files that cannot be read
// are never run, and a job naming a role that is not configured runs on
// default, so the owner should hear about both, and about a settings file
// that is not used.
func (j *Jobs) Health(context.Context) []string {
	jobs, problems := j.files.List()
	scheduled := 0
	for _, job := range jobs {
		if !job.off {
			scheduled++
		}
	}
	lines := []string{fmt.Sprintf("ok    jobs: %d scheduled", scheduled)}
	lines = append(lines, j.config.Health()...)
	for _, problem := range problems {
		lines = append(lines, "FAIL  job file "+problem.Error())
	}
	roles := strings.Join(j.host.Roles(), ", ")
	if role := j.limits().Role; !slices.Contains(j.host.Roles(), role) {
		lines = append(lines, fmt.Sprintf("warn  the jobs' settings name the role %q, which config.yaml does not have (it has %s); "+
			"a job naming no role runs on the default role until it is added or the setting changed", role, roles))
	}
	for _, job := range jobs {
		if job.Role != "" && !slices.Contains(j.host.Roles(), job.Role) {
			lines = append(lines, fmt.Sprintf("warn  job %s names the role %q, which config.yaml does not have (it has %s); "+
				"it runs on %s until the role is added or the job changed", job.Name, job.Role, roles, textutil.Or(j.role(job), "the default role")))
		}
	}
	return lines
}

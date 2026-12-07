// Package system is the system module: the kernel's own state, as a module.
//
// It is a read-only window onto tasks (each one readable whole), the audit log, spend and
// abilities, with two tools that change only the owner's chat: asking
// for a secret and opening a named chat. Reports such as the daily
// digest are ordinary scheduled jobs that read it, so none of them is
// hardcoded: changing one means editing its prompt.
package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// Options configures the module. Core and Audit should be read-only
// handles: this module never changes what it shows.
type Options struct {
	Core  *store.Core
	Audit *store.Audit
	// Layout says where a task's work folder is, or was archived to.
	Layout paths.Layout
	// Abilities lists what is installed and what is not healthy.
	Abilities func() string
	// Budget renders this month's spend.
	Budget func() (string, error)
	// Health runs the same checks as `claw doctor` and returns its report.
	Health func(ctx context.Context) string
	// AskForSecret sends the owner a notice that a secret is needed, with
	// the command that sets it. The request itself is filed in
	// Layout.SecretRequests first.
	AskForSecret func(ctx context.Context, name, why, command string)
	// OpenChat opens or finds the named chat of a name; own is
	// false when the channel cannot open chats and the home chat stands in.
	OpenChat func(ctx context.Context, name string) (own bool, err error)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Settings is the path of its settings file; "" means the defaults.
	Settings string
	Logger   *slog.Logger
}

// System implements contract.Builtin.
type System struct {
	Options
	config *settings.File[Settings]
}

// New returns the module.
func New(opts Options) *System {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &System{Options: opts, config: settings.Open(opts.Settings, Defaults(), opts.Logger)}
}

var errDefaultAboveMost = errors.New("default is more than most")

// Name implements contract.Builtin.
func (s *System) Name() string { return "system" }

// Description implements contract.Builtin.
func (s *System) Description() string {
	return "Read the kernel's own state: tasks, audit log, spend, abilities and health"
}

const windowProperties = `"since_hours":{"type":"number","minimum":0,"description":"How far back to look, in hours; defaults to a day"},` +
	`"limit":{"type":"integer","minimum":1,"description":"The most entries to return; without it, a default number, and never more than a set most"}`

// Tools implements contract.Builtin.
func (s *System) Tools() []contract.Tool {
	object := func(properties string, required ...string) json.RawMessage {
		names, _ := json.Marshal(required)
		return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(names) + `,"additionalProperties":false}`)
	}
	return []contract.Tool{
		{Name: "tasks", Effect: guard.Read, Schema: object(windowProperties),
			Description: "List recent tasks with their chat, status, steps, cost and a one-line outcome."},
		{Name: "task", Effect: guard.Read,
			Description: "Read one task: the owner's request, its result, its conversation (what it wrote, each call with its arguments, each result) and where its work folder is now. " +
				"A long task is read in parts, like a long file: offset and limit count lines.",
			Schema: object(`"task":{"type":"integer","description":"The task's number, such as 41"},`+
				`"offset":{"type":"integer","minimum":1,"description":"The first line to return (1 is the first line)"},`+
				`"limit":{"type":"integer","minimum":1,"description":"How many lines to return"}`, "task")},
		{Name: "audit", Effect: guard.Read,
			Description: "Read the audit log: every tool call with its verdict. Filter by task, by verdict (for example the classifier's blocks) or by tool.",
			Schema: object(windowProperties +
				`,"task":{"type":"integer","description":"Only calls of this task"}` +
				`,"verdict":{"type":"string","enum":["allow","block"],"description":"Only calls with this verdict"}` +
				`,"tool":{"type":"string","description":"A tool name, or a prefix ending in * such as reminders.*"}`)},
		{Name: "spend", Effect: guard.Read, Schema: object(""),
			Description: "Show this month's spend against the budget, by chat, role and ability."},
		{Name: "abilities", Effect: guard.Read, Schema: object(""),
			Description: "List installed abilities with their status, and any box that is degraded or being built."},
		{Name: "health", Effect: guard.Read, Schema: object(""),
			Description: "Run the same health check as `claw doctor`: AppArmor, Incus, instances, the shared folder, secrets and chat channels. " +
				"It runs without root, so the checks only root can make (how secrets are sealed, the services, Incus) say skip: that is not a problem; the owner runs `sudo claw doctor` for them."},
		{Name: "request_secret", Effect: guard.Local,
			Description: "Ask the owner for a secret that is missing: it files a request, and the owner types the value on the host with `sudo claw secret setup`.",
			Schema: object(`"name":{"type":"string","description":"The secret's name: lower-case letters, digits and underscores"},`+
				`"why":{"type":"string","description":"What it is needed for, in one sentence"},`+
				`"target":{"type":"string","description":"Where it may be filled in, such as tool:reminders.add, or tool:<ability.tool> at:<place> for a tool acting at one place, such as at:example.com"},`+
				`"login":{"type":"boolean","description":"true for a user name and a password, used as ${secret:name.user} and ${secret:name.password}"},`+
				`"user":{"type":"string","description":"For a login, the user name when you know it; the owner keeps or changes it"}`, "name", "why", "target")},
		{Name: "open_chat", Effect: guard.Local,
			Description: "Open a named chat, or find it if it exists, and say where it is. " +
				"Posts that name it go there: reminders.add with chat, report with chat.",
			Schema: object(`"name":{"type":"string","description":"The chat's name, such as Reminders"}`, "name")},
	}
}

// arguments holds every argument any tool of this module takes.
type arguments struct {
	SinceHours *float64 `json:"since_hours"`
	Limit      int      `json:"limit"`
	Offset     int      `json:"offset"`
	Task       int64    `json:"task"`
	Verdict    string   `json:"verdict"`
	Tool       string   `json:"tool"`
	Status     string   `json:"status"`
	Name       string   `json:"name"`
	Why        string   `json:"why"`
	Target     string   `json:"target"`
	Login      bool     `json:"login"`
	User       string   `json:"user"`
}

func (a arguments) since(now time.Time, limits Settings) time.Time {
	window := limits.Window
	if a.SinceHours != nil {
		window = time.Duration(*a.SinceHours * float64(time.Hour))
	}
	return now.Add(-window)
}

func (a arguments) limit(limits Settings) int {
	if a.Limit > 0 {
		return min(a.Limit, limits.Most)
	}
	return limits.Default
}

// Call implements contract.Builtin.
func (s *System) Call(ctx context.Context, tool string, raw json.RawMessage) (contract.Result, error) {
	var args arguments
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return contract.ErrorResult("the arguments could not be read: " + err.Error()), nil
		}
	}
	switch tool {
	case "tasks":
		return s.tasks(args)
	case "task":
		return s.task(args)
	case "audit":
		return s.audit(args)
	case "spend":
		report, err := s.Budget()
		if err != nil {
			return contract.Result{}, err
		}
		return contract.TextResult(report), nil
	case "abilities":
		return s.abilities(), nil
	case "health":
		return contract.TextResult(s.Health(ctx)), nil
	case "request_secret":
		return s.requestSecret(ctx, args), nil
	case "open_chat":
		return s.openChat(ctx, args), nil
	}
	return contract.ErrorResult(fmt.Sprintf("system has no tool %q: its tools are tasks, task, audit, spend, abilities, health, request_secret and open_chat", tool)), nil
}

func (s *System) tasks(args arguments) (contract.Result, error) {
	limits := s.limits()
	since := args.since(s.Now(), limits)
	tasks, err := s.Core.TasksSince(since, args.limit(limits))
	if err != nil {
		return contract.Result{}, err
	}
	if len(tasks) == 0 {
		return contract.TextResult("No tasks in that period."), nil
	}
	chats := map[int64]string{}
	var out strings.Builder
	for _, task := range tasks {
		name, known := chats[task.ChatID]
		if !known {
			if chat, err := s.Core.Chat(task.ChatID); err == nil {
				name = chat.Name
			}
			chats[task.ChatID] = name
		}
		kind := task.Kind
		if task.Label != "" {
			kind = task.Module + " " + task.Label // such as "jobs morning-mail"
		}
		fmt.Fprintf(&out, "- #%d [%s] %s in %s, %s, %d steps, $%.2f: %s", task.ID, task.Status, kind, name,
			task.Created.Format("Jan 2 15:04"), task.Steps, task.CostUSD, textutil.OneLine(task.Goal, limits.GoalChars))
		if outcome := textutil.Or(task.Summary, task.Result); outcome != "" {
			out.WriteString(" → " + textutil.OneLine(outcome, limits.OutcomeChars))
		}
		out.WriteString("\n")
	}
	return contract.TextResult(strings.TrimRight(out.String(), "\n")), nil
}

func (s *System) audit(args arguments) (contract.Result, error) {
	limits := s.limits()
	calls, err := s.Audit.Calls(store.CallFilter{
		Since: args.since(s.Now(), limits), TaskID: args.Task, Verdict: args.Verdict, Tool: args.Tool, Limit: args.limit(limits),
	})
	if err != nil {
		return contract.Result{}, err
	}
	if len(calls) == 0 {
		return contract.TextResult("No calls match."), nil
	}
	var out strings.Builder
	for _, call := range calls {
		outcome := "ok"
		switch {
		case call.Verdict == store.VerdictBlock:
			outcome = "BLOCKED by " + call.DecidedBy + ": " + textutil.OneLine(call.Reason, limits.OutcomeChars)
		case !call.OK:
			outcome = "failed: " + textutil.OneLine(call.Error, limits.OutcomeChars)
		}
		fmt.Fprintf(&out, "- %s task %d", call.Time.Format("Jan 2 15:04"), call.TaskID)
		if call.WorkerID != 0 {
			fmt.Fprintf(&out, " (worker %d)", call.WorkerID)
		}
		fmt.Fprintf(&out, " %s (%s) %s\n", call.Tool, call.Effect, outcome)
	}
	return contract.TextResult(strings.TrimRight(out.String(), "\n")), nil
}

func (s *System) abilities() contract.Result {
	return contract.TextResult(s.Abilities())
}

// setupCommand is what the owner runs to set the secrets asked for.
const setupCommand = "sudo claw secret setup"

// requestSecret files a setup request, as Claw's (the file is the
// kernel's user's), and tells the owner. It adds a request and never
// changes one: a request already waiting, a block's or Claw's, stays as
// it is.
func (s *System) requestSecret(ctx context.Context, args arguments) contract.Result {
	if !secrets.ValidName(args.Name) {
		return contract.ErrorResult(fmt.Sprintf("%q is not a secret name: use lower-case letters, digits and underscores", args.Name))
	}
	target, err := secrets.ParseTarget(args.Target)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	request := secrets.Request{Name: args.Name, Kind: secrets.KindSecret, Targets: []secrets.Target{target},
		Description: textutil.Flatten(args.Why), User: textutil.Flatten(args.User)}
	if args.Login {
		request.Kind = secrets.KindLogin
	}
	switch err := secrets.FileRequest(s.Layout.SecretRequests(), request, false); {
	case errors.Is(err, secrets.ErrRequested):
		return contract.TextResult(fmt.Sprintf("A request for %s is already waiting for the owner, who sets it with `%s`.", args.Name, setupCommand))
	case err != nil:
		return contract.ErrorResult("the request could not be filed: " + err.Error())
	}
	s.AskForSecret(ctx, args.Name, args.Why, setupCommand)
	return contract.TextResult(fmt.Sprintf("The owner was asked to set %s on the host with `%s`. It becomes available after they do and the service restarts.", args.Name, setupCommand))
}

func (s *System) openChat(ctx context.Context, args arguments) contract.Result {
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return contract.ErrorResult("open_chat needs the chat's name")
	}
	own, err := s.OpenChat(ctx, name)
	if err != nil {
		return contract.ErrorResult("the chat could not be opened: " + err.Error())
	}
	if !own {
		return contract.TextResult(fmt.Sprintf("The owner's channel cannot open chats, so there is no chat %q. "+
			"Posts that name it go to the home chat instead, headed by its name in bold.", name))
	}
	return contract.TextResult(fmt.Sprintf("The chat %q is open. Posts that name it go there.", name))
}

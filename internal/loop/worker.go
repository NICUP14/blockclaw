package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// workerShare is the part of a task's token limit one worker may use.
const workerShare = 4

// spawn runs a worker on a brief and returns its finding.
//
// A worker is owned by its task: it runs inside the task's context, so
// stopping the task stops it; it spends from the task's token limit; and
// only its brief, state and finding are stored, in the task's record.
func (a *agent) spawn(ctx context.Context, raw json.RawMessage, args spawnArgs) contract.Result {
	if a.worker != nil {
		return contract.ErrorResult("workers cannot spawn workers; do the work yourself and return your finding")
	}
	brief := strings.TrimSpace(args.Brief)
	if brief == "" {
		return contract.ErrorResult("spawn needs a brief: exactly what the worker should find out or produce")
	}
	role, problem := a.state.engine.workerRole(args.Role)
	if problem != "" {
		return contract.ErrorResult(problem)
	}
	// Delegating is itself harmless: whatever the worker then does is
	// judged call by call, under the same limits as its task.
	return a.guarded(ctx, toolSpawn, guard.Read, raw, func(ctx context.Context) (contract.Result, error) {
		return a.state.delegate(ctx, a, brief, role), nil
	})
}

// workerRole is the role a worker runs on: the one asked for, which must be
// configured, or worker_role. The fast role is for helpers, never workers.
func (e *Engine) workerRole(asked string) (role, problem string) {
	cfg := e.Config()
	asked = strings.TrimSpace(asked)
	if asked == "" {
		return cfg.WorkerRole, ""
	}
	if _, known := cfg.Roles[asked]; known && asked != config.RoleFast {
		return asked, ""
	}
	var roles []string
	for name := range cfg.Roles {
		if name != config.RoleFast {
			roles = append(roles, name)
		}
	}
	sort.Strings(roles)
	return "", fmt.Sprintf("there is no worker role %q; use one of %s, or leave role out", asked, strings.Join(roles, ", "))
}

// delegate reuses the finding of a worker that finished the same brief
// before a restart, or runs a new worker.
func (s *taskState) delegate(ctx context.Context, lead *agent, brief, role string) contract.Result {
	e := s.engine
	if finding, ok := s.finishedBefore(brief); ok {
		return contract.TextResult("Worker finding (from before a restart):\n" + finding)
	}

	worker, err := e.Core.CreateWorker(s.task.ID, brief)
	if err != nil {
		return contract.ErrorResult("the worker could not be recorded: " + err.Error())
	}
	index := s.showWorker(brief, store.WorkerWaiting)
	defer s.showWorkerState(index, store.WorkerDone)

	// The pool is shared by all tasks, so a large research job can never
	// take every slot from the others for long.
	select {
	case e.workers <- struct{}{}:
		defer func() { <-e.workers }()
	case <-ctx.Done():
		return contract.ErrorResult("the task was stopped before the worker could start")
	}
	worker.State = store.WorkerRunning
	e.Core.SaveWorker(worker)
	s.showWorkerState(index, store.WorkerRunning)

	finding, tokens, err := s.runWorker(ctx, lead, &worker, role)
	worker.Tokens, worker.Finished = tokens, e.Now()
	if err != nil {
		if ctx.Err() != nil {
			// Stopped or shut down: the worker stays unfinished and is
			// rerun from its brief if the task resumes.
			return contract.ErrorResult("the task was stopped while the worker was running")
		}
		worker.State, worker.Finding = store.WorkerFailed, err.Error()
		e.Core.SaveWorker(worker)
		return contract.ErrorResult("The worker failed: " + e.Redact(err.Error()))
	}
	worker.State, worker.Finding = store.WorkerDone, finding
	if err := e.Core.SaveWorker(worker); err != nil {
		e.Logger.Error("could not save a worker's finding", "task", s.task.ID, "error", err)
	}
	return contract.TextResult("Worker finding:\n" + finding)
}

// finishedBefore looks for a worker of this task that completed the same
// brief before the current run began. Each such finding is used once.
func (s *taskState) finishedBefore(brief string) (string, bool) {
	workers, err := s.engine.Core.Workers(s.task.ID)
	if err != nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reused == nil {
		s.reused = map[int64]bool{}
	}
	for _, worker := range workers {
		if worker.State == store.WorkerDone && worker.Brief == brief && !s.reused[worker.ID] && worker.ID <= s.lastWorkerAtStart {
			s.reused[worker.ID] = true
			return worker.Finding, true
		}
	}
	return "", false
}

// showWorker adds a worker to the task's entry in /status.
func (s *taskState) showWorker(brief, state string) int {
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	s.active.view.Workers = append(s.active.view.Workers, WorkerView{Brief: textutil.FirstLine(brief, 80), State: state})
	return len(s.active.view.Workers) - 1
}

func (s *taskState) showWorkerState(index int, state string) {
	e := s.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if index < len(s.active.view.Workers) {
		s.active.view.Workers[index].State = state
	}
}

// runWorker runs the agent loop for one worker in its own small context.
func (s *taskState) runWorker(ctx context.Context, lead *agent, record *store.Worker, role string) (finding string, tokens int64, err error) {
	e := s.engine
	limits := e.Config().Limits

	worker := &agent{
		state:  s,
		worker: record,
		role:   role,
		origin: guard.Origin{
			TaskID: s.task.ID, WorkerID: record.ID, ChatID: s.task.ChatID, Chat: s.chat.Name, Module: s.task.Module, Label: s.task.Label,
			// The worker's actions are judged against what the owner
			// asked of the task, never against the lead's brief.
			Intent: lead.origin.Intent, Answers: lead.origin.Answers, Approvals: lead.origin.Approvals,
			ReadOnly: lead.origin.ReadOnly,
		},
		limit: max(int64(limits.TaskTokens)/workerShare, 1),
	}
	// A worker starts with the tools as they are now, a box created
	// since its task began included, and without the modules' skills: the
	// modules' work is the lead's.
	prefix, err := e.Builder.Prefix(true)
	if err != nil {
		return "", 0, err
	}
	worker.own = &prefix
	worker.messages = []provider.Message{e.Builder.Open(ctxbuild.Opening{
		Worker: true, TaskID: s.task.ID, Goal: record.Brief,
		InDir: e.Layout.TaskIn(s.task.ID), OutDir: e.Layout.TaskOut(s.task.ID),
	})}

	// The worker works within its task's time limit: what the task has left
	// when the worker starts is all the worker gets.
	left := limits.TaskTime.Std() - (e.Now().Sub(s.started) - lead.waited)
	outer := ctx
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	timeUp := fmt.Errorf("the task's time limit of %s was reached", limits.TaskTime)

	for step := 1; ; step++ {
		if err := outer.Err(); err != nil {
			return "", worker.tokens, err
		}
		switch {
		case ctx.Err() != nil:
			return "", worker.tokens, timeUp
		case step > limits.TaskSteps:
			return "", worker.tokens, fmt.Errorf("the worker reached the step limit of %d", limits.TaskSteps)
		case worker.tokens >= worker.limit:
			return "", worker.tokens, fmt.Errorf("the worker used its share of the task's tokens (%d)", worker.limit)
		case s.spent.Load() >= int64(limits.TaskTokens):
			return "", worker.tokens, fmt.Errorf("the task's token limit of %d was reached", limits.TaskTokens)
		}

		response, err := worker.ask(ctx, store.PurposeWorker)
		if err != nil {
			if outer.Err() == nil && ctx.Err() != nil {
				err = timeUp
			}
			return "", worker.tokens, err
		}
		if response.Stop == provider.StopRefusal {
			return "", worker.tokens, fmt.Errorf("the model declined to continue (%s)", textutil.Or(response.Refusal, "no reason given"))
		}

		calls := response.Message().ToolUses()
		switch {
		case response.Stop == provider.StopMaxTokens:
			// Cut off at the output limit: nothing in it runs (see cutOff).
			worker.cutOffs++
			if most := e.settings().Tasks.CutOffs; worker.cutOffs > most {
				return "", worker.tokens, fmt.Errorf("the worker's answers reached the output limit %d times in a row", most)
			}
			answer, turn := cutOffTurn(response)
			worker.messages = append(worker.messages, answer, turn)
			continue
		case len(calls) == 0:
			return textutil.Or(response.Text(), "(the worker returned nothing)"), worker.tokens, nil
		}
		worker.cutOffs = 0
		worker.messages = append(worker.messages, response.Message())
		results := worker.runTools(ctx, calls, response.Text())
		worker.messages = append(worker.messages, provider.Message{Role: provider.RoleUser, Blocks: append(results, worker.catalogNotes()...)})
		if err := worker.compactIfNeeded(ctx); err != nil {
			if outer.Err() == nil && ctx.Err() != nil {
				err = timeUp
			}
			return "", worker.tokens, err
		}
	}
}

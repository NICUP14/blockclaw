package memory

// What memory does when the kernel tells it something happened. Each event
// only notes the work; the module's own thread (Run) does it, one piece at
// a time, so a task, a message or the kernel never waits for the model.
//
//   - A task ended (contract.TaskListener): the topics it saved into are
//     organised. Memory knows which, because remember, its one writer,
//     noted the task with each write. The same question learns from what the
//     owner wrote in the task, when they wrote again after their request
//     (owner.go). A task that saved nothing and taught nothing costs nothing.
//   - Claw is idle (contract.IdleListener): whatever still waits to be
//     organised is, and at most once every organise.tidy_every the topics
//     are tidied (organise.go, archive.go).
//   - A task's turns are about to be compacted (contract.
//     CompactionListener): what is worth keeping in them is saved (keep.go).
//   - The owner reacted to a task (contract.FeedbackListener): a lasting
//     preference it shows is saved as the owner's (keep.go).
//
// The chores wait in a file in the module's folder, and so do the topics
// waiting to be organised, so work cut off by a restart is done at the
// next start or event (chores.go).

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"blockclaw/internal/contract"
)

const (
	// The files in the module's private folder.
	unfiledFile  = "organise-pending"
	lastTidyFile = "last-tidy"
)

// TaskEnded implements contract.TaskListener: a task that saved into
// memory has those topics organised, and one in which the owner wrote is
// learned from, in the module's thread.
func (m *Memory) TaskEnded(_ context.Context, task contract.TaskEnd) string {
	m.mu.Lock()
	wrote := false
	for _, w := range m.unfiled {
		wrote = wrote || w.task == task.ID || w.task == 0
	}
	m.mu.Unlock()
	if wrote || len(task.Messages) > 0 {
		m.queue(chore{AfterTask: task.ID, Ended: &task})
	}
	return ""
}

// Idle implements contract.IdleListener.
func (m *Memory) Idle(context.Context) { m.queue(chore{Idle: true}) }

// BeforeCompaction implements contract.CompactionListener.
// It keeps the newest of the turns that fit the input guard
// (Host.InputBytes), each whole: one too big for what is left is skipped,
// and older ones still go in.
func (m *Memory) BeforeCompaction(_ context.Context, turns contract.Compaction) {
	limits := m.limits().Keep
	most := m.host.InputBytes()
	var kept []string
	size := 0 // of the kept turns joined, as keep shows them
	for i := len(turns.Turns) - 1; i >= 0; i-- {
		needed := len(turns.Turns[i])
		if len(kept) > 0 {
			needed += len(turnsSeparator)
		}
		if size+needed <= most {
			kept = append(kept, turns.Turns[i])
			size += needed
		}
	}
	slices.Reverse(kept)
	turns.Turns = kept
	if size >= limits.LeastChars {
		m.queue(chore{Compaction: &turns})
	}
}

// Feedback implements contract.FeedbackListener. It answers nothing: what
// it learns, it saves later.
func (m *Memory) Feedback(_ context.Context, feedback contract.Feedback) string {
	m.queue(chore{Feedback: &feedback})
	return ""
}

// queue adds a chore to the file of waiting work (chores.go) and wakes the
// module's thread. Without a kernel there is no thread, and nothing to do
// it with.
func (m *Memory) queue(c chore) {
	if m.host == nil {
		return
	}
	m.mu.Lock()
	err := m.addChore(c)
	if err == nil {
		// Under mu, so that a thread that reads the file has seen it.
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	m.mu.Unlock()
	if err != nil {
		m.host.Logger().Error("memory could not note work to do; it is lost", "error", err)
		m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory could not note work to do, which is lost",
			Evidence: err.Error(), TaskID: c.AfterTask})
	}
}

// Run implements contract.Runner: the module's thread does the chores the
// events leave, until ctx ends. It has no clock of its own.
func (m *Memory) Run(ctx context.Context) error {
	if m.host == nil {
		return nil
	}
	for {
		m.work(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-m.wake:
		}
	}
}

// work does the chores waiting, oldest first, each marked done once it is
// done. When the model does not answer, the chore stays first in line and
// the thread waits for the next event to try again.
func (m *Memory) work(ctx context.Context) {
	logger := m.host.Logger()
	for ctx.Err() == nil {
		m.mu.Lock()
		// The file read now holds whatever an earlier wake was for.
		select {
		case <-m.wake:
		default:
		}
		next, found, err := m.nextChore()
		m.mu.Unlock()
		if err != nil {
			logger.Warn("could not read memory's waiting work", "error", err)
			m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory could not read its waiting work", Evidence: err.Error()})
			return
		}
		if !found {
			return
		}
		if next.broken != nil {
			logger.Warn("a chore of memory could not be read; it is skipped", "error", next.broken)
			m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory skipped a chore it could not read",
				Evidence: next.broken.Error()})
		} else if err := m.do(ctx, next.chore); unanswered(ctx, err) {
			if ctx.Err() == nil {
				logger.Info("memory's model did not answer; its work waits for the next event", "error", err)
			}
			return
		}
		m.mu.Lock()
		err = m.markDone(next)
		m.mu.Unlock()
		if err != nil {
			logger.Warn("could not mark memory's work done", "error", err)
			m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory could not mark its work done", Evidence: err.Error()})
			return
		}
	}
}

// do does one chore. Its error says why it is not done; any failure it
// does not return is reported where it happened.
func (m *Memory) do(ctx context.Context, c chore) error {
	switch {
	case c.Compaction != nil:
		return m.keep(ctx, *c.Compaction)
	case c.Feedback != nil:
		return m.learn(ctx, *c.Feedback)
	case c.Idle:
		if err := m.organiseWaiting(ctx, 0, true, nil); unanswered(ctx, err) {
			return err
		}
		return m.tidyIfDue(ctx)
	}
	var owner *ownerInput
	var activity []seen
	if c.Ended != nil {
		owner, activity = m.ownerToLearn(*c.Ended)
	}
	err := m.organiseWaiting(ctx, c.AfterTask, false, owner)
	// The owner's messages count as seen once a pass has read them; one
	// the model did not answer reads them again.
	if activity != nil && !unanswered(ctx, err) {
		m.writeActivity(activity)
	}
	return err
}

// organiseWaiting organises the topics waiting: those the task saved into
// and those saved into outside any task, or, when all is set, every one.
// With owner, the same question learns from what the owner wrote; it is
// shown the owner's own topics, so it does not learn what they hold.
// They stay in the list, on disk too, until the pass is done, so a pass
// cut off by a restart is done later; one saved into again meanwhile stays
// for the next pass.
func (m *Memory) organiseWaiting(ctx context.Context, task int64, all bool, owner *ownerInput) error {
	m.organising.Lock()
	defer m.organising.Unlock()
	m.mu.Lock()
	taken := map[string]uint64{}
	var names []string
	for name, w := range m.unfiled {
		if all || w.task == task || w.task == 0 {
			names = append(names, name)
			taken[name] = w.write
		}
	}
	m.mu.Unlock()
	if len(names) == 0 && owner == nil {
		return nil
	}
	if owner != nil {
		for _, name := range []string{ProfileTopic, PreferencesTopic} {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	questions := m.limits().Organise.AfterTask
	if all {
		questions = m.limits().Organise.Tidy
	}

	done, err := m.organise(ctx, names, false, questions, owner)
	// What was not saved into meanwhile is done with, or, after a failure,
	// waits for the next event whichever task saved it.
	m.mu.Lock()
	for name, write := range taken {
		if w, still := m.unfiled[name]; still && w.write == write {
			if err != nil {
				m.unfiled[name] = waiting{task: 0, write: write}
			} else {
				delete(m.unfiled, name)
			}
		}
	}
	m.saveUnfiled()
	m.mu.Unlock()
	logger := m.host.Logger()
	switch {
	case ctx.Err() != nil: // shutting down: the next start takes them
	case err != nil:
		logger.Warn("memory could not be organised", "error", err)
		m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory could not be organised",
			Evidence: err.Error(), TaskID: task})
	default:
		// What was not shown waits for the next pass. What was shown in
		// part waits too, unless this pass moved nothing at all: then
		// asking again would only repeat it.
		m.noteUnfiled(0, done.unasked...)
		if len(done.written) > 0 {
			m.noteUnfiled(0, done.partial...)
		}
		logger.Info("memory organised", "summary", done.summary())
		m.saveLearned(done.learned, owner.words())
	}
	return err
}

// tidyIfDue tidies every topic when the last tidy was organise.tidy_every
// ago or more. A tidy that fails is tried again when Claw is next idle.
func (m *Memory) tidyIfDue(ctx context.Context) error {
	path := filepath.Join(m.host.Dir(), lastTidyFile)
	now := m.host.Now()
	if data, err := os.ReadFile(path); err == nil {
		if last, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data))); err == nil && now.Sub(last) < m.limits().Organise.TidyEvery {
			return nil
		}
	}
	m.organising.Lock()
	done, err := m.organise(ctx, nil, true, m.limits().Organise.Tidy, nil)
	m.organising.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			m.host.Problem(contract.Problem{Kind: "tool-failure", Where: Name, Summary: "memory could not be tidied", Evidence: err.Error()})
		}
		return err
	}
	if err := os.WriteFile(path, []byte(now.Format(time.RFC3339)), 0o600); err != nil {
		m.host.Logger().Warn("could not record the tidy", "error", err)
	}
	m.host.Logger().Info("memory tidied", "summary", done.summary())
	return nil
}

// noteUnfiled records that topics were saved into, by a task (0 for none),
// so they are organised when it ends.
func (m *Memory) noteUnfiled(task int64, names ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.markUnfiled(task, names...)
}

// markUnfiled is noteUnfiled for a caller that holds mu.
func (m *Memory) markUnfiled(task int64, names ...string) {
	if len(names) == 0 {
		return
	}
	for _, name := range names {
		m.writes++
		m.unfiled[name] = waiting{task: task, write: m.writes}
	}
	m.saveUnfiled()
}

// waiting is a topic saved into since it was last organised: by which
// task (0: none), and which save it was, counted from start.
type waiting struct {
	task  int64
	write uint64
}

// saveUnfiled keeps the topics waiting to be organised in the module's
// private folder, one "topic task" per line, so that a restart forgets
// none. The caller holds mu.
func (m *Memory) saveUnfiled() {
	if m.host == nil {
		return
	}
	names := slices.Sorted(maps.Keys(m.unfiled))
	var lines []string
	for _, name := range names {
		lines = append(lines, name+" "+strconv.FormatInt(m.unfiled[name].task, 10))
	}
	path := filepath.Join(m.host.Dir(), unfiledFile)
	temporary := path + ".tmp"
	err := os.WriteFile(temporary, []byte(strings.Join(lines, "\n")), 0o600)
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		m.host.Logger().Warn("could not keep the topics waiting to be organised", "error", err)
	}
}

// loadUnfiled reads the topics that waited when Claw last stopped. They
// are organised at the next event, whichever task saved them.
func (m *Memory) loadUnfiled() {
	data, _ := os.ReadFile(filepath.Join(m.host.Dir(), unfiledFile))
	m.mu.Lock()
	defer m.mu.Unlock()
	for line := range strings.SplitSeq(string(data), "\n") {
		if name, _, _ := strings.Cut(strings.TrimSpace(line), " "); validTopicName(name) {
			m.unfiled[name] = waiting{}
		}
	}
	m.saveUnfiled()
}

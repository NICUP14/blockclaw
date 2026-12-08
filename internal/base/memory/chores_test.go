package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
)

// choresOnDisk returns the file of waiting work as it stands.
func (f *fixture) choresOnDisk() string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.host.Dir(), choresFile))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(data)
}

// The work the events leave waits in a file: when Claw stops while one
// piece is being done, a restart does that piece again and the rest after
// it, in the order they came.
func TestWaitingWorkSurvivesARestartAndIsDoneInOrder(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	var mu sync.Mutex
	var order []string
	p.learn = func(in learnInput) learnedEntry {
		mu.Lock()
		order = append(order, in.Feedback.Note)
		mu.Unlock()
		return learnedEntry{}
	}
	p.keep = func(keepInput) keepAnswer {
		mu.Lock()
		order = append(order, "turns")
		mu.Unlock()
		return keepAnswer{}
	}
	task := contract.TaskInfo{ID: 3, Goal: "summarise the offer"}
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "first"})
	f.BeforeCompaction(context.Background(), contract.Compaction{TaskID: 3, Turns: []string{strings.Repeat("assistant: I read the offer.\n", 30)}})
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "second"})
	if got := strings.Count(f.choresOnDisk(), waitingMark); got != 3 {
		t.Fatalf("%d chores wait on disk, want 3:\n%s", got, f.choresOnDisk())
	}
	if info, err := os.Stat(filepath.Join(f.host.Dir(), choresFile)); err != nil || info.Mode().Perm() != choresPerm {
		t.Errorf("the file of waiting work: %v, %v; want mode %v", info, err, os.FileMode(choresPerm))
	}

	// Claw stops while the model reads the first.
	ctx, stop := context.WithCancel(context.Background())
	p.during = func() {
		stop()
		p.err = context.Canceled
	}
	f.work(ctx)
	if len(order) != 0 || strings.Count(f.choresOnDisk(), waitingMark) != 3 {
		t.Fatalf("a stop mid-chore marked work done: done %v, file\n%s", order, f.choresOnDisk())
	}

	f.reopen()
	p.during, p.err = nil, nil
	f.work(context.Background())
	if strings.Join(order, ",") != "first,turns,second" {
		t.Errorf("after the restart the work was done in the order %v", order)
	}
	// The interrupted feedback was kept once: the second is shown it alone.
	if last := p.heard[len(p.heard)-1]; len(last.Earlier) != 1 || last.Earlier[0].Note != "first" {
		t.Errorf("the second feedback was shown %+v as earlier, want the first once", last.Earlier)
	}
	if got := f.choresOnDisk(); got != "" {
		t.Errorf("work that is all done still fills the file:\n%s", got)
	}
}

// Nothing is dropped however much work waits.
func TestNoWorkIsDroppedHoweverMuchWaits(t *testing.T) {
	p := &planner{learn: func(learnInput) learnedEntry { return learnedEntry{} }}
	f, _ := newOrganising(t, p)
	const many = 100
	for i := range many {
		f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackDisliked, Task: contract.TaskInfo{ID: int64(i + 1)}})
	}
	f.work(context.Background())
	if len(p.heard) != many {
		t.Errorf("the model heard %d of %d pieces of feedback", len(p.heard), many)
	}
}

// Work the model did not answer, because it could not be reached, stays
// first in line, and is done when the next event finds the model back.
func TestWorkTheModelDidNotAnswerWaitsForTheNextEvent(t *testing.T) {
	p := &planner{learn: func(learnInput) learnedEntry { return learnedEntry{} }}
	f, _ := newOrganising(t, p)
	task := contract.TaskInfo{ID: 3, Goal: "summarise the offer"}
	p.err = &provider.Error{Kind: provider.ErrTransient, Message: "the gateway could not be reached"}
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "first"})
	f.work(context.Background())
	if got := strings.Count(f.choresOnDisk(), waitingMark); got != 1 {
		t.Fatalf("unanswered work was not kept waiting:\n%s", f.choresOnDisk())
	}

	p.err = nil
	f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: "second"})
	f.work(context.Background())
	if len(p.heard) != 2 || p.heard[0].Feedback.Note != "first" || p.heard[1].Feedback.Note != "second" {
		t.Errorf("the model heard %+v, want first then second", p.heard)
	}
}

// Done work is cleared by the module itself: the file is rewritten without
// it once it takes more room than what waits, and emptied once nothing
// waits.
func TestDoneWorkIsClearedFromItsFile(t *testing.T) {
	p := &planner{}
	f, _ := newOrganising(t, p)
	var seen []string
	p.learn = func(in learnInput) learnedEntry {
		seen = append(seen, f.choresOnDisk())
		return learnedEntry{}
	}
	task := contract.TaskInfo{ID: 3}
	for i := range 4 {
		f.Feedback(context.Background(), contract.Feedback{Kind: contract.FeedbackNote, Task: task, Note: fmt.Sprintf("note %d", i+1)})
	}
	f.work(context.Background())
	if len(seen) != 4 {
		t.Fatalf("the model heard %d pieces of feedback, want 4", len(seen))
	}
	for i, want := range []struct{ lines, done int }{{4, 0}, {4, 1}, {4, 2}, {1, 0}} {
		if lines, done := strings.Count(seen[i], "\n"), strings.Count(seen[i], "[x] "); lines != want.lines || done != want.done {
			t.Errorf("while doing chore %d the file held %d lines, %d done; want %d and %d:\n%s", i+1, lines, done, want.lines, want.done, seen[i])
		}
	}
	if got := f.choresOnDisk(); got != "" {
		t.Errorf("work that is all done still fills the file:\n%s", got)
	}
}

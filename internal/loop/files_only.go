// A message that carries files and none of the owner's words says nothing
// of what they want: a file may have been sent by mistake, and a file is
// never the owner's intent. Claw asks what to do with it before any
// model works on it; the answer is the task's goal, with the files.

package loop

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"blockclaw/internal/chat"
	"blockclaw/internal/store"
)

// filesOnlyKey marks a task that holds files and no words of the owner's,
// until the owner says what to do with them.
func filesOnlyKey(taskID int64) string { return fmt.Sprintf("task:%d:files-only", taskID) }

// filesOnly reports whether a submission is files the owner sent without
// a word: not passed on, not a module's work.
func (s Submission) filesOnly() bool {
	return strings.TrimSpace(s.Text) == "" && len(s.Files) > 0 && !s.Untrusted && s.Module == "" && len(s.PassedOn) == 0
}

// askAboutFiles asks the owner what to do with the files of a task that
// came without words, and makes their answer the task's goal. It returns
// the task's ending when the owner did not answer; nil goes on with the
// task.
func (a *agent) askAboutFiles(ctx context.Context) (*ending, error) {
	e, state := a.state.engine, a.state
	if a.worker != nil {
		return nil, nil
	}
	if marked, err := e.Core.Get(filesOnlyKey(state.task.ID)); err != nil || marked == "" {
		return nil, err
	}
	files, _ := listFiles(e.Layout.TaskIn(state.task.ID))
	names := make([]string, len(files))
	for i, file := range files {
		names[i] = filepath.Base(file)
	}
	it := "it"
	if len(names) > 1 {
		it = "them"
	}
	text := fmt.Sprintf("You sent %s. What should I do with %s?", joinNames(names), it)
	ans, err := a.ownerAnswers(ctx, question{post: chat.Post{Kind: chat.KindNeedsYou, Text: text}, wait: maxAnswerWait})
	if err != nil {
		return nil, err
	}
	if err := e.Core.Set(filesOnlyKey(state.task.ID), ""); err != nil {
		return nil, err
	}
	if ans.verdict == noAnswer {
		return &ending{Status: store.TaskDone, Kind: chat.KindResult,
			Text: fmt.Sprintf("You did not say what to do with %s, so I did nothing with %s.", joinNames(names), it)}, nil
	}

	goal := strings.TrimSpace(ans.reply.text)
	if ans.verdict == answerPassedOn {
		goal = passedOn(goal)
	}
	state.mu.Lock()
	state.task.Goal = goal
	state.mu.Unlock()
	if err := e.Core.SetGoal(state.task.ID, goal); err != nil {
		return nil, err
	}
	e.updateView(state.active, func(view *TaskView) { view.Goal = goal })
	// The context holds only its opening yet: it opens again, with the
	// answer as the goal and the files attached.
	opening := a.opening()
	a.messages = a.messages[:0]
	a.messages = append(a.messages, e.Builder.Open(opening))
	return nil, a.replaceStored()
}

// joinNames lists names as a sentence does: "a", "a and b", "a, b and c".
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return "files"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

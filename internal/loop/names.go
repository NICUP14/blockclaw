package loop

import (
	"fmt"
	"strings"

	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// How the owner knows a task: by the first words of what was asked,
// quoted, and its number, "'Check the invoices' (#41)". The number is the
// one the task's "On it" status shows. Every task is named the same way,
// whoever started it.

// nameChars bounds the request in a task's name: its first words, enough
// to recognise it, as /status has always shown them.
const nameChars = 100

// TaskName is how the owner knows a task, for owner-facing text.
func (e *Engine) TaskName(task store.Task) string {
	return fmt.Sprintf("'%s' (#%d)", e.request(task), task.ID)
}

// TaskNameOf is TaskName for a task known by its number; a task that
// cannot be read is named by its number alone.
func (e *Engine) TaskNameOf(taskID int64) string {
	task, err := e.Core.Task(taskID)
	if err != nil {
		return fmt.Sprintf("#%d", taskID)
	}
	return e.TaskName(task)
}

// request is the first words of what a task was asked: the owner's own
// words it was started with, else what it is a run of (its label), else
// its first line of intent, else its goal, without the heading that marks
// content passed on. Never the context lines that came with the owner's
// words.
func (e *Engine) request(task store.Task) string {
	text, _ := e.Core.Get(wordsKey(task.ID))
	if strings.TrimSpace(text) == "" {
		text = task.Label
	}
	if intent, err := e.Core.Intent(task.ID); strings.TrimSpace(text) == "" && err == nil && len(intent) > 0 {
		text = intent[0]
	}
	if strings.TrimSpace(text) == "" {
		text = strings.TrimPrefix(strings.TrimSpace(task.Goal), passedOnHeading)
		text = strings.TrimPrefix(strings.TrimSpace(text), "> ")
	}
	return textutil.Or(textutil.FirstLine(text, nameChars), "the files you sent")
}

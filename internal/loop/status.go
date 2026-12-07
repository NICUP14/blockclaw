package loop

import (
	"fmt"
	"strings"
	"time"

	"blockclaw/internal/store"
)

// StatusText renders the running and queued tasks with their workers: the
// engine's part of the answer to /status and `claw status`. Each task
// is named as the owner knows it (TaskName).
func (e *Engine) StatusText() string {
	views := e.Snapshot()
	if len(views) == 0 {
		return "Nothing is running."
	}
	var text strings.Builder
	for _, view := range views {
		name := e.TaskNameOf(view.ID)
		switch view.Status {
		case store.TaskQueued:
			fmt.Fprintf(&text, "- %s queued\n", name)
			continue
		case store.TaskWaiting:
			fmt.Fprintf(&text, "- %s waiting for you in %s\n", name, view.Chat)
		default:
			fmt.Fprintf(&text, "- %s in %s, step %d, %s, $%.2f\n", name, view.Chat, view.Step,
				e.Now().Sub(view.Started).Round(time.Second), view.CostUSD)
		}
		for _, worker := range view.Workers {
			if worker.State != store.WorkerDone {
				fmt.Fprintf(&text, "    worker (%s): %s\n", worker.State, worker.Brief)
			}
		}
	}
	return strings.TrimSpace(text.String())
}

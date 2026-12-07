package kernel

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"blockclaw/internal/contract"
)

// A module with work of its own (contract.Runner) gets a thread while it
// is in use. The kernel keeps it alive: a Run that fails or panics is
// filed as a problem and started again after a pause that doubles each
// time, up to a limit; one that returns nil has nothing more to do. When
// the abilities change so that a module is no longer in use (an MCP
// server of the same name replaced it), its thread is stopped at once, and
// started again as soon as it is back.

// firstPause and longestPause bound the wait before a failed Run is
// started again. Tests shorten them.
var (
	firstPause   = 5 * time.Second
	longestPause = 10 * time.Minute
)

// runners are the modules' threads that are running, by module.
type runners struct {
	mu sync.Mutex
	// ctx is the kernel's run; nil until it starts.
	ctx     context.Context
	running map[string]context.CancelFunc
	threads sync.WaitGroup
}

// startRunners starts the thread of every module in use that has one.
func (k *Kernel) startRunners(ctx context.Context) {
	k.runners.mu.Lock()
	k.runners.ctx, k.runners.running = ctx, map[string]context.CancelFunc{}
	k.runners.mu.Unlock()
	k.syncRunners()
}

// syncRunners starts the threads of modules in use that have none running,
// and stops those of modules no longer in use.
func (k *Kernel) syncRunners() {
	k.runners.mu.Lock()
	defer k.runners.mu.Unlock()
	if k.runners.ctx == nil || k.runners.ctx.Err() != nil {
		return
	}
	for _, m := range k.modules {
		runner, ok := m.builtin.(contract.Runner)
		if !ok {
			continue
		}
		cancel, running := k.runners.running[m.name]
		switch inUse := k.abilities.InUse(m.name); {
		case inUse && !running:
			ctx, cancel := context.WithCancel(k.runners.ctx)
			k.runners.running[m.name] = cancel
			k.runners.threads.Add(1)
			go func() {
				defer k.runners.threads.Done()
				k.supervise(ctx, m, runner)
			}()
		case !inUse && running:
			m.host.logger.Info("the module is no longer in use; its thread is stopped")
			cancel()
			delete(k.runners.running, m.name)
		}
	}
}

// supervise runs one module's Run until ctx ends.
func (k *Kernel) supervise(ctx context.Context, m *module, runner contract.Runner) {
	pause := firstPause
	for ctx.Err() == nil {
		started := time.Now()
		err := run(ctx, runner)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			m.host.logger.Info("the module's thread has finished")
			return
		}
		// A Run that worked for a long while before failing starts again
		// from the shortest pause.
		if time.Since(started) > longestPause {
			pause = firstPause
		}
		m.host.logger.Error("the module's thread failed; it is started again", "error", err, "after", pause)
		k.fileIssue(contract.Problem{Kind: "tool-failure", Where: "module " + m.name,
			Summary: "the " + m.name + " module's background work failed", Evidence: err.Error()})
		sleep(ctx, pause)
		pause = min(2*pause, longestPause)
	}
}

// run runs Run, returning a panic as an error.
func run(ctx context.Context, runner contract.Runner) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v\n%s", recovered, debug.Stack())
		}
	}()
	return runner.Run(ctx)
}

// sleep waits for d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

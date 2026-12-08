package kernel

import (
	"context"
	"sync"
	"time"

	"blockclaw/internal/store"
)

// Claw is idle when no task has run or been queued (one waiting for the
// owner's answer does not count) and the owner has sent nothing for
// as long as the providers keep a cached prompt (cacheLifetime): by then
// the next task reads its context afresh anyway. The modules then hear it once (contract.IdleListener), and
// again only after the next activity has died down.
// What is done then, and how often, each module decides.

// idleCheckEvery is how often the kernel looks whether it has gone idle.
// Tests shorten it.
var idleCheckEvery = time.Minute

// quiet is when Claw was last active, and whether the modules have
// heard of the idle spell since.
type quiet struct {
	mu    sync.Mutex
	last  time.Time
	heard bool
}

// stir records activity: a message from the owner, or a task.
func (k *Kernel) stir() {
	k.quiet.mu.Lock()
	k.quiet.last, k.quiet.heard = k.clock(), false
	k.quiet.mu.Unlock()
}

// watchIdle tells the modules when Claw has gone idle, until ctx ends.
// Starting counts as activity.
func (k *Kernel) watchIdle(ctx context.Context) {
	k.stir()
	ticker := time.NewTicker(idleCheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if k.wentIdle() {
				k.idle(ctx)
			}
		}
	}
}

// wentIdle reports whether an idle spell has just begun. A task running or
// queued is activity; one waiting for the owner's answer is not, since the
// owner may be away for hours.
func (k *Kernel) wentIdle() bool {
	for _, view := range k.engine.Snapshot() {
		if view.Status != store.TaskWaiting {
			k.stir()
			return false
		}
	}
	k.quiet.mu.Lock()
	defer k.quiet.mu.Unlock()
	if k.quiet.heard || k.clock().Sub(k.quiet.last) < k.cacheLifetime() {
		return false
	}
	k.quiet.heard = true
	return true
}

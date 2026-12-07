// Keeping the channels running: a channel whose Run returns is started
// again, after a pause that grows while it keeps failing, and the kernel is
// told once when it does not recover by itself.

package chat

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// restartMin is the first pause before a stopped channel is started
	// again; it doubles with every failure in a row, up to restartMax.
	restartMin = 2 * time.Second
	restartMax = 15 * time.Minute
	// restartReset is how long a channel must run for its failures to be
	// forgotten.
	restartReset = 10 * time.Minute
	// reportAfter is how many failures in a row make a channel a problem
	// worth an issue.
	reportAfter = 3
)

// channelState is what the hub knows about one channel's Run.
type channelState struct {
	running  bool
	started  time.Time // when Run was last started
	failures int       // failures in a row
	since    time.Time // when the first of them happened
	lastErr  string
}

// ChannelHealth is the state of one chat channel, for the health report.
type ChannelHealth struct {
	// Running is set while the channel's Run is running.
	Running bool
	// Failures counts the times in a row it stopped, Since is when the
	// first of them happened and Error what the last one said. They are
	// zero once it has run long enough for them to be forgotten.
	Failures int
	Since    time.Time
	Error    string
}

// Healthy reports whether the channel runs without failing.
func (c ChannelHealth) Healthy() bool { return c.Running && c.Failures == 0 }

// String says how the channel is, in one line.
func (c ChannelHealth) String() string {
	switch {
	case c.Healthy():
		return "running"
	case c.Running:
		return fmt.Sprintf("running again after failing %d time(s) since %s: %s", c.Failures, c.Since.Format("Jan 2 15:04"), c.Error)
	case c.Failures > 0:
		return fmt.Sprintf("stopped, failing %d time(s) since %s: %s; restarting by itself", c.Failures, c.Since.Format("Jan 2 15:04"), c.Error)
	}
	return "not started"
}

// ChannelHealth returns the state of the channel with the given name, and
// false when the hub has no such channel.
func (h *Hub) ChannelHealth(name string) (ChannelHealth, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state, ok := h.states[name]
	if !ok {
		return ChannelHealth{}, false
	}
	health := ChannelHealth{Running: state.running, Failures: state.failures, Since: state.since, Error: state.lastErr}
	if state.running && time.Since(state.started) >= h.restartReset {
		health.Failures, health.Since, health.Error = 0, time.Time{}, ""
	}
	return health, true
}

// keepRunning runs a channel until ctx is cancelled, starting it again
// whenever its Run returns.
func (h *Hub) keepRunning(ctx context.Context, name string, channel Channel, events chan<- Event) {
	delay := h.restartMin
	for {
		h.mu.Lock()
		state := h.states[name]
		state.running, state.started = true, time.Now()
		h.mu.Unlock()

		err := channel.Run(ctx, events)
		if ctx.Err() != nil {
			h.mu.Lock()
			state.running = false
			h.mu.Unlock()
			return
		}
		if err == nil {
			err = errors.New("it stopped without saying why")
		}

		h.mu.Lock()
		state.running = false
		if time.Since(state.started) >= h.restartReset {
			// It ran long enough to count as recovered: this is a new
			// streak, and so is the pause.
			state.failures, delay = 0, h.restartMin
		}
		if state.failures == 0 {
			state.since = time.Now()
		}
		state.failures++
		state.lastErr = err.Error()
		failures := state.failures
		h.mu.Unlock()

		h.logger.Error("chat channel stopped; starting it again", "channel", name, "error", err,
			"failures", failures, "retry_in", delay.String())
		if failures == reportAfter && h.failing != nil {
			h.failing(name, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, h.restartMax)
	}
}

package kernel

import (
	"context"
	"net"
	"os"
	"strconv"
	"time"
)

// notifySystemd sends one state line to systemd, if the kernel was started
// by it. Outside systemd it does nothing.
func notifySystemd(state string) {
	address := os.Getenv("NOTIFY_SOCKET")
	if address == "" {
		return
	}
	connection, err := net.Dial("unixgram", address)
	if err != nil {
		return
	}
	defer connection.Close()
	connection.Write([]byte(state))
}

// watchdogInterval returns how often systemd expects to hear from the
// kernel, or zero when no watchdog is configured (WatchdogSec= in the unit).
func watchdogInterval() time.Duration {
	microseconds, err := strconv.ParseInt(os.Getenv("WATCHDOG_USEC"), 10, 64)
	if err != nil || microseconds <= 0 {
		return 0
	}
	return time.Duration(microseconds) * time.Microsecond
}

// livenessWait is how long the kernel's core may take to answer the
// watchdog's question before a ping is skipped.
const livenessWait = 5 * time.Second

// feedWatchdog tells systemd the kernel is alive, twice per watchdog
// interval, for as long as alive answers in time.
//
// alive must exercise the kernel's shared state. If the kernel deadlocks,
// alive stops returning, the pings stop, and systemd restarts the service;
// tasks then resume from their last completed step.
func feedWatchdog(ctx context.Context, alive func()) {
	interval := watchdogInterval()
	if interval == 0 {
		return
	}
	ticker := time.NewTicker(interval / 2)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			answered := make(chan struct{})
			go func() {
				alive()
				close(answered)
			}()
			select {
			case <-answered:
				notifySystemd("WATCHDOG=1")
			case <-time.After(livenessWait):
				// No ping: let systemd decide.
			case <-ctx.Done():
				return
			}
		}
	}
}

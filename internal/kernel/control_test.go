package kernel

import (
	"testing"
	"time"
)

// Shutting down waits for a control command at work before the databases
// it uses are closed, takes no new ones meanwhile, and gives up waiting
// after a bound.
func TestShutdownWaitsForControlCommandsAtWork(t *testing.T) {
	var work controlWork
	if !work.begin() {
		t.Fatal("a command was refused before shutdown")
	}
	ended := make(chan bool, 1)
	go func() { ended <- work.stop(5 * time.Second) }()
	time.Sleep(20 * time.Millisecond)
	select {
	case <-ended:
		t.Fatal("stop returned while a command was still at work")
	default:
	}
	if work.begin() {
		t.Error("a new command was taken while stopping")
	}
	work.end()
	if !<-ended {
		t.Error("stop reports a command still running after it ended")
	}

	var stuck controlWork
	stuck.begin()
	if stuck.stop(10 * time.Millisecond) {
		t.Error("stop reports success although a command never ended")
	}
}

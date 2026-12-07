package provider

import (
	"context"
	"fmt"
	"sync"
)

// Fake is a scripted Provider for tests. Each call to Complete consumes the
// next step of the script and records the request it was given.
type Fake struct {
	mu       sync.Mutex
	steps    []FakeStep
	requests []Request
}

// FakeStep answers one request.
type FakeStep func(req Request) (Response, error)

// NewFake returns a provider that plays the given steps in order.
func NewFake(steps ...FakeStep) *Fake { return &Fake{steps: steps} }

// Push appends steps to the script.
func (f *Fake) Push(steps ...FakeStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, steps...)
}

// Kind implements Provider.
func (f *Fake) Kind() string { return "fake" }

// Complete implements Provider.
func (f *Fake) Complete(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	if len(f.steps) == 0 {
		f.mu.Unlock()
		return Response{}, fmt.Errorf("fake provider: no step scripted for request %d", len(f.requests))
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	f.mu.Unlock()
	return step(req)
}

// Requests returns every request received so far.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// Say scripts a final answer with the given text.
func Say(text string) FakeStep {
	return func(Request) (Response, error) {
		return Response{
			Blocks: []Block{Text(text)},
			Stop:   StopEnd,
			Usage:  Usage{Input: 100, Output: 20},
		}, nil
	}
}

// Fail scripts a failed call.
func Fail(err error) FakeStep {
	return func(Request) (Response, error) { return Response{}, err }
}

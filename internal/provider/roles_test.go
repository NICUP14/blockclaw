package provider

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"blockclaw/internal/config"
)

// testPrices are the shipped config.yaml's prices, which the defaults do
// not hold.
var testPrices = map[string]config.Price{
	"litellm/claude-haiku-5-5":  {Input: 0.10, Output: 0.50, CacheRead: 0.01},
	"litellm/claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10},
	"litellm/claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20},
}

// testModels are the shipped config.yaml's model sizes.
var testModels = map[string]config.Model{
	"litellm/claude-haiku-5-5":  {Context: 1_000_000, Output: 128_000},
	"litellm/claude-sonnet-5-5": {Context: 1_000_000, Output: 128_000},
	"litellm/claude-opus-5-5":   {Context: 1_000_000, Output: 128_000},
}

// rolesWith builds a role table over a single fake provider named
// "litellm", with the shipped prices.
func rolesWith(t *testing.T, fake *Fake, edit func(*config.Config)) *Roles {
	t.Helper()
	cfg := config.Default()
	cfg.Prices, cfg.Models = testPrices, testModels
	if edit != nil {
		edit(&cfg)
	}
	roles, err := NewRoles(cfg, map[string]Provider{"litellm": fake})
	if err != nil {
		t.Fatalf("NewRoles: %v", err)
	}
	return roles
}

func answer(model string, usage Usage) FakeStep {
	return func(Request) (Response, error) {
		return Response{Model: model, Blocks: []Block{Text("ok")}, Stop: StopEnd, Usage: usage}, nil
	}
}

// An answer may be all the model can write, up to the output guard
// (limits.output_tokens), unless the request bounds it itself; a fallback
// model gets its own size.
func TestARequestMayHaveAllEachModelCanWriteUpToTheOutputGuard(t *testing.T) {
	fake := NewFake(Fail(errors.New("down")), Say("b"), Say("c"))
	roles := rolesWith(t, fake, func(cfg *config.Config) {
		cfg.Roles[config.RoleDefault] = []string{"litellm/big", "litellm/small"}
		cfg.Models["litellm/big"] = config.Model{Context: 1_000_000, Output: 128_000}
		cfg.Models["litellm/small"] = config.Model{Context: 200_000, Output: 64_000}
		cfg.Prices["litellm/big"], cfg.Prices["litellm/small"] = config.Price{Input: 1, Output: 1}, config.Price{Input: 1, Output: 1}
		cfg.Limits.OutputTokens = 100_000
	})
	ctx := context.Background()
	roles.Complete(ctx, config.RoleDefault, Request{})
	roles.Complete(ctx, config.RoleDefault, Request{MaxTokens: 8000})

	requests := fake.Requests()
	if requests[0].MaxTokens != 100_000 || requests[1].MaxTokens != 64_000 {
		t.Errorf("asked %d of the first model and %d of its fallback, want 100000 (the guard) and 64000 (its own)", requests[0].MaxTokens, requests[1].MaxTokens)
	}
	if requests[2].MaxTokens != 8000 {
		t.Errorf("a request's own bound became %d", requests[2].MaxTokens)
	}
}

func TestCompleteFillsInModelAndEffortFromTheRole(t *testing.T) {
	fake := NewFake(Say("a"), Say("b"), Say("c"))
	roles := rolesWith(t, fake, nil)
	ctx := context.Background()

	roles.Complete(ctx, config.RoleDefault, Request{})
	roles.Complete(ctx, config.RoleFast, Request{})
	roles.Complete(ctx, config.RoleFast, Request{Effort: "high"})

	requests := fake.Requests()
	if requests[0].Model != "claude-sonnet-5-5" || requests[0].Effort != "medium" {
		t.Errorf("default role sent model %q with effort %q", requests[0].Model, requests[0].Effort)
	}
	if requests[1].Model != "claude-haiku-5-5" || requests[1].Effort != "low" {
		t.Errorf("fast role sent model %q with effort %q", requests[1].Model, requests[1].Effort)
	}
	if requests[2].Effort != "high" {
		t.Errorf("an explicit effort was overridden: %q", requests[2].Effort)
	}

	if _, err := roles.Complete(ctx, "nonexistent", Request{}); err == nil {
		t.Error("an unknown role was accepted")
	}
}

func TestCompletePricesTheCall(t *testing.T) {
	// Sonnet 5.5: $2 in, $10 out, $0.10 cache read per million tokens.
	usage := Usage{Input: 1_000_000, Output: 100_000, CacheRead: 2_000_000, CacheWrite: 500_000, CacheWriteLong: 300_000}
	fake := NewFake(answer("claude-sonnet-5-5", usage))
	result, err := rolesWith(t, fake, nil).Complete(context.Background(), config.RoleDefault, Request{})
	if err != nil {
		t.Fatal(err)
	}

	want := 2.0 + // input
		1.0 + // output
		0.2 + // cache reads
		0.2*2*1.25 + // 200k written for five minutes
		0.3*2*2.0 // 300k written for an hour
	if math.Abs(result.USD-want) > 1e-9 {
		t.Errorf("USD = %v, want %v", result.USD, want)
	}
	if result.Model != "litellm/claude-sonnet-5-5" {
		t.Errorf("Model = %q", result.Model)
	}
}

func TestCompleteFallsBackDownTheList(t *testing.T) {
	twoModels := func(cfg *config.Config) {
		cfg.Roles[config.RoleSmart] = []string{"litellm/claude-opus-5-5", "litellm/claude-sonnet-5-5"}
	}
	overloaded := &Error{Kind: ErrTransient, Status: 529, Message: "Overloaded"}

	t.Run("an unavailable model is skipped", func(t *testing.T) {
		fake := NewFake(Fail(overloaded), answer("claude-sonnet-5-5", Usage{Input: 1_000_000}))
		result, err := rolesWith(t, fake, twoModels).Complete(context.Background(), config.RoleSmart, Request{})
		if err != nil {
			t.Fatal(err)
		}
		if result.Model != "litellm/claude-sonnet-5-5" || result.USD != 2 {
			t.Errorf("result = %s for $%v, want the second model at its own price", result.Model, result.USD)
		}
		if requests := fake.Requests(); requests[0].Model != "claude-opus-5-5" || requests[1].Model != "claude-sonnet-5-5" {
			t.Errorf("models tried: %s then %s", requests[0].Model, requests[1].Model)
		}
	})

	t.Run("a refusal moves on, and both attempts are paid for", func(t *testing.T) {
		refuse := func(Request) (Response, error) {
			return Response{Model: "claude-opus-5-5", Stop: StopRefusal, Refusal: "cyber", Usage: Usage{Input: 1_000_000}}, nil
		}
		fake := NewFake(refuse, answer("claude-sonnet-5-5", Usage{Input: 1_000_000}))
		result, err := rolesWith(t, fake, twoModels).Complete(context.Background(), config.RoleSmart, Request{})
		if err != nil {
			t.Fatal(err)
		}
		if result.Stop != StopEnd || result.USD != 6 {
			t.Errorf("stop/USD = %s/%v, want an answer costing $4 + $2", result.Stop, result.USD)
		}
	})

	t.Run("when every model declines the refusal is returned", func(t *testing.T) {
		refuse := func(Request) (Response, error) {
			return Response{Stop: StopRefusal, Refusal: "bio"}, nil
		}
		fake := NewFake(refuse, refuse)
		result, err := rolesWith(t, fake, twoModels).Complete(context.Background(), config.RoleSmart, Request{})
		if err != nil || result.Stop != StopRefusal || result.Model != "litellm/claude-opus-5-5" {
			t.Errorf("result = %+v, %v; want the first refusal and no error", result, err)
		}
	})

	t.Run("when every model fails the error names each of them", func(t *testing.T) {
		fake := NewFake(Fail(overloaded), Fail(&Error{Kind: ErrRejected, Status: 401, Message: "bad key"}))
		_, err := rolesWith(t, fake, twoModels).Complete(context.Background(), config.RoleSmart, Request{})
		if err == nil || !strings.Contains(err.Error(), "claude-opus-5-5: Overloaded") || !strings.Contains(err.Error(), "claude-sonnet-5-5: bad key") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("stale thinking is returned at once for the caller to repair", func(t *testing.T) {
		fake := NewFake(Fail(&Error{Kind: ErrStaleThinking, Status: 400, Message: "stale"}), Say("never reached"))
		_, err := rolesWith(t, fake, twoModels).Complete(context.Background(), config.RoleSmart, Request{})
		if !IsStaleThinking(err) || len(fake.Requests()) != 1 {
			t.Errorf("err = %v after %d requests; want the stale-thinking error after one", err, len(fake.Requests()))
		}
	})

	t.Run("a cancelled task stops the fallback", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fake := NewFake(func(Request) (Response, error) {
			cancel()
			return Response{}, context.Canceled
		}, Say("never reached"))
		_, err := rolesWith(t, fake, twoModels).Complete(ctx, config.RoleSmart, Request{})
		if !errors.Is(err, context.Canceled) || len(fake.Requests()) != 1 {
			t.Errorf("err = %v after %d requests", err, len(fake.Requests()))
		}
	})
}

func TestNewRolesRejectsAnUnknownProvider(t *testing.T) {
	cfg := config.Default()
	if _, err := NewRoles(cfg, map[string]Provider{}); err == nil || !strings.Contains(err.Error(), `no adapter for provider "litellm"`) {
		t.Errorf("err = %v", err)
	}
}

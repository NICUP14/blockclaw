package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"blockclaw/internal/config"
)

// Cache writes cost a multiple of the input price: a short-lived entry a
// quarter more, a one-hour entry double.
const (
	shortCacheWriteFactor = 1.25
	longCacheWriteFactor  = 2.0
)

// Roles resolves a role to a model, calls it, and falls back to the next
// model in the role's list when one fails or declines.
type Roles struct {
	providers map[string]Provider
	roles     map[string][]modelRef
	effort    map[string]string
	prices    map[string]config.Price
	// answer is what each model is asked to write at most
	// (config.Config.AnswerTokens), by "provider/model".
	answer map[string]int
}

// modelRef is one entry of a role's list, "provider/model" taken apart.
type modelRef struct {
	provider string
	model    string
}

func (m modelRef) String() string { return m.provider + "/" + m.model }

// Result is a model's answer together with what it cost.
type Result struct {
	Response
	// Model names the model that answered as "provider/model".
	Model string
	// USD is the cost of the call, including attempts on models that
	// failed over to this one.
	USD float64
}

// NewRoles builds the role table from the configuration. providers maps each
// provider name in the configuration to its adapter.
func NewRoles(cfg config.Config, providers map[string]Provider) (*Roles, error) {
	roles := &Roles{
		providers: providers,
		roles:     map[string][]modelRef{},
		effort:    cfg.Effort,
		prices:    cfg.Prices,
		answer:    map[string]int{},
	}
	for role, models := range cfg.Roles {
		for _, entry := range models {
			providerName, model, ok := strings.Cut(entry, "/")
			if !ok {
				return nil, fmt.Errorf("role %s: model %q must be written as provider/model", role, entry)
			}
			if _, known := providers[providerName]; !known {
				return nil, fmt.Errorf("role %s: no adapter for provider %q", role, providerName)
			}
			roles.roles[role] = append(roles.roles[role], modelRef{provider: providerName, model: model})
			roles.answer[entry] = cfg.AnswerTokens(entry)
		}
	}
	return roles, nil
}

// Complete runs the request on the first model of the role that answers.
//
// It moves on to the next model when one is unreachable, overloaded, rejects
// the request or declines it. Two failures are returned at once, because
// another model would fail the same way: a cancelled context, and thinking
// blocks that no longer match the conversation (see IsStaleThinking).
func (r *Roles) Complete(ctx context.Context, role string, req Request) (Result, error) {
	models := r.roles[role]
	if len(models) == 0 {
		return Result{}, fmt.Errorf("unknown role %q", role)
	}
	if req.Effort == "" {
		req.Effort = r.effort[role]
	}

	var failures []error
	var refusal *Result
	spent := 0.0

	asked := req.MaxTokens
	for _, ref := range models {
		req.Model = ref.model
		// A request that does not bound its answer may have all the
		// model can write, up to the output guard (config.yaml, models
		// and limits.output_tokens).
		if req.MaxTokens = asked; asked == 0 {
			req.MaxTokens = r.answer[ref.String()]
		}
		response, err := r.providers[ref.provider].Complete(ctx, req)
		if err != nil {
			if ctx.Err() != nil || IsStaleThinking(err) {
				return Result{}, err
			}
			failures = append(failures, fmt.Errorf("%s: %w", ref, err))
			continue
		}

		spent += r.cost(ref, response)
		result := Result{Response: response, Model: ref.String(), USD: spent}
		if response.Stop != StopRefusal {
			return result, nil
		}
		if refusal == nil {
			refusal = &result
		}
	}

	// Every model that answered declined: hand back the first refusal,
	// carrying the cost of all attempts.
	if refusal != nil {
		refusal.USD = spent
		return *refusal, nil
	}
	return Result{}, fmt.Errorf("no model of role %q answered: %w", role, errors.Join(failures...))
}

// cost prices one response. The model that actually answered is used when it
// has a price of its own; otherwise the model that was asked for.
func (r *Roles) cost(ref modelRef, response Response) float64 {
	price, ok := r.prices[ref.provider+"/"+response.Model]
	if !ok {
		price = r.prices[ref.String()]
	}
	usage := response.Usage
	shortWrites := usage.CacheWrite - usage.CacheWriteLong
	dollarsPerMillion := float64(usage.Input)*price.Input +
		float64(usage.Output)*price.Output +
		float64(usage.CacheRead)*price.CacheRead +
		float64(shortWrites)*price.Input*shortCacheWriteFactor +
		float64(usage.CacheWriteLong)*price.Input*longCacheWriteFactor
	return dollarsPerMillion / 1_000_000
}

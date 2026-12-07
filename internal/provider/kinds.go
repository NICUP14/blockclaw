package provider

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// A provider kind is an API format Claw can speak. Which providers and
// models sit behind it is not Claw's business: the model gateway
// (LiteLLM, on the host) reaches them, so one format is enough today. A
// further one is a Provider implementation and one line below.

// Connection is how to reach one provider, from its entry in config.yaml.
type Connection struct {
	Key     string
	BaseURL string
	// CacheTTL is the lifetime of the cached prompt prefix; 0 is the
	// kind's own default.
	CacheTTL time.Duration
}

// kind is one API format: how to build a provider of it, how long it
// keeps a cached prompt prefix when config.yaml does not say, and the
// lifetimes it offers.
type kind struct {
	build      func(Connection) Provider
	cacheTime  time.Duration
	cacheTimes []time.Duration
}

// kinds are the API formats Claw speaks, by name.
var kinds = map[string]kind{
	KindAnthropic: {
		build: func(c Connection) Provider {
			return NewAnthropic(AnthropicOptions{APIKey: c.Key, BaseURL: c.BaseURL, CacheTTL: c.CacheTTL})
		},
		// The longer of the two lifetimes the API offers: a reply to a
		// task an hour old still finds its context cached.
		cacheTime:  time.Hour,
		cacheTimes: []time.Duration{5 * time.Minute, time.Hour},
	},
}

// New returns a provider of the named kind.
func New(name string, connection Connection) (Provider, error) {
	k, known := kinds[name]
	if !known {
		return nil, fmt.Errorf("no provider kind is named %q; the kinds are %s", name, strings.Join(Kinds(), ", "))
	}
	if ttl := connection.CacheTTL; ttl != 0 && !slices.Contains(k.cacheTimes, ttl) {
		offered := make([]string, len(k.cacheTimes))
		for i, t := range k.cacheTimes {
			offered[i] = strings.TrimSuffix(strings.TrimSuffix(t.String(), "0s"), "0m")
		}
		return nil, fmt.Errorf("cache_ttl %s is not one a %s provider offers; set it to %s in config.yaml, or leave it out", ttl, name, strings.Join(offered, " or "))
	}
	connection.CacheTTL = CacheTime(name, connection.CacheTTL)
	return k.build(connection), nil
}

// CacheTime is how long a provider of the named kind keeps the cached
// prompt prefix: the time configured, else the kind's own default. It is
// 0 for a kind Claw does not have.
func CacheTime(name string, configured time.Duration) time.Duration {
	if configured != 0 {
		return configured
	}
	return kinds[name].cacheTime
}

// Kinds lists the provider kinds, for checking config.yaml.
func Kinds() []string {
	names := make([]string, 0, len(kinds))
	for name := range kinds {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

package provider

import (
	"strings"
	"testing"
	"time"
)

func TestProvidersAreBuiltByKind(t *testing.T) {
	built, err := New(KindAnthropic, Connection{Key: "k", BaseURL: "http://127.0.0.1:4000"})
	if err != nil || built.Kind() != KindAnthropic {
		t.Errorf("New(anthropic) = %v, %v", built, err)
	}
	if _, err := New("telepathy", Connection{}); err == nil || !strings.Contains(err.Error(), "the kinds are anthropic") {
		t.Errorf("New(telepathy) = %v", err)
	}
}

// The cache time is the provider's own: what config.yaml sets, else its
// kind's default, the one place that default lives.
func TestAKindReportsItsOwnCacheTime(t *testing.T) {
	if got := CacheTime(KindAnthropic, 0); got != time.Hour {
		t.Errorf("anthropic's own cache time = %s, want 1h", got)
	}
	if got := CacheTime(KindAnthropic, 5*time.Minute); got != 5*time.Minute {
		t.Errorf("a configured cache time = %s, want 5m", got)
	}
	if got := CacheTime("telepathy", 0); got != 0 {
		t.Errorf("an unknown kind's cache time = %s, want 0", got)
	}
}

// Which cache lifetimes exist is the kind's to say, not config's.
func TestAKindRefusesACacheTimeItDoesNotOffer(t *testing.T) {
	for _, ttl := range []time.Duration{0, 5 * time.Minute, time.Hour} {
		if _, err := New(KindAnthropic, Connection{CacheTTL: ttl}); err != nil {
			t.Errorf("cache_ttl %s refused: %v", ttl, err)
		}
	}
	_, err := New(KindAnthropic, Connection{CacheTTL: 10 * time.Minute})
	if err == nil || !strings.Contains(err.Error(), "set it to 5m or 1h") {
		t.Errorf("cache_ttl 10m = %v, want refused, naming 5m or 1h", err)
	}
}

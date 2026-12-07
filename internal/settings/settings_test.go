package settings_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/settings"
)

type limits struct {
	Search struct {
		Default int `yaml:"default"`
		Most    int `yaml:"most" max:"100"`
	} `yaml:"search"`
	Every  time.Duration `yaml:"every"`
	Share  float64       `yaml:"share" max:"1"`
	Spare  int           `yaml:"spare" min:"0"`
	Strict bool          `yaml:"strict"`
}

func (l limits) Check() error {
	if l.Search.Default > l.Search.Most {
		return errors.New("search.default is more than search.most")
	}
	return nil
}

func defaults() limits {
	var l limits
	l.Search.Default, l.Search.Most = 5, 20
	l.Every, l.Share = 30*time.Second, 0.4
	return l
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAMissingFileOrKeyMeansTheDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	file := settings.Open(path, defaults(), nil)
	if got := file.Get(); got != defaults() || file.Health() != nil {
		t.Fatalf("a missing file gave %+v, %v", got, file.Health())
	}
	write(t, path, "# only comments\nsearch:\n  most: 50\n")
	got := file.Get()
	if got.Search.Most != 50 || got.Search.Default != 5 || got.Every != 30*time.Second {
		t.Fatalf("one key set: %+v", got)
	}
}

func TestAChangedFileIsReadAgainAndABadOneKeepsTheLastGood(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	write(t, path, "every: 1m\n")
	file := settings.Open(path, defaults(), nil)
	if file.Get().Every != time.Minute {
		t.Fatalf("every: %v", file.Get().Every)
	}

	for text, want := range map[string]string{
		"evry: 2m\n":                         `the file has no setting "evry"; its settings are search, every, share, spare, strict`,
		"every: 2\n":                         `every: "2" is not a duration`,
		"search:\n  most: many\n":            `search.most: "many" is not a whole number`,
		"search:\n  most: 0\n":               "search.most is 0; it must be above zero",
		"search:\n  most: 500\n":             "search.most is 500; it must be at most 100",
		"spare: -1\n":                        "spare is -1; it must be at least 0",
		"search:\n  default: 30\n":           "search.default is more than search.most",
		"search: 3\n":                        "search must be a list of key: value lines",
		"search:\n  nope: 1\n  most: 2000\n": "search has no setting \"nope\"",
	} {
		write(t, path, text)
		got := file.Get()
		if got.Every != time.Minute {
			t.Errorf("%q replaced the last good settings: %+v", text, got)
		}
		health := strings.Join(file.Health(), "\n")
		if !strings.HasPrefix(health, "FAIL  "+path) || !strings.Contains(health, want) {
			t.Errorf("%q reported %q, want %q", text, health, want)
		}
	}

	write(t, path, "every: 2m\nspare: 0\n")
	if file.Get().Every != 2*time.Minute || file.Health() != nil {
		t.Fatalf("the fixed file was not used: %+v %v", file.Get(), file.Health())
	}
	os.Remove(path)
	if file.Get() != defaults() {
		t.Fatalf("a removed file did not bring the defaults back: %+v", file.Get())
	}
}

func TestSameNamesAMissingKeyAValueThatIsNotTheDefaultAndAKeyWithoutAComment(t *testing.T) {
	full := "# The search.\nsearch:\n  # Returned.\n  default: 5\n  most: 20 # At most.\n# How often.\nevery: 30s\n" +
		"# A share.\nshare: 0.4\n# Spare.\nspare: 0\n# Strict.\nstrict: false\n"
	if err := settings.Same([]byte(full), defaults()); err != nil {
		t.Fatalf("the full file: %v", err)
	}
	if err := settings.Same([]byte(strings.Replace(full, "share: 0.4\n", "", 1)), defaults()); err == nil || !strings.Contains(err.Error(), "share is missing") {
		t.Fatalf("a missing key: %v", err)
	}
	if err := settings.Same([]byte(strings.Replace(full, "30s", "31s", 1)), defaults()); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("a different value: %v", err)
	}
	if err := settings.Same([]byte(strings.Replace(full, "# Spare.\n", "", 1)), defaults()); err == nil || !strings.Contains(err.Error(), "spare has no comment") {
		t.Fatalf("a key without a comment: %v", err)
	}
	if keys := strings.Join(settings.Keys(defaults()), " "); keys != "search.default search.most every share spare strict" {
		t.Fatalf("keys: %s", keys)
	}
}

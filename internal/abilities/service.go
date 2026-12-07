package abilities

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

// Service is the ability host: it knows what is installed, groups it
// by box for the model (groups.go), routes every call, supervises the boxes and installs
// and removes abilities.
type Service struct {
	layout    paths.Layout
	config    func() config.Config
	settings  func() config.KernelSettings
	instances Instances
	secrets   *secrets.Store
	redact    func(string) string
	guard     *guard.Guard
	core      *store.Core
	index     *Index
	report    func(contract.Problem)
	notify    func(string)
	// quickTools and moduleSkills come from the modules (Options).
	quickTools   func() []string
	moduleSkills func() map[string]bool
	logger       *slog.Logger
	version      string
	// lifetime outlives any single call: MCP processes and connections
	// started on demand are tied to it, not to the call that needed them.
	lifetime context.Context

	mu        sync.RWMutex
	snapshot  *Snapshot
	signature string
	builtins  map[string]contract.Builtin
	disabled  map[string]bool // from the registry
	sessions  map[string]*session
	health    map[string]*health // by unit, see unitOf
	retryAt   map[string]time.Time
	stale     map[string]bool        // abilities whose tool list changed
	ready     map[string]bool        // boxes whose instance is built and running
	protected map[string][]string    // each box's protected paths, read from its instance (protect.go)
	output    map[string]*outputTail // the last lines each server wrote to stderr
	// background counts the goroutines Run waits for; once stopping is
	// set, no new ones start. See goBackground.
	background sync.WaitGroup
	stopping   bool
	// sweeps counts the passes of buildMissing that Run started and that
	// are still going. See buildAll.
	sweeps atomic.Int32

	// refreshing lets one Refresh run at a time, so that each change is
	// told once. inUse is what the last one found (see inUseNow), and
	// changed hears what differs.
	refreshing sync.Mutex
	inUse      map[string]bool
	changed    func(contract.AbilitiesChange)
}

// Options configures a Service.
type Options struct {
	Layout paths.Layout
	Config func() config.Config
	// Settings returns the kernel's settings in force: a result's caps,
	// how long a task's work folder in a box is kept. Nil means the
	// defaults.
	Settings  func() config.KernelSettings
	Instances Instances
	Secrets   *secrets.Store
	Guard     *guard.Guard
	Core      *store.Core
	Index     *Index
	// Report receives problems worth an issue. It may be nil.
	Report func(contract.Problem)
	// Notify sends the owner a "needs you" message. It may be nil.
	Notify func(string)
	// Changed hears what changed whenever an ability is installed,
	// removed, switched on or off, through Claw or by hand. It may be
	// nil.
	Changed func(contract.AbilitiesChange)
	// QuickTools returns the tools the modules in use let run outside a
	// task, as patterns over "ability.tool", for when assist.tools in
	// config.yaml is not set. It may be nil: then none do.
	QuickTools func() []string
	// ModuleSkills names the skills the modules, the system module included,
	// name as theirs, each with whether its owner is in use. A skill of one
	// in use is loaded into every main task's start by the kernel, so it
	// is not among the general skills; a skill of one switched off is
	// hidden: not listed and not loadable. It may be nil.
	ModuleSkills func() map[string]bool
	Logger       *slog.Logger
	Version      string
	// Lifetime is cancelled when the kernel shuts down.
	Lifetime context.Context
}

// New returns a service and takes a first look at what is installed.
func New(opts Options) (*Service, error) {
	s := &Service{
		layout:       opts.Layout,
		config:       opts.Config,
		settings:     opts.Settings,
		instances:    opts.Instances,
		secrets:      opts.Secrets,
		guard:        opts.Guard,
		core:         opts.Core,
		index:        opts.Index,
		report:       opts.Report,
		notify:       opts.Notify,
		changed:      opts.Changed,
		quickTools:   opts.QuickTools,
		moduleSkills: opts.ModuleSkills,
		logger:       opts.Logger,
		version:      opts.Version,
		lifetime:     opts.Lifetime,
		builtins:     map[string]contract.Builtin{},
		disabled:     map[string]bool{},
		sessions:     map[string]*session{},
		health:       map[string]*health{},
		retryAt:      map[string]time.Time{},
		stale:        map[string]bool{},
		ready:        map[string]bool{},
		protected:    map[string][]string{},
		output:       map[string]*outputTail{},
		snapshot:     &Snapshot{Manifests: map[string]*Manifest{}, Boxes: map[string]*Box{}, Skills: map[string]*Skill{}},
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.lifetime == nil {
		s.lifetime = context.Background()
	}
	if s.secrets == nil {
		s.secrets = secrets.NewStore()
	}
	s.redact = s.secrets.Redactor().Redact
	if s.report == nil {
		s.report = func(contract.Problem) {}
	}
	if s.notify == nil {
		s.notify = func(string) {}
	}
	if err := s.Register(&manager{service: s}); err != nil {
		return nil, err
	}
	s.Refresh(true)
	return s, nil
}

// Register adds a built-in ability and indexes its tools.
func (s *Service) Register(builtin contract.Builtin) error {
	name := builtin.Name()
	if !ValidName(name) {
		return fmt.Errorf("built-in ability name %q is not valid", name)
	}
	s.mu.Lock()
	s.builtins[name] = builtin
	s.mu.Unlock()
	// A built-in registered at start is not a change to tell anyone of.
	s.refreshing.Lock()
	if s.inUse != nil {
		s.inUse[builtinKey+name] = s.enabled(name) && !s.replaced(name)
	}
	s.refreshing.Unlock()
	return s.index.Replace(name, s.builtinFingerprint(), builtin.Tools(), nil)
}

// Refresh re-reads the ability folders when they changed (or always,
// with force) and reports whether anything was reloaded. It is cheap to
// call often: an unchanged disk costs one directory walk.
func (s *Service) Refresh(force bool) bool {
	s.refreshing.Lock()
	change, reloaded := s.reload(force)
	s.refreshing.Unlock()
	if !change.Empty() && s.changed != nil {
		s.changed(change)
	}
	return reloaded
}

// reload is Refresh under s.refreshing; it returns what changed in what is
// in use.
func (s *Service) reload(force bool) (contract.AbilitiesChange, bool) {
	signature := Signature(s.layout)
	s.mu.RLock()
	unchanged := signature == s.signature
	s.mu.RUnlock()
	if unchanged && !force {
		return contract.AbilitiesChange{}, false
	}

	snapshot := Scan(s.layout)
	for _, problem := range snapshot.Problems {
		s.logger.Warn("installed file ignored", "error", problem)
	}
	disabled := map[string]bool{}
	if s.core != nil {
		if rows, err := s.core.Abilities(); err == nil {
			for _, row := range rows {
				if !row.Enabled {
					disabled[row.Name] = true
				}
			}
		}
	}

	s.mu.Lock()
	s.snapshot, s.signature, s.disabled = snapshot, signature, disabled
	// A session belongs to the manifest it was started from: when that
	// manifest is gone or edited, the session is closed and a later call
	// starts a fresh one.
	var closing []*session
	for name, open := range s.sessions {
		current, still := snapshot.Manifests[name]
		if !still || fingerprint(current) != open.fingerprint {
			closing = append(closing, open)
			delete(s.sessions, name)
		}
	}
	s.mu.Unlock()
	for _, open := range closing {
		open.close()
	}

	s.syncIndex(snapshot)

	now := s.inUseNow()
	var change contract.AbilitiesChange
	if s.inUse != nil { // the first look finds what was there, not a change
		change = compare(s.inUse, now)
	}
	s.inUse = now
	return change, true
}

// builtinKey and abilityKey keep a built-in apart from an MCP server or
// skill of the same name, which may take its place.
const (
	builtinKey = "builtin:"
	abilityKey = "ability:"
)

// inUseNow lists every ability, skill and built-in, each with whether it
// is switched on and, for a built-in, not replaced.
func (s *Service) inUseNow() map[string]bool {
	s.mu.RLock()
	var abilities, builtins []string
	for name := range s.snapshot.Manifests {
		abilities = append(abilities, name)
	}
	for name := range s.snapshot.Skills {
		abilities = append(abilities, name)
	}
	for name := range s.builtins {
		builtins = append(builtins, name)
	}
	s.mu.RUnlock()
	now := map[string]bool{}
	for _, name := range abilities {
		now[abilityKey+name] = s.enabled(name)
	}
	for _, name := range builtins {
		now[builtinKey+name] = s.enabled(name) && !s.replaced(name)
	}
	return now
}

// replaced reports whether an MCP server has taken a built-in's name.
func (s *Service) replaced(name string) bool {
	_, isManifest := s.manifest(name)
	return isManifest
}

// compare says what differs between two lists of inUseNow.
func compare(before, after map[string]bool) contract.AbilitiesChange {
	var change contract.AbilitiesChange
	for key, on := range after {
		was, existed := before[key]
		name := key[strings.Index(key, ":")+1:]
		switch {
		case !existed:
			change.Added = append(change.Added, name)
		case on && !was:
			change.Enabled = append(change.Enabled, name)
		case !on && was:
			change.Disabled = append(change.Disabled, name)
		}
	}
	for key := range before {
		if _, exists := after[key]; !exists {
			change.Removed = append(change.Removed, key[strings.Index(key, ":")+1:])
		}
	}
	for _, list := range []*[]string{&change.Added, &change.Removed, &change.Enabled, &change.Disabled} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	return change
}

// syncIndex drops index entries of abilities that no longer exist,
// gives a built-in back its own tools once the MCP that replaced it is
// gone, and refreshes the skills.
func (s *Service) syncIndex(current *Snapshot) {
	skills := make([]*Skill, 0, len(current.Skills))
	for _, name := range slices.Sorted(maps.Keys(current.Skills)) {
		if s.enabled(name) {
			skills = append(skills, current.Skills[name])
		}
	}
	if err := s.index.ReplaceSkills(skills); err != nil {
		s.logger.Error("could not index skills", "error", err)
	}

	indexed, err := s.index.Indexed()
	if err != nil {
		return
	}
	for _, name := range indexed {
		_, isManifest := current.Manifests[name]
		_, isBuiltin := s.builtin(name)
		if !isManifest && !isBuiltin {
			if err := s.index.Remove(name); err != nil {
				s.logger.Error("could not drop a removed ability from the index", "ability", name, "error", err)
			}
		}
	}

	s.mu.RLock()
	builtins := make([]contract.Builtin, 0, len(s.builtins))
	for _, builtin := range s.builtins {
		builtins = append(builtins, builtin)
	}
	s.mu.RUnlock()
	for _, builtin := range builtins {
		name := builtin.Name()
		if _, replaced := current.Manifests[name]; replaced {
			continue
		}
		if indexed, err := s.index.Fingerprint(name); err == nil && indexed != s.builtinFingerprint() {
			if err := s.index.Replace(name, s.builtinFingerprint(), builtin.Tools(), nil); err != nil {
				s.logger.Error("could not index a built-in again", "ability", name, "error", err)
			}
		}
	}
}

// builtinFingerprint marks a built-in's entries in the index, as a
// manifest's fingerprint marks an MCP's.
func (s *Service) builtinFingerprint() string { return "builtin:" + s.version }

// fingerprint identifies the exact content of a manifest file.
func fingerprint(manifest *Manifest) string {
	data, err := os.ReadFile(manifest.Path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *Service) builtin(name string) (contract.Builtin, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	builtin, ok := s.builtins[name]
	return builtin, ok
}

func (s *Service) manifest(name string) (*Manifest, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	manifest, ok := s.snapshot.Manifests[name]
	return manifest, ok
}

// enabled reports whether an ability or skill has not been switched off.
// Base features are switched off in config.yaml; everything else through
// the registry.
func (s *Service) enabled(name string) bool {
	s.mu.RLock()
	off := s.disabled[name]
	_, isManifest := s.snapshot.Manifests[name]
	_, isBuiltin := s.builtins[name]
	s.mu.RUnlock()
	if off {
		return false
	}
	// A base feature that is switched off stays off unless an MCP of the
	// same name has taken its place.
	if isBuiltin && !isManifest {
		if !s.config().Enabled(name) {
			return false
		}
	}
	return true
}

// visible reports whether an ability exists and is enabled.
func (s *Service) visible(name string) bool {
	_, isManifest := s.manifest(name)
	_, isBuiltin := s.builtin(name)
	return (isManifest || isBuiltin) && s.enabled(name)
}

// readResourceTool is the tool every ability with resources gains, so
// reading a resource is a call like any other.
const readResourceTool = "read_resource"

const readResourceSchema = `{"type":"object","properties":{"uri":{"type":"string","description":"The resource's URI, as its catalog lists it"}},"required":["uri"],"additionalProperties":false}`

// moduleSkill reports whether a skill is a module's, and if so whether its
// module is in use.
func (s *Service) moduleSkill(name string) (isModules, inUse bool) {
	if s.moduleSkills == nil {
		return false, false
	}
	inUse, isModules = s.moduleSkills()[name]
	return isModules, inUse
}

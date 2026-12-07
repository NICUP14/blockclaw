package abilities

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/textutil"
)

// A unit is what the supervisor watches as one thing: a box
// with everything in it, or a single remote server a protected ability
// names without a box.
//
// Supervision never gives up. A unit that keeps failing is marked
// degraded, so calls to it are refused at once and the catalog says so,
// but it is still probed every round, and the escalation ladder is climbed
// again after a pause that grows to an hour. The owner hears about it once
// when it has been degraded for supervisor.needs_you_after, and once more
// when it works again.

// remoteUnitPrefix marks the unit of a remote server, which a protected
// manifest names without a box.
const remoteUnitPrefix = "remote:"

// unitOf returns the unit an ability belongs to: its box, or the
// ability itself for a remote server.
func unitOf(manifest *Manifest) string {
	if manifest.Box != "" {
		return manifest.Box
	}
	return remoteUnitPrefix + manifest.Name
}

// unitName is how a unit is named to people: the box, or the
// ability of a remote server.
func unitName(unit string) string { return strings.TrimPrefix(unit, remoteUnitPrefix) }

// degradedPauses are how long a degraded unit waits before the ladder is
// climbed again: soon at first, then every hour for as long as it takes.
// It is still probed every round in between, which is cheap and is what
// notices a unit that came back by itself.
var degradedPauses = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// health is the supervisor's view of one unit.
type health struct {
	// failures are the times of recent rounds that ended with the unit
	// still failing after the whole ladder.
	failures []time.Time
	// degradedSince is when the unit was marked degraded; zero means healthy.
	degradedSince time.Time
	// climbs counts the ladders climbed since the unit was degraded, and
	// nextClimb is when the next one may start.
	climbs    int
	nextClimb time.Time
	// notified records that the owner was told about a long degradation.
	notified bool
	// building is set while a box's instance is being built, since
	// buildingSince.
	building      bool
	buildingSince time.Time
	// buildError is why the last build failed; "" after one that worked.
	buildError string
	// supervising is set while a round runs for the unit, so a round that
	// a failed call started never overlaps the periodic one.
	supervising bool
	// lastError is the most recent failure, for status output.
	lastError string
}

func (s *Service) healthOf(unit string) *health {
	state, ok := s.health[unit]
	if !ok {
		state = &health{}
		s.health[unit] = state
	}
	return state
}

func (s *Service) degraded(unit string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.health[unit]
	return ok && !state.degradedSince.IsZero()
}

func (s *Service) building(unit string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.health[unit]
	return ok && state.building
}

func (s *Service) setBuilding(unit string, building bool) {
	s.mu.Lock()
	state := s.healthOf(unit)
	state.building = building
	state.buildingSince = time.Time{}
	if building {
		state.buildingSince = time.Now()
	}
	s.mu.Unlock()
}

// builtOrNot records how a build ended, so health shows a failed build at
// once rather than only after the supervisor has given up on it.
func (s *Service) builtOrNot(unit string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.healthOf(unit).buildError = ""
		return
	}
	s.healthOf(unit).buildError = s.redact(err.Error())
}

// beginRound marks a unit as being supervised. It reports false when a
// round is already running for it or its instance is being built.
func (s *Service) beginRound(unit string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.healthOf(unit)
	if state.supervising || state.building {
		return false
	}
	state.supervising = true
	return true
}

func (s *Service) endRound(unit string) {
	s.mu.Lock()
	s.healthOf(unit).supervising = false
	s.mu.Unlock()
}

// mayClimb reports whether the escalation ladder may be climbed now:
// always for a unit that is not degraded, and for a degraded one once its
// pause is over.
func (s *Service) mayClimb(unit string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.health[unit]
	return !ok || state.degradedSince.IsZero() || !time.Now().Before(state.nextClimb)
}

// noteError keeps a unit's latest failure for status output.
func (s *Service) noteError(unit string, cause error) {
	s.mu.Lock()
	s.healthOf(unit).lastError = cause.Error()
	s.mu.Unlock()
}

// recordFailure counts one round that ended with the unit still failing.
// Once the configured number of them falls inside the configured window,
// the unit is marked degraded: calls to it are refused at once, it shows
// as degraded in the catalog, and an issue is filed. A degraded unit's
// next climb is put off by the next of degradedPauses.
func (s *Service) recordFailure(unit string, cause error) {
	settings := s.config().Supervisor
	now := time.Now()

	s.mu.Lock()
	state := s.healthOf(unit)
	state.lastError = cause.Error()
	recent := state.failures[:0]
	for _, at := range state.failures {
		if now.Sub(at) < settings.Window.Std() {
			recent = append(recent, at)
		}
	}
	state.failures = append(recent, now)
	tripped := state.degradedSince.IsZero() && len(state.failures) >= settings.Failures
	if tripped {
		state.degradedSince = now
	}
	if !state.degradedSince.IsZero() {
		state.nextClimb = now.Add(degradedPauses[min(state.climbs, len(degradedPauses)-1)])
		state.climbs++
	}
	s.mu.Unlock()

	if tripped {
		s.logger.Error("unit marked degraded", "unit", unit, "error", cause)
		s.report(contract.Problem{
			Kind:     "tool-failure",
			Where:    unitName(unit),
			Summary:  fmt.Sprintf("%s keeps failing and was marked degraded; Claw keeps trying to bring it back", unitName(unit)),
			Evidence: s.redact(cause.Error()),
		})
	}
}

// recovered clears a unit's failures once a probe passes. An owner who
// was told it was failing is told it works again.
func (s *Service) recovered(unit string) {
	s.mu.Lock()
	state := s.healthOf(unit)
	wasDegraded, wasNotified := !state.degradedSince.IsZero(), state.notified
	state.failures, state.degradedSince, state.notified, state.lastError = nil, time.Time{}, false, ""
	state.climbs, state.nextClimb = 0, time.Time{}
	s.mu.Unlock()
	if wasDegraded {
		s.logger.Info("unit recovered", "unit", unit)
	}
	if wasNotified {
		s.notify(fmt.Sprintf("**%s** works again.", unitName(unit)))
	}
}

// Run keeps the ability system current until ctx is cancelled: it
// notices installs and removals, lists new abilities, builds box
// instances and supervises every unit. Listing and supervision run beside
// the loop, so a slow server never holds up noticing an install. Run
// returns only after everything it started has stopped, so the databases
// can be closed safely once it has.
func (s *Service) Run(ctx context.Context) {
	defer func() {
		s.stopBackground()
		s.closeAll()
	}()
	s.goBackground(func() { s.buildAll(ctx) })

	refresh := time.NewTicker(refreshEvery)
	defer refresh.Stop()
	probe := time.NewTimer(s.config().Supervisor.ProbeEvery.Std())
	defer probe.Stop()

	var indexing atomic.Bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
			if s.Refresh(false) {
				s.goBackground(func() { s.buildAll(ctx) })
			}
			if indexing.CompareAndSwap(false, true) {
				if !s.goBackground(func() {
					defer indexing.Store(false)
					s.indexPending(ctx)
				}) {
					indexing.Store(false)
				}
			}
		case <-probe.C:
			s.startRounds(ctx)
			probe.Reset(s.config().Supervisor.ProbeEvery.Std())
		}
	}
}

// refreshEvery is how often the ability folders are checked for changes.
const refreshEvery = 3 * time.Second

// buildAll runs buildMissing and notes that it is running. Until it ends,
// the supervisor leaves the boxes that are not ready to it, so that
// builds, which are heavy, still happen one after another.
func (s *Service) buildAll(ctx context.Context) {
	s.sweeps.Add(1)
	defer s.sweeps.Add(-1)
	s.buildMissing(ctx)
}

// goBackground runs fn in a goroutine that Run waits for before it
// returns. Once Run is stopping it runs nothing and reports false.
func (s *Service) goBackground(fn func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		fn()
	}()
	return true
}

// stopBackground lets no new background work start and waits for what
// is running.
func (s *Service) stopBackground() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.background.Wait()
}

func (s *Service) closeAll() {
	s.mu.Lock()
	open := s.sessions
	s.sessions = map[string]*session{}
	s.mu.Unlock()
	for _, session := range open {
		session.close()
	}
}

// units groups the enabled MCP abilities by unit.
func (s *Service) units() map[string][]*Manifest {
	s.mu.RLock()
	defer s.mu.RUnlock()
	units := map[string][]*Manifest{}
	for name, manifest := range s.snapshot.Manifests {
		if s.disabled[name] {
			continue
		}
		units[unitOf(manifest)] = append(units[unitOf(manifest)], manifest)
	}
	for _, manifests := range units {
		sort.Slice(manifests, func(i, j int) bool { return manifests[i].Name < manifests[j].Name })
	}
	return units
}

// startRounds starts a round for every unit, each in its own goroutine so
// that one frozen instance or long rebuild cannot delay the others. A unit
// whose previous round is still running is left to it. The returned group
// is done when every round started here has ended.
func (s *Service) startRounds(ctx context.Context) *sync.WaitGroup {
	var rounds sync.WaitGroup
	for unit, manifests := range s.units() {
		rounds.Add(1)
		if !s.goBackground(func() {
			defer rounds.Done()
			s.supervise(ctx, unit, manifests)
		}) {
			rounds.Done()
		}
	}
	return &rounds
}

// superviseSoon starts a round for one unit, as a failed call asks for.
func (s *Service) superviseSoon(unit string) {
	manifests := s.units()[unit]
	if len(manifests) == 0 {
		return
	}
	s.goBackground(func() { s.supervise(s.lifetime, unit, manifests) })
}

// probeTimeout bounds one probe of one ability.
const probeTimeout = 20 * time.Second

// supervise runs one round for a unit: probe, and on failure climb the
// escalation ladder one step at a time, stopping as soon as a probe
// passes. A degraded unit is probed every round but climbs the ladder
// only when its pause is over.
func (s *Service) supervise(ctx context.Context, unit string, manifests []*Manifest) {
	if ctx.Err() != nil {
		return
	}
	if _, unready := s.unready(unit); unready && s.sweeps.Load() > 0 {
		return // buildAll will come to it
	}
	if !s.beginRound(unit) {
		return
	}
	defer s.endRound(unit)

	err := s.probeUnit(ctx, unit, manifests)
	if err == nil {
		s.recovered(unit)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if !s.mayClimb(unit) {
		s.noteError(unit, err)
		s.maybeNeedsYou(unit)
		return
	}
	s.logger.Warn("probe failed; escalating", "unit", unit, "error", err)

	for _, step := range s.ladder(ctx, unit, manifests) {
		if ctx.Err() != nil {
			return
		}
		if stepErr := step.do(); stepErr != nil {
			s.logger.Warn("escalation step failed", "unit", unit, "step", step.name, "error", stepErr)
			err = fmt.Errorf("%s: %w", step.name, stepErr)
			continue
		}
		if err = s.probeUnit(ctx, unit, manifests); err == nil {
			s.logger.Info("unit answers again", "unit", unit, "after", step.name)
			s.recovered(unit)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	s.recordFailure(unit, err)
	s.maybeNeedsYou(unit)
}

// escalation is one step of the ladder.
type escalation struct {
	name string
	do   func() error
}

// ladder lists what is tried, in order, to bring a failing unit back.
func (s *Service) ladder(ctx context.Context, unit string, manifests []*Manifest) []escalation {
	if box, unready := s.unready(unit); unready {
		// An instance whose build failed or never finished has nothing to
		// restart: it is built, which is one quick check when it is.
		return []escalation{{"build the instance", func() error { return s.ensureBox(ctx, box) }}}
	}
	steps := []escalation{
		{"retry", func() error { return nil }},
		{"restart the MCP", func() error { return s.restartServers(ctx, manifests) }},
	}
	if box, ok := s.box(unit); ok && !strings.HasPrefix(unit, remoteUnitPrefix) {
		steps = append(steps,
			escalation{"restart the instance", func() error { return s.restartInstance(ctx, unit) }},
			// An instance that has gone missing, or lost its build, is
			// made again from its recipe.
			escalation{"build the instance", func() error { return s.ensureBox(ctx, box) }},
		)
	}
	return steps
}

// unready returns the box of a box unit whose instance is not
// ready to take calls.
func (s *Service) unready(unit string) (*Box, bool) {
	if strings.HasPrefix(unit, remoteUnitPrefix) || s.Ready(unit) {
		return nil, false
	}
	return s.box(unit)
}

// probeUnit probes every ability of a unit and returns the first
// failure. A box whose instance is not ready fails without a probe.
func (s *Service) probeUnit(ctx context.Context, unit string, manifests []*Manifest) error {
	if _, unready := s.unready(unit); unready {
		return fmt.Errorf("the %s instance is not ready", unit)
	}
	for _, manifest := range manifests {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		err := s.probe(ctx, manifest)
		cancel()
		if err != nil {
			return fmt.Errorf("%s: %w", manifest.Name, err)
		}
	}
	return nil
}

// restartServers restarts the MCP processes of a unit. A stdio server is
// restarted by dropping its session; an HTTP server inside an instance
// runs as the systemd unit mcp-<name>, which is restarted there.
func (s *Service) restartServers(ctx context.Context, manifests []*Manifest) error {
	for _, manifest := range manifests {
		s.disconnect(manifest.Name)
		if manifest.Box == "" || manifest.Transport.Kind != TransportHTTP {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		output, err := s.instances.Exec(ctx, manifest.Box, ExecRequest{
			Root: true,
			Argv: []string{"systemctl", "restart", "mcp-" + manifest.Name + ".service"},
		})
		cancel()
		if err != nil {
			return err
		}
		if output.ExitCode != 0 {
			return fmt.Errorf("restarting mcp-%s: %s", manifest.Name, textutil.OneLine(string(output.Stderr), 200))
		}
	}
	return nil
}

// restartInstance force-restarts a box's instance, which is what
// recovers a frozen virtual machine.
func (s *Service) restartInstance(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return s.instances.Restart(ctx, unit, true)
}

// maybeNeedsYou tells the owner once when a unit has stayed degraded for
// longer than the configured time. Claw keeps trying all the same; the
// message says what the owner can look at in the meantime.
func (s *Service) maybeNeedsYou(unit string) {
	after := s.config().Supervisor.NeedsYouAfter.Std()
	s.mu.Lock()
	state := s.healthOf(unit)
	due := !state.degradedSince.IsZero() && !state.notified && time.Since(state.degradedSince) >= after
	if due {
		state.notified = true
	}
	lastError := state.lastError
	s.mu.Unlock()
	if !due {
		return
	}

	name := unitName(unit)
	text := fmt.Sprintf("**%s** has been failing for over %s. Claw keeps restarting it and will tell you when it works again. Last error: %s\n",
		name, after, s.redact(textutil.OneLine(lastError, 300)))
	if strings.HasPrefix(unit, remoteUnitPrefix) {
		where := s.layout.ProtectedAbilities()
		if manifest, ok := s.manifest(name); ok {
			where = manifest.Path
		}
		text += fmt.Sprintf("It is a remote server, set up in %s. `sudo claw doctor` checks the secrets it needs.", where)
	} else {
		text += fmt.Sprintf("`claw doctor` on the host shows more; `claw abilities rebuild %s` recreates it from its recipe.", name)
	}
	s.notify(text)
}

// Health describes the state of every unit, for /status and doctor.
type Health struct {
	Unit     string
	Degraded bool
	Building bool
	// BuildFailed is set when the last build of the unit's box failed;
	// Error then says why.
	BuildFailed bool
	Since       time.Time
	Error       string
}

// HealthReport lists the units that are not simply healthy.
func (s *Service) HealthReport() []Health {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var report []Health
	for unit, state := range s.health {
		if state.degradedSince.IsZero() && !state.building && state.buildError == "" {
			continue
		}
		problem := state.lastError
		if state.buildError != "" {
			problem = state.buildError
		}
		report = append(report, Health{
			Unit:        unitName(unit),
			Degraded:    !state.degradedSince.IsZero(),
			Building:    state.building,
			BuildFailed: state.buildError != "",
			Since:       state.degradedSince,
			Error:       problem,
		})
	}
	sort.Slice(report, func(i, j int) bool { return report[i].Unit < report[j].Unit })
	return report
}

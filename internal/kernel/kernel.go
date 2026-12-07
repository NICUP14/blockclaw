// Package kernel assembles the claw kernel and runs it.
//
// The kernel is the only trusted code: it owns the loop, the secrets and
// the safety checks. This package builds its parts from the configuration,
// connects them, and keeps them running as independent goroutines that
// share only the store and a few channels, so that a slow task can never
// delay a control command.
package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/assist"
	"blockclaw/internal/budget"
	"blockclaw/internal/chat"
	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/loop"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/settings"
	"blockclaw/internal/store"
)

// Version is the kernel's version, set at build time with -ldflags.
var Version = "dev"

// Options configures a Kernel. The zero value of every optional field
// means "build it from the configuration"; tests fill them with fakes.
type Options struct {
	Layout paths.Layout
	Logger *slog.Logger

	// Providers replaces the model providers named in config.yaml.
	Providers map[string]provider.Provider
	// Instances replaces the Incus manager.
	Instances abilities.Instances
	// Channels replaces the chat adapters named in config.yaml.
	Channels []chat.Channel
	// Health runs the host checks of `claw doctor`.
	Health func(ctx context.Context) string
}

// Kernel is a running Claw.
type Kernel struct {
	layout paths.Layout
	logger *slog.Logger
	config config.Config
	// settings are the kernel's own limits, /etc/claw/kernel/config.yaml,
	// read again on their next use whenever the file changes.
	settings *settings.File[config.KernelSettings]
	health   func(ctx context.Context) string

	secrets  *secrets.Store
	redactor *secrets.Redactor
	core     *store.Core
	audit    *store.Audit
	// readCore and readAudit are what the system module looks through.
	readCore  *store.Core
	readAudit *store.Audit
	// systemHealth reports the system module's settings file, when
	// the ability is on.
	systemHealth func() []string
	// systemGuide is what the system module teaches the rest of
	// Claw, added while it is in use, as a module's guide is.
	systemGuide contract.Guide
	index       *abilities.Index
	// modules are the open modules, in the order they were opened.
	modules []*module

	guard     *guard.Guard
	budget    *budget.Governor
	machines  abilities.Instances
	abilities *abilities.Service
	hub       *chat.Hub
	engine    *loop.Engine

	roles     *provider.Roles
	assistant *assist.Assistant
	builder   *ctxbuild.Builder
	// side counts work started beside the chat handler, such as the quick
	// pass over a message, so shutting down waits for it.
	side sync.WaitGroup
	// controls counts the commands the control socket is carrying out.
	controls controlWork
	// runners are the modules' threads (supervise.go); quiet is when
	// Claw was last active, as clock tells time (idle.go).
	runners runners
	quiet   quiet
	clock   func() time.Time
	// menu is the command menu the chat layer was last given (commands.go).
	menuMu sync.Mutex
	menu   []chat.CommandInfo
	// missingSkills are the modules' skills already reported missing
	// (modules.go): every main task's start looks for them, and each is
	// filed once per run.
	missingSkills sync.Map

	lifetime context.Context
	stop     context.CancelFunc
	closers  []func() error
}

// New builds a kernel. Nothing runs until Run is called.
func New(opts Options) (*Kernel, error) {
	k := &Kernel{layout: opts.Layout, logger: opts.Logger, health: opts.Health, clock: time.Now}
	if k.logger == nil {
		k.logger = slog.Default()
	}
	k.lifetime, k.stop = context.WithCancel(context.Background())

	if err := k.build(opts); err != nil {
		k.Close()
		return nil, err
	}
	return k, nil
}

// build creates the kernel's parts in dependency order, one stage at a
// time; each stage only uses what the ones before it made.
func (k *Kernel) build(opts Options) error {
	for _, stage := range []func(Options) error{
		k.buildSettings, k.buildStores, k.buildModels, k.buildGuard, k.buildAbilities, k.buildModules, k.buildEngine,
	} {
		if err := stage(opts); err != nil {
			return err
		}
	}
	return nil
}

// buildSettings reads config.yaml, the secrets and the kernel's settings,
// and from then on keeps secret values out of the log.
func (k *Kernel) buildSettings(Options) error {
	var err error
	if k.config, err = config.Load(k.layout.ConfigFile()); err != nil {
		return err
	}
	for _, line := range k.config.Retired {
		k.logger.Warn("config.yaml has a key that moved", "where", line)
	}
	if err := k.checkFeatures(); err != nil {
		return err
	}
	// A secret sealed before secrets had targets is given them from where
	// it is used today, until bootstrap seals it again with them.
	uses := abilities.SecretUses(k.config, k.layout.ProtectedAbilities())
	if k.secrets, err = secrets.Load(k.layout.Creds, uses); err != nil {
		return err
	}
	k.redactor = k.secrets.Redactor()
	k.logger = slog.New(k.redactor.Handler(k.logger.Handler()))
	// A file with a mistake is not used: the defaults, or the last good
	// settings, stay, and claw doctor says what is wrong (RuntimeHealth).
	k.settings = settings.Open(k.layout.KernelSettings(), config.KernelDefaults(), k.logger)
	for _, name := range k.secrets.Missing(k.config.SecretNames()) {
		k.logger.Warn("a secret named in config.yaml is not set", "secret", name, "fix", uses.SetCommand(name))
	}
	return nil
}

// buildStores makes the state folders and opens the databases.
func (k *Kernel) buildStores(Options) error {
	for _, dir := range []string{k.layout.DBDir(), k.layout.ModulesDir(), k.layout.StateBoxes(), k.layout.StateSkills(), k.layout.SecretRequests()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := k.openStores(); err != nil {
		return err
	}
	// From here every fill of a secret, and every refusal, is audited.
	k.secrets.SetRecorder(guard.SecretRecorder(k.audit, k.redactor.Redact, k.logger))
	return nil
}

// buildModels sets up the model roles, the chat hub and the budget, and the
// fast model's helpers.
func (k *Kernel) buildModels(opts Options) error {
	providers := opts.Providers
	var err error
	if providers == nil {
		if providers, err = k.modelProviders(); err != nil {
			return err
		}
	}
	if k.roles, err = provider.NewRoles(k.config, providers); err != nil {
		return err
	}
	k.hub = chat.NewHub(chat.HubOptions{
		Channels: k.chatChannels(opts.Channels), Core: k.core, Config: k.currentConfig,
		ScratchDir: k.layout.Outbox(), Logger: k.logger,
		FillSecrets: k.secrets.FillForChat,
		// The channel itself is down, so the owner hears of it through
		// the issue log and claw doctor, not in chat.
		Failing: func(channel string, err error) {
			k.fileIssue(contract.Problem{Kind: "tool-failure", Where: "chat channel " + channel,
				Summary:  "the chat channel " + channel + " keeps stopping; Claw keeps starting it again",
				Evidence: err.Error()})
		},
	})
	k.budget = budget.New(budget.Options{
		Core: k.core, Audit: k.audit, Config: func() config.Budget { return k.config.Budget }, Logger: k.logger,
		Warn: func(warning budget.Warning) { k.notify(warning.String()) },
	})
	k.assistant = &assist.Assistant{Model: k.roles, Prompt: k.layout.Prompt, Spent: k.budget.Record,
		Role: k.config.Assist.Role, MaxSteps: k.config.Assist.MaxSteps, ResultGuide: k.resultGuidance,
		Settings: k.settings.Get}
	return nil
}

// buildGuard sets up the rules and the classifier that judge every action.
func (k *Kernel) buildGuard(Options) error {
	classifier := guard.NewClassifier(k.roles, k.config.Assist.Role, k.layout.ClassifierPrompt(), k.budget.Record)
	classifier.Settings = k.settings.Get
	var err error
	k.guard, err = guard.New(guard.Options{
		RulesPath: k.layout.RulesFile(), Judge: classifier, Audit: k.audit, Redact: k.redactor.Redact, Logger: k.logger,
		Settings: k.settings.Get,
	})
	return err
}

// buildAbilities sets up Incus, the ability service and the system
// ability.
func (k *Kernel) buildAbilities(opts Options) error {
	k.machines = opts.Instances
	if k.machines == nil {
		var err error
		if k.machines, err = k.incus(); err != nil {
			return err
		}
	}
	var err error
	if k.abilities, err = abilities.New(abilities.Options{
		Layout: k.layout, Config: k.currentConfig, Settings: k.settings.Get, Instances: k.machines, Secrets: k.secrets, Guard: k.guard,
		Core: k.core, Index: k.index, Report: k.fileIssue, Logger: k.logger, Version: Version, Lifetime: k.lifetime,
		Notify:  k.notify,
		Changed: k.abilitiesChanged,
		// The tools the modules in use let the quick pass call: fixed
		// text of theirs.
		QuickTools: k.quickTools, ModuleSkills: k.moduleSkillNames,
	}); err != nil {
		return err
	}
	k.offerPorts()
	return k.registerSystem()
}

// buildModules opens the modules (modules.go) and checks that their
// commands do not clash.
func (k *Kernel) buildModules(Options) error {
	if err := k.openModules(); err != nil {
		return err
	}
	return k.checkCommands()
}

// buildEngine sets up the context builder and the agent loop. What every
// task knows beyond the prompt, the tools and the overview comes from the
// modules.
func (k *Kernel) buildEngine(Options) error {
	k.builder = &ctxbuild.Builder{PromptPath: k.layout.SystemPrompt(), Guidance: k.moduleSkills, Overview: k.abilities.Overview,
		Tools:      func() []provider.ToolDef { return loop.Tools(k.abilities.Boxes(), k.abilities.Builtins()) },
		Background: k.background, Recall: k.recall, Fresh: k.fresh}
	k.engine = loop.New(loop.Options{
		Config: k.currentConfig, Settings: k.settings.Get, Layout: k.layout, Core: k.core, Audit: k.audit, Model: k.roles, Abilities: k.abilities,
		Guard: k.guard, Builder: k.builder, Messenger: k.hub, Finished: k.taskEnded, Compacting: k.compacting, Spent: k.budget.Record,
		Report: k.fileIssue, Redact: k.redactor.Redact, Secrets: k.secrets, Logger: k.logger,
		Checker: k.assistant, ModuleFolders: k.moduleFolders(),
		OwnerFolders: k.ownerFolders(),
	})
	return nil
}

func (k *Kernel) currentConfig() config.Config { return k.config }

// Run starts every part of the kernel and blocks until ctx is cancelled.
func (k *Kernel) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The parts built in New live as long as the kernel runs.
	go func() {
		<-ctx.Done()
		k.stop()
	}()

	control, err := k.serveControl(ctx)
	if err != nil {
		return err
	}

	var parts sync.WaitGroup
	start := func(run func()) {
		parts.Add(1)
		go func() {
			defer parts.Done()
			run()
		}()
	}
	start(func() { k.abilities.Run(ctx) })
	start(func() { k.engine.Run(ctx) })
	k.startRunners(ctx)
	start(func() {
		if err := k.hub.Run(ctx, k); err != nil && !errors.Is(err, context.Canceled) {
			k.logger.Error("the chat hub stopped", "error", err)
		}
	})
	start(func() { k.showCommands(ctx) })
	start(func() { k.watchIdle(ctx) })
	start(func() { feedWatchdog(ctx, func() { k.engine.Snapshot() }) })

	notifySystemd("READY=1")
	zone, offset := time.Now().Zone()
	k.logger.Info("Claw is running", "version", Version, "timezone", fmt.Sprintf("%s (UTC%+d)", zone, offset/3600))
	<-ctx.Done()
	notifySystemd("STOPPING=1")
	control.Close()
	// A command such as an install may still be at work, with its context
	// cancelled; the databases it uses are closed only once it is done,
	// or once systemd's stop timeout (30 s) draws near.
	if !k.controls.stop(controlStopWait) {
		k.logger.Warn("control commands were still running at shutdown", "waited", controlStopWait.String())
	}
	parts.Wait()
	k.runners.threads.Wait()
	k.side.Wait()
	return nil
}

// controlStopWait bounds how long shutting down waits for control commands.
const controlStopWait = 15 * time.Second

// cacheLifetime is the longest prompt-cache lifetime of any provider.
func (k *Kernel) cacheLifetime() time.Duration {
	var longest time.Duration
	for _, settings := range k.config.Providers {
		longest = max(longest, provider.CacheTime(settings.Kind, settings.CacheTTL.Std()))
	}
	return longest
}

// Close releases the kernel's databases and the modules.
func (k *Kernel) Close() {
	k.stop()
	for i := len(k.closers) - 1; i >= 0; i-- {
		if err := k.closers[i](); err != nil {
			k.logger.Warn("closing failed", "error", err)
		}
	}
	k.closers = nil
}

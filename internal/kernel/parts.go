// The parts the kernel is made of, each built from config.yaml: its
// databases, model providers, chat channels, Incus and the system
// ability. Providers and channels are chosen by name from what Claw
// has, never special-cased. The modules are in modules.go.

package kernel

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"blockclaw/internal/abilities"
	"blockclaw/internal/base/system"
	"blockclaw/internal/channels/telegram"
	"blockclaw/internal/chat"
	"blockclaw/internal/config"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
	"blockclaw/internal/vm"
)

// openStores opens the kernel's databases. Each lives in its own file, so
// a corrupted index cannot stop the kernel: the catalog is simply rebuilt
// when its file is deleted. Modules keep their own data (modules.go).
func (k *Kernel) openStores() error {
	var err error
	if k.core, err = store.OpenCore(k.layout.DB("core")); err != nil {
		return err
	}
	k.closers = append(k.closers, k.core.Close)
	if k.audit, err = store.OpenAudit(k.layout.DB("audit")); err != nil {
		return err
	}
	k.closers = append(k.closers, k.audit.Close)
	if k.readCore, err = store.OpenCoreReadOnly(k.layout.DB("core")); err != nil {
		return err
	}
	k.closers = append(k.closers, k.readCore.Close)
	if k.readAudit, err = store.OpenAuditReadOnly(k.layout.DB("audit")); err != nil {
		return err
	}
	k.closers = append(k.closers, k.readAudit.Close)

	if k.index, err = store.OpenOrRebuild(k.logger, k.layout.DB("catalog"), abilities.OpenIndex); err != nil {
		return err
	}
	k.closers = append(k.closers, k.index.Close)

	return nil
}

// modelProviders builds a provider for every entry in config.yaml, of the
// kind it names (package provider).
func (k *Kernel) modelProviders() (map[string]provider.Provider, error) {
	providers := map[string]provider.Provider{}
	for name, settings := range k.config.Providers {
		key := ""
		if settings.Key != "" {
			var err error
			// The model connection is the gateway's target, checked like
			// any other: no agent is involved, so nothing else is asked.
			if key, err = k.secrets.Value(k.lifetime, settings.Key, secrets.Destination{Kind: secrets.TargetGateway}); err != nil {
				k.logger.Error("the model provider gets no key", "provider", name, "error", err)
			}
		}
		built, err := provider.New(settings.Kind, provider.Connection{Key: key, BaseURL: settings.BaseURL, CacheTTL: settings.CacheTTL.Std()})
		if err != nil {
			return nil, fmt.Errorf("%s: providers.%s: %w", k.layout.ConfigFile(), name, err)
		}
		providers[name] = built
	}
	return providers, nil
}

// chatAdapter builds one chat channel from its entry in config.yaml and
// the value of its token secret.
type chatAdapter func(k *Kernel, settings config.Channel, token string) (chat.Channel, error)

// chatAdapters are the chat channels Claw has, by the name config.yaml
// gives them under channels. Adding one is a package under
// internal/channels and a line here.
var chatAdapters = map[string]chatAdapter{
	"telegram": func(k *Kernel, settings config.Channel, token string) (chat.Channel, error) {
		own, err := telegram.ParseSettings(settings.Settings)
		if err != nil {
			return nil, err
		}
		return telegram.New(telegram.Options{
			Token: token, OwnerIDs: own.OwnerIDs, InboxDir: k.layout.Inbox(),
			State: k.core, Logger: k.logger,
		})
	},
}

// chatSettings checks a chat channel's own keys in config.yaml, by the
// adapter that reads them.
var chatSettings = map[string]func(raw map[string]any) error{
	"telegram": func(raw map[string]any) error {
		_, err := telegram.ParseSettings(raw)
		return err
	},
}

// CheckChatChannel reports what is wrong with a chat channel's entry in
// config.yaml: a name Claw has no adapter for, or keys its adapter
// refuses. Doctor runs it.
func CheckChatChannel(name string, settings config.Channel) error {
	check, known := chatSettings[name]
	if !known {
		return fmt.Errorf("Claw has no chat channel named %q; it has %s", name, strings.Join(ChatAdapters(), ", "))
	}
	return check(settings.Settings)
}

// ChatAdapters lists the chat channels Claw has, for checking
// config.yaml.
func ChatAdapters() []string {
	names := make([]string, 0, len(chatAdapters))
	for name := range chatAdapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// chatChannels builds the channels named in config.yaml. One whose
// adapter does not exist, whose secret is missing or that cannot be set up
// is skipped with an error in the log: the rest of the kernel still
// starts, so that the owner can fix it with the command line.
func (k *Kernel) chatChannels(provided []chat.Channel) []chat.Channel {
	if provided != nil {
		return provided
	}
	var channels []chat.Channel
	for name, settings := range k.config.Channels {
		build, known := chatAdapters[name]
		if !known {
			k.logger.Error("config.yaml names a chat channel Claw does not have", "channel", name, "channels", strings.Join(ChatAdapters(), ", "))
			continue
		}
		token, err := k.secrets.Value(k.lifetime, settings.Token, secrets.Destination{Kind: secrets.TargetChannel, Name: name})
		if err != nil {
			k.logger.Error("chat channel has no token", "channel", name, "error", err)
			continue
		}
		adapter, err := build(k, settings, token)
		if err != nil {
			k.logger.Error("chat channel could not be set up", "channel", name, "error", err)
			continue
		}
		channels = append(channels, adapter)
	}
	return channels
}

// incus returns the manager of Claw's confined Incus project.
func (k *Kernel) incus() (abilities.Instances, error) {
	manager, err := vm.New(vm.Options{
		ConfDir: k.layout.IncusConf(), Workspace: k.layout.Workspace(), UID: os.Getuid(), GID: os.Getgid(),
		OnlineNetwork: vm.UserNetworkName(os.Getuid()), OfflineNetwork: vm.OfflineNetworkName, Logger: k.logger,
		ReadOnly: k.instanceReadOnly(),
		// Skills are read where they are, never copied into the workspace.
		Mounts: []vm.Mount{
			{Source: k.layout.EtcSkills(), Path: paths.InstanceOwnerSkills},
			{Source: k.layout.StateSkills(), Path: paths.InstanceInstalledSkills},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("setting up Incus: %w", err)
	}
	return instances{manager: manager, relays: &relays{lifetime: k.lifetime, run: manager.Relay, logger: k.logger}}, nil
}

// registerSystem adds the system module. Unlike the other modules it is
// built by the kernel, because what it shows is the kernel's own state:
// tasks, calls, spending, health.
func (k *Kernel) registerSystem() error {
	if !k.config.Enabled(systemFeature) {
		return nil
	}
	built := system.New(system.Options{
		Core: k.readCore, Audit: k.readAudit, Layout: k.layout,
		Abilities: k.abilities.Summary, Budget: k.budget.Report,
		Health: k.Health,
		AskForSecret: func(ctx context.Context, name, why, command string) {
			k.hub.Notify(ctx, chat.KindNeedsYou, fmt.Sprintf(
				"I need a secret named **%s**: %s\nSet it on the host with `%s`.", name, why, command))
		},
		OpenChat: func(ctx context.Context, name string) (bool, error) {
			_, own, err := k.hub.ChatNamed(ctx, name)
			return own, err
		},
		// Its settings live where a module's do, in its folder in /etc/claw.
		Settings: k.layout.ModuleSettings(systemFeature),
		Logger:   k.logger.With("module", systemFeature),
	})
	k.systemHealth, k.systemGuide = built.SettingsHealth, system.Guide
	return k.abilities.Register(built)
}

// Package paths names every file and directory the kernel touches.
//
// The plan splits the filesystem into zones with different owners, and the
// rest of the code must never build such a path by hand: it asks a Layout.
// Tests and development runs point a Layout at a temporary directory.
package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Layout is the set of root directories of one BlockClaw installation.
type Layout struct {
	// Etc holds configuration, policy, prompts and protected abilities.
	// It is owned by root and read-only to the kernel (/etc/claw).
	Etc string
	// State holds databases, jobs and agent-installed abilities.
	// No instance can see it (/var/lib/claw), except its installed
	// skills, which every instance reads through a read-only mount.
	State string
	// Home is the claw user's home (/home/claw). It holds only the
	// workspace (Workspace), which every instance mounts at the same path.
	Home string
	// Run holds the control socket (/run/claw).
	Run string
	// Creds is the directory where systemd places decrypted secrets.
	// It is empty when the kernel was not started by systemd.
	Creds string
}

// Default returns the production layout. Each root can be overridden with an
// environment variable, which is how development and test runs are isolated.
func Default() Layout {
	return Layout{
		Etc:   envOr("CLAW_ETC", "/etc/claw"),
		State: envOr("CLAW_STATE", "/var/lib/claw"),
		Home:  envOr("CLAW_HOME", "/home/claw"),
		Run:   envOr("CLAW_RUN", "/run/claw"),
		Creds: os.Getenv("CREDENTIALS_DIRECTORY"),
	}
}

// Under returns a layout whose roots all live below one directory.
// It is meant for tests.
func Under(root string) Layout {
	return Layout{
		Etc:   filepath.Join(root, "etc"),
		State: filepath.Join(root, "state"),
		Home:  filepath.Join(root, "home"),
		Run:   filepath.Join(root, "run"),
		Creds: filepath.Join(root, "creds"),
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// --- /etc/claw: read-only configuration ---------------------------------

func (l Layout) ConfigFile() string { return filepath.Join(l.Etc, "config.yaml") }
func (l Layout) RulesFile() string  { return filepath.Join(l.Etc, "rules.yaml") }

// GatewayConfig is the model gateway's configuration. It names the
// secrets the gateway is handed, never their values.
func (l Layout) GatewayConfig() string { return filepath.Join(l.Etc, "litellm.yaml") }

func (l Layout) SystemPrompt() string     { return filepath.Join(l.Etc, "prompts", "system.md") }
func (l Layout) ClassifierPrompt() string { return filepath.Join(l.Etc, "prompts", "classifier.md") }

// Prompt is the instructions file of one of the fast model's helpers.
func (l Layout) Prompt(name string) string { return filepath.Join(l.Etc, "prompts", name+".md") }

// ModulePrompts holds a module's instructions files, which it ships
// (contract.Module.Prompts) and the owner may edit.
func (l Layout) ModulePrompts(module string) string { return filepath.Join(l.Etc, "prompts", module) }

// ModulePrompt is one of a module's instructions files, by name.
func (l Layout) ModulePrompt(module, name string) string {
	return filepath.Join(l.ModulePrompts(module), name+".md")
}

// ProtectedAbilities holds root's manifests: servers that may be handed secrets,
// which run in a box that allows them, or remote servers.
func (l Layout) ProtectedAbilities() string { return filepath.Join(l.Etc, "abilities") }

// EtcSkills holds skills the owner installed.
func (l Layout) EtcSkills() string { return filepath.Join(l.Etc, "skills") }

// EtcBoxes holds the box folders that ship with Claw.
func (l Layout) EtcBoxes() string { return filepath.Join(l.Etc, "boxes") }

// ModuleEtc is a module's folder of what the owner sets for it by hand,
// such as the jobs the agent may not change. Claw only reads it.
func (l Layout) ModuleEtc(module string) string { return filepath.Join(l.Etc, module) }

// ModuleSettings is the settings file in a module's folder in /etc/claw,
// as a module reads it through its EtcDir (package settings).
func (l Layout) ModuleSettings(module string) string {
	return filepath.Join(l.ModuleEtc(module), SettingsFile)
}

// SettingsFile names a module's settings file in its folder.
const SettingsFile = "config.yaml"

// KernelSettings is the kernel's own settings file, in a folder of its
// own beside the modules': the limits that are not in config.yaml.
func (l Layout) KernelSettings() string { return filepath.Join(l.Etc, "kernel", SettingsFile) }

// --- /var/lib/claw: kernel state ----------------------------------------

func (l Layout) DBDir() string { return filepath.Join(l.State, "db") }

// DB returns the path of one database file, for example DB("core").
func (l Layout) DB(name string) string { return filepath.Join(l.DBDir(), name+".db") }

// ModulesDir holds one private folder per module.
func (l Layout) ModulesDir() string { return filepath.Join(l.State, "modules") }

// ModuleDir is a module's private folder: only the kernel and the module
// read it, and no instance ever sees it.
func (l Layout) ModuleDir(module string) string { return filepath.Join(l.ModulesDir(), module) }

// StateBoxes holds boxes and recipe steps added at runtime.
func (l Layout) StateBoxes() string { return filepath.Join(l.State, "boxes") }

// StateSkills holds skills installed at runtime.
func (l Layout) StateSkills() string { return filepath.Join(l.State, "skills") }

// BlockReceipts holds blocks/install's receipts, one per installed block:
// what it placed on the host. They are root's, not the kernel's: only
// blocks/install, blocks/uninstall and doctor, run as root, read them.
func (l Layout) BlockReceipts() string { return filepath.Join(l.State, "blocks") }

// BootstrapReceipt is bootstrap's receipt of Claw's own files in Etc:
// root's, like the blocks' receipts, in a folder of its own.
func (l Layout) BootstrapReceipt() string { return filepath.Join(l.State, "bootstrap", "installed") }

// SecretRequests holds the owner's pending secret setup requests, one
// file per secret (secrets.FileRequest). The folder is the kernel's, but
// whoever files a request owns its file, which says who asked: root (a
// block's installer, the owner) or the kernel (Claw). No instance sees it.
func (l Layout) SecretRequests() string { return filepath.Join(l.State, "secret-requests") }

// IncusConf is the Incus client configuration directory. It lives outside
// the workspace so the agent cannot plant aliases or remotes in it.
func (l Layout) IncusConf() string { return filepath.Join(l.State, "incus") }

// --- /home/claw/.claw: the workspace ---------------------------------

// Workspace is the root of everything the agent works with. The Claw
// user's home holds nothing else. Every instance sees it read-only, except
// what this layout gives a box to write: its own state and its own
// share folder.
func (l Layout) Workspace() string { return filepath.Join(l.Home, WorkspaceFolder) }

// Names of the folders that are the same in every workspace. The vm
// package, which knows the workspace only by its path, builds instances'
// mounts from them.
const (
	WorkspaceFolder = ".claw"
	StatesFolder    = "state"
	SharesFolder    = "share"
)

// ModulesWorkspace holds the modules' folders in the workspace.
func (l Layout) ModulesWorkspace() string { return filepath.Join(l.Workspace(), "modules") }

// ModuleWorkspace is a module's folder in the workspace, for what the agent
// may also read, such as memory's notes. Only the module writes it.
func (l Layout) ModuleWorkspace(module string) string {
	return filepath.Join(l.ModulesWorkspace(), module)
}

func (l Layout) TasksDir() string { return filepath.Join(l.Workspace(), "tasks") }

// Inbox is where a chat adapter saves the files the owner sends.
func (l Layout) Inbox() string { return filepath.Join(l.Workspace(), "inbox") }

func (l Layout) ArchiveDir() string { return filepath.Join(l.Workspace(), "archive") }

// TaskDir is the folder of one task; TaskIn and TaskOut are its two halves.
func (l Layout) TaskDir(taskID int64) string {
	return filepath.Join(l.TasksDir(), fmt.Sprint(taskID))
}
func (l Layout) TaskIn(taskID int64) string  { return filepath.Join(l.TaskDir(taskID), "in") }
func (l Layout) TaskOut(taskID int64) string { return filepath.Join(l.TaskDir(taskID), "out") }

// SharesDir holds the files boxes share on purpose: every instance
// reads all of it, and each writes only Share of its own box.
func (l Layout) SharesDir() string { return filepath.Join(l.Workspace(), SharesFolder) }

// Share is the one folder of SharesDir a box's instance may write.
func (l Layout) Share(box string) string { return filepath.Join(l.SharesDir(), box) }

// StatesDir holds every box's state. An instance sees only its own.
func (l Layout) StatesDir() string { return filepath.Join(l.Workspace(), StatesFolder) }

// BoxState is a box's whole work folder: the home of the
// instance's user, with its settings, logins, caches and temporary files,
// what its programs download or export, and its tasks' work folders. It
// survives a rebuild; only a rebuild with --reset-state empties it.
func (l Layout) BoxState(box string) string {
	return filepath.Join(l.StatesDir(), box)
}

// BoxWork is where a task's commands run in a box: the working
// folder of shell and of command-line tools, so relative paths keep
// working from one call to the next.
func (l Layout) BoxWork(box string, taskID int64) string {
	return filepath.Join(l.BoxState(box), "tasks", fmt.Sprint(taskID))
}

// Outbox is where the chat hub turns a message too long for chat into a
// file to attach.
func (l Layout) Outbox() string { return filepath.Join(l.Workspace(), ".outbox") }

// PluginFiles is where a plugin's own files are kept: in the workspace,
// because its servers, which run in an instance, read them.
func (l Layout) PluginFiles(name string) string {
	return filepath.Join(l.Workspace(), ".plugins", name)
}

// --- /run/claw ----------------------------------------------------------

func (l Layout) ControlSocket() string { return filepath.Join(l.Run, "control.sock") }

// --- workspace containment -------------------------------------------------

// InWorkspace resolves a path the agent supplied and reports an error unless
// it stays inside the workspace. Relative paths are taken from the workspace
// root. Symbolic links are resolved first, so a link cannot lead outside.
func (l Layout) InWorkspace(path string) (string, error) {
	return InFolder(l.Workspace(), path)
}

// InFolder resolves path as InWorkspace does, for the workspace root given.
func InFolder(root, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("path is empty")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	resolved, inside, err := Inside(root, path)
	if err != nil {
		return "", err
	}
	if !inside {
		return "", fmt.Errorf("path %s is outside the workspace %s", path, root)
	}
	return resolved, nil
}

// Inside resolves path, following symbolic links, and reports whether it
// stays inside folder, so neither ".." nor a link can lead out of it.
// A path that does not exist yet is checked through the part that does.
func Inside(folder, path string) (resolved string, inside bool, err error) {
	resolved, err = resolveExisting(filepath.Clean(path))
	if err != nil {
		return "", false, err
	}
	root, err := resolveExisting(filepath.Clean(folder))
	if err != nil {
		return "", false, err
	}
	return resolved, resolved == root || strings.HasPrefix(resolved, root+string(filepath.Separator)), nil
}

// resolveExisting resolves symbolic links in the longest existing prefix of
// path and re-attaches the part that does not exist yet, so that paths of
// files about to be created can be checked too.
func resolveExisting(path string) (string, error) {
	missing := ""
	current := path
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return path, nil
		}
		missing = filepath.Join(filepath.Base(current), missing)
		current = parent
	}
}

package abilities

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// InstallRequest asks for one ability to be installed.
//
// The kind is always stated, never guessed: a source that lacks what its
// kind needs is refused with the reason, not reinterpreted as another kind.
type InstallRequest struct {
	// Kind is store.CapPlugin, store.CapSkill or store.CapMCP.
	Kind string
	// Source is a path, a git URL (optionally "url#ref"), or for an MCP a
	// package reference: "npm:package[@version]" or "pypi:package[==version]".
	Source string
	// Archive, from the owner only, is the source itself, packed with
	// PackSource; Source then only says where it came from.
	Archive []byte
	// Content, for a skill, is the text of its SKILL.md, given instead of
	// a source; Files then holds its other files, by path relative to the
	// skill's folder. Name is required with it. See writeSkill.
	Content string
	Files   map[string]string
	// By is store.InstalledByOwner or store.InstalledByAgent. The agent
	// may only install from its workspace, and the registry keeps who
	// installed what.
	By string

	// Box is the box an MCP goes into. It is created
	// from a base image when it does not exist yet. For a skill, it is the
	// box whose skills the skill joins; without one the skill is
	// general.
	Box string
	// Internet gives a newly created box outside network access.
	Internet bool
	// BoxDescription is a newly created box's description: one
	// line on what its tools are for, its tool's description.
	BoxDescription string

	// The remaining fields describe an MCP server whose source is not one
	// of our manifests. Name defaults to the package or repository name.
	Name        string
	Description string
	// Command starts the server over stdio inside the box.
	Command string
	// Steps are shell commands, run as root, that install the server.
	Steps string

	// private says Source is already a copy in a folder only the kernel
	// can reach, so it is read in place instead of being copied again.
	private bool
	// spec, when set, is the box.yaml a box created for this
	// install starts from: an update puts back the one it had.
	spec *boxFile
}

// InstallReport says what an install did.
type InstallReport struct {
	Name    string
	Kind    string
	Box     string
	Version string
	// Parts lists what a plugin installed, as "kind name".
	Parts []string
	// Ignored lists parts of a plugin that Claw does not support.
	Ignored []string
	// Notes are things the owner should know, in plain words.
	Notes []string
}

// Summary renders the report as one short paragraph.
func (r InstallReport) Summary() string {
	text := fmt.Sprintf("Installed %s %s", r.Kind, r.Name)
	if r.Box != "" {
		text += " in the " + r.Box + " box"
	}
	if r.Version != "" {
		text += " (version " + r.Version + ")"
	}
	text += "."
	if len(r.Parts) > 0 {
		text += " Parts: " + strings.Join(r.Parts, ", ") + "."
	}
	if len(r.Ignored) > 0 {
		text += " Not supported and ignored: " + strings.Join(r.Ignored, ", ") + "."
	}
	for _, note := range r.Notes {
		text += " " + note
	}
	return text
}

// howToUse tells the task that installed something what changed for it.
// The tools a task started with stay its tools to the end, so a box
// it created is not among them: a worker, which starts fresh, has it.
func (r InstallReport) howToUse(newBox bool) string {
	hasMCP := r.Kind == store.CapMCP
	for _, part := range r.Parts {
		if kind, _, ok := strings.Cut(part, " "); ok && kind == store.CapMCP {
			hasMCP = true
		}
	}
	if !hasMCP || r.Box == "" {
		return ""
	}
	if newBox {
		return fmt.Sprintf("The %s box is new, so it is not among your tools: they stay as they were when this task began. "+
			"A worker starts with the tools as they are now, the %s box's included. Every task after this one has it too.", r.Box, r.Box)
	}
	return fmt.Sprintf("The %s box changed.", r.Box)
}

// Install is the one install function behind both ways in: the owner's
// `claw abilities add` and the agent's abilities.install. It can only ever write
// below /var/lib/claw, so neither path can reach the protected zone.
func (s *Service) Install(ctx context.Context, request InstallRequest) (InstallReport, error) {
	unlock := s.lockInstalls()
	defer unlock()
	if row, ok := s.agentsInstallOf(request); ok {
		return s.takeOver(ctx, row, request)
	}
	return s.install(ctx, request)
}

// agentsInstallOf finds what the agent installed that the owner is now
// installing: the same kind from the same source, or under the name the
// owner gives.
func (s *Service) agentsInstallOf(request InstallRequest) (store.Ability, bool) {
	if request.By != store.InstalledByOwner || s.core == nil {
		return store.Ability{}, false
	}
	rows, err := s.core.Abilities()
	if err != nil {
		return store.Ability{}, false
	}
	source := unpinned(strings.TrimSpace(request.Source))
	for _, row := range rows {
		if row.InstalledBy != store.InstalledByAgent || row.Parent != "" || row.Kind != request.Kind {
			continue
		}
		if unpinned(row.Source) == source || (request.Name != "" && row.Name == request.Name) {
			return row, true
		}
	}
	return store.Ability{}, false
}

// takeOver replaces the agent's install with the owner's own, so the
// record becomes the owner's and the effect classes in it count as the
// owner's word (effectOf). If the owner's install fails, the agent's is
// put back as it was.
func (s *Service) takeOver(ctx context.Context, row store.Ability, request InstallRequest) (InstallReport, error) {
	backup, err := s.backup(row)
	if err != nil {
		return InstallReport{}, err
	}
	defer backup.discard()
	if request.Box == "" {
		request.Box = row.Box
	}
	if request.Name == "" {
		request.Name = row.Name
	}
	request.spec = backup.spec(s, request.Box)
	if _, err := s.remove(ctx, row.Name); err != nil {
		return InstallReport{}, fmt.Errorf("replacing the agent's install of %s failed: %w", row.Name, err)
	}
	report, installErr := s.install(ctx, request)
	if installErr == nil {
		report.Notes = append(report.Notes, fmt.Sprintf("This replaces what the agent had installed as %s; it is now yours, and its effect classes count as you wrote them.", row.Name))
		return report, nil
	}
	if err := backup.restore(context.WithoutCancel(ctx), s); err != nil {
		return InstallReport{}, fmt.Errorf("your install failed (%v) and so did putting the agent's %s back: %w", installErr, row.Name, err)
	}
	return InstallReport{}, installErr
}

// installLocks holds one lock per service. Installs, updates and removals
// take it, so that the undo of one can never drop a box another has
// just put something in.
var installLocks sync.Map // *Service -> *sync.Mutex

func (s *Service) lockInstalls() func() {
	lock, _ := installLocks.LoadOrStore(s, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

// install is Install for a caller that holds the install lock.
func (s *Service) install(ctx context.Context, request InstallRequest) (InstallReport, error) {
	if request.By != store.InstalledByOwner && request.By != store.InstalledByAgent {
		return InstallReport{}, errors.New("the installer must be told who is installing: owner or agent")
	}
	request.Source = strings.TrimSpace(request.Source)
	if request.Content != "" || len(request.Files) > 0 {
		if request.Kind != store.CapSkill {
			return InstallReport{}, errors.New("content and files are the text of a skill: state kind skill, or give a source instead")
		}
		if request.Source != "" {
			return InstallReport{}, errors.New("give either a source or the skill's content, not both")
		}
		request.Source = textSource
	}
	if request.Source == "" {
		return InstallReport{}, errors.New("a source is required: a path, a git URL or a package")
	}
	if len(request.Archive) > 0 {
		return s.installUploaded(ctx, request)
	}
	s.Refresh(false)

	var report InstallReport
	var err error
	switch request.Kind {
	case store.CapSkill:
		if err := s.skillBoxUsable(request.Box); err != nil {
			return InstallReport{}, err
		}
		report, err = s.installSkill(ctx, request, "")
		if err == nil && request.Box != "" {
			if joinErr := s.joinBox(request.Box, report.Name); joinErr != nil {
				err = fmt.Errorf("%s was installed, but could not join the %s box's skills: %w", report.Name, request.Box, joinErr)
			} else {
				report.Box = request.Box
			}
		}
	case store.CapMCP:
		report, err = s.installMCP(ctx, request, "")
	case store.CapPlugin:
		report, err = s.installPlugin(ctx, request)
	default:
		return InstallReport{}, fmt.Errorf("unknown kind %q: state plugin, skill or mcp", request.Kind)
	}
	if err != nil {
		return InstallReport{}, err
	}
	s.Refresh(true)
	s.indexPending(ctx)
	return report, nil
}

// installUploaded installs a source the owner sent packed. It is unpacked
// into a private folder for the install, and the registry records where
// the owner took it from, not the folder it passed through.
func (s *Service) installUploaded(ctx context.Context, request InstallRequest) (InstallReport, error) {
	if request.By != store.InstalledByOwner {
		return InstallReport{}, errors.New("only the owner can install from an uploaded source")
	}
	staging, err := os.MkdirTemp(s.layout.State, "upload-")
	if err != nil {
		return InstallReport{}, err
	}
	defer os.RemoveAll(staging)
	root, err := unpackArchive(request.Archive, staging)
	if err != nil {
		return InstallReport{}, fmt.Errorf("the uploaded source could not be unpacked: %w", err)
	}

	original := request.Source
	request.Source, request.Archive, request.private = root, nil, true
	report, err := s.install(ctx, request)
	if err != nil {
		return InstallReport{}, err
	}
	for _, name := range append([]string{report.Name}, partNames(report.Parts)...) {
		if row, err := s.core.Ability(name); err == nil {
			row.Source = original
			s.core.PutAbility(row)
		}
	}
	return report, nil
}

// partNames returns the names in a plugin's parts, which read "kind name".
func partNames(parts []string) []string {
	names := make([]string, 0, len(parts))
	for _, part := range parts {
		if _, name, ok := strings.Cut(part, " "); ok {
			names = append(names, name)
		}
	}
	return names
}

// --- sources ----------------------------------------------------------------

// fetched is a source made available as a local path.
type fetched struct {
	// Path is a file or folder that only the kernel can reach.
	Path string
	// Version is the commit a git source was at, or "".
	Version string
	// cleanup removes the private copy.
	cleanup func()
}

var gitSource = regexp.MustCompile(`^(https?://|ssh://|git@|git://).+`)

// isGitSource reports whether a source is a repository address.
func isGitSource(source string) bool {
	return gitSource.MatchString(source)
}

// isManifestFile reports whether a source names an MCP manifest.
func isManifestFile(source string) bool {
	return strings.HasSuffix(source, ".yaml") || strings.HasSuffix(source, ".yml")
}

// isLocalPath reports whether a source of the given kind is a file or
// folder, rather than a repository, a package or the command of an MCP.
func isLocalPath(kind, source string) bool {
	if isGitSource(source) || strings.HasPrefix(source, "npm:") || strings.HasPrefix(source, "pypi:") {
		return false
	}
	return kind != store.CapMCP || isManifestFile(source)
}

// fetch makes a source available as a copy that only the kernel can reach.
//
// The agent controls its workspace, links included. So nothing is read from
// there in place: it is read through a root confined to the workspace and
// copied into a private folder first, and everything after looks only at
// the copy. A file swapped for a link between a check and a read can then
// lead nowhere but back into the workspace.
//
// A repository is cloned inside the shell box's instance, into the
// workspace (the only place the sandbox can write): the network access and
// the parsing of whatever the remote sends stay in the sandbox. The clone is
// then copied in the same way and deleted.
func (s *Service) fetch(ctx context.Context, request InstallRequest) (fetched, error) {
	if request.private {
		return fetched{Path: request.Source, cleanup: func() {}}, nil
	}
	if request.Content != "" || len(request.Files) > 0 {
		return s.writeSkill(request)
	}
	if !isGitSource(request.Source) {
		path := request.Source
		if request.By == store.InstalledByAgent {
			resolved, err := s.layout.InWorkspace(path)
			if err != nil {
				return fetched{}, err
			}
			path = resolved
		}
		copied, cleanup, err := s.privateCopy(path, filepath.Base(path))
		if err != nil {
			return fetched{}, fmt.Errorf("the source %s cannot be read: %w", request.Source, err)
		}
		return fetched{Path: copied, cleanup: cleanup}, nil
	}

	address, ref, _ := strings.Cut(request.Source, "#")
	// The clone is made in the shell box, which writes only its own
	// state, and read from there.
	clone := filepath.Join(s.layout.BoxState(s.config().ShellBox), ".cache", "install", randomName())
	defer s.removeConfined(clone)

	argv := []string{"git", "clone", "--quiet", "--depth", "1"}
	if ref != "" {
		argv = append(argv, "--branch", ref)
	}
	argv = append(argv, "--", address, clone)
	if err := s.shellCommand(ctx, argv, 10*time.Minute); err != nil {
		return fetched{}, fmt.Errorf("cloning %s: %w", address, err)
	}
	commit, err := s.shellOutput(ctx, []string{"git", "-C", clone, "rev-parse", "HEAD"})
	if err != nil {
		return fetched{}, err
	}
	// The copy is named after the repository, so that a skill without a
	// name in its SKILL.md is called what its folder is called.
	name := slugName(strings.TrimSuffix(filepath.Base(address), ".git"))
	if name == "" {
		name = "source"
	}
	copied, cleanup, err := s.privateCopy(clone, name)
	if err != nil {
		return fetched{}, fmt.Errorf("reading the clone of %s: %w", address, err)
	}
	return fetched{Path: copied, Version: strings.TrimSpace(commit), cleanup: cleanup}, nil
}

// textSource is the source recorded for a skill installed from its text.
const textSource = "text"

// writeSkill writes a skill given as text into a new private folder,
// named after the skill, so that it is installed like any folder: the
// same checks, the same replacement rule. Paths of its files must stay
// inside the folder; files in scripts/ are made runnable.
func (s *Service) writeSkill(request InstallRequest) (fetched, error) {
	if !ValidName(request.Name) {
		return fetched{}, fmt.Errorf("a skill given as text needs its name, the one in its %s: lower-case letters, digits and dashes", SkillFile)
	}
	if strings.TrimSpace(request.Content) == "" {
		return fetched{}, fmt.Errorf("content, the text of %s, is required with files", SkillFile)
	}
	files := map[string]string{SkillFile: request.Content}
	for name, text := range request.Files {
		clean := filepath.Clean(filepath.FromSlash(name))
		if !filepath.IsLocal(clean) || clean != filepath.FromSlash(name) || strings.ContainsRune(name, 0) {
			return fetched{}, fmt.Errorf("the file path %q must be relative to the skill's folder, without .., like scripts/convert.sh", name)
		}
		if clean == SkillFile {
			return fetched{}, fmt.Errorf("%s is the content, not one of the files", SkillFile)
		}
		files[clean] = text
	}

	staging, err := os.MkdirTemp(s.layout.State, "source-")
	if err != nil {
		return fetched{}, err
	}
	cleanup := func() { os.RemoveAll(staging) }
	if err := os.Mkdir(filepath.Join(staging, request.Name), 0o700); err != nil {
		cleanup()
		return fetched{}, err
	}
	// The folder is new and the kernel's alone; writing through a root
	// still keeps every file inside it, whatever its path says.
	root, err := os.OpenRoot(filepath.Join(staging, request.Name))
	if err != nil {
		cleanup()
		return fetched{}, err
	}
	defer root.Close()
	for name, text := range files {
		mode := os.FileMode(0o644)
		if strings.HasPrefix(name, "scripts"+string(filepath.Separator)) {
			mode = 0o755
		}
		if err := writeRootFile(root, name, text, mode); err != nil {
			cleanup()
			return fetched{}, fmt.Errorf("writing %s: %w", name, err)
		}
	}
	return fetched{Path: filepath.Join(staging, request.Name), cleanup: cleanup}, nil
}

// writeRootFile writes one new file below root, making its folders.
func writeRootFile(root *os.Root, name, text string, mode os.FileMode) error {
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(file, text); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// privateCopy copies a file or folder into a new folder below the state
// folder, under name, and returns the copy's path.
func (s *Service) privateCopy(path, name string) (string, func(), error) {
	staging, err := os.MkdirTemp(s.layout.State, "source-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(staging) }
	copied := filepath.Join(staging, name)
	if err := s.copyConfined(path, copied); err != nil {
		cleanup()
		return "", nil, err
	}
	return copied, cleanup, nil
}

// shellCommand runs a program in the shell box and fails on a
// non-zero exit status.
func (s *Service) shellCommand(ctx context.Context, argv []string, timeout time.Duration) error {
	_, err := s.shellRun(ctx, argv, timeout)
	return err
}

func (s *Service) shellOutput(ctx context.Context, argv []string) (string, error) {
	return s.shellRun(ctx, argv, time.Minute)
}

func (s *Service) shellRun(ctx context.Context, argv []string, timeout time.Duration) (string, error) {
	box := s.config().ShellBox
	if s.holdsSecrets(box) {
		return "", fmt.Errorf("the shell box %s runs servers that hold secrets, so no command runs there; set shell_box in config.yaml to another", box)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := s.ensureStateDir(box); err != nil {
		return "", err
	}
	output, err := s.instances.Exec(ctx, box, ExecRequest{Argv: argv, Env: s.instanceEnv(box), Dir: s.layout.BoxState(box)})
	if err != nil {
		return "", err
	}
	if output.ExitCode != 0 {
		return "", fmt.Errorf("%s failed: %s", argv[0], textutil.OneLine(string(output.Stderr)+string(output.Stdout), 400))
	}
	return string(output.Stdout), nil
}

func randomName() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

// --- skills -----------------------------------------------------------------

// installSkill installs a folder with SKILL.md at its root, or a loose
// markdown file of instructions, which is wrapped as a skill.
func (s *Service) installSkill(ctx context.Context, request InstallRequest, parent string) (InstallReport, error) {
	source, err := s.fetch(ctx, request)
	if err != nil {
		return InstallReport{}, err
	}
	defer source.cleanup()
	return s.installSkillAt(source, request, parent)
}

// installSkillAt installs a skill from a private copy, which it may move.
//
// A skill's name is the one in its SKILL.md (or its folder's), because that
// is the name it is found and loaded by. A name given with the request must
// agree with it; for a loose file, which has no SKILL.md yet, the given
// name is the one the wrapper writes.
func (s *Service) installSkillAt(source fetched, request InstallRequest, parent string) (InstallReport, error) {
	info, err := os.Lstat(source.Path)
	if err != nil {
		return InstallReport{}, err
	}
	if err := ensureDir(s.layout.StateSkills()); err != nil {
		return InstallReport{}, err
	}

	var skill *Skill
	finished := source.Path // the skill's folder, ready to be moved into place
	switch {
	case info.IsDir():
		if !fileExists(filepath.Join(source.Path, SkillFile)) {
			return InstallReport{}, fmt.Errorf("%s is not a skill: a skill is a folder with %s at its root (to install a plugin or an MCP, state that kind)", request.Source, SkillFile)
		}
		skill, err = LoadSkill(source.Path)
	case strings.EqualFold(filepath.Ext(source.Path), ".md"):
		markdown := source.Path
		if request.Name != "" {
			if !ValidName(request.Name) {
				return InstallReport{}, fmt.Errorf("%q is not a valid name: use lower-case letters, digits and dashes", request.Name)
			}
			// The wrapper names the skill after its file.
			markdown = filepath.Join(filepath.Dir(source.Path), request.Name+".md")
			if err := os.Rename(source.Path, markdown); err != nil {
				return InstallReport{}, err
			}
		}
		finished = filepath.Join(s.layout.StateSkills(), ".staging-"+randomName())
		defer os.RemoveAll(finished)
		if err := ensureDir(finished); err != nil {
			return InstallReport{}, err
		}
		skill, err = WrapLooseSkill(markdown, finished)
	default:
		return InstallReport{}, fmt.Errorf("%s is not a skill: give a folder with %s or a .md file of instructions", request.Source, SkillFile)
	}
	if err != nil {
		return InstallReport{}, err
	}
	if request.Name != "" && request.Name != skill.Name && request.Content != "" {
		return InstallReport{}, fmt.Errorf("the skill is named %q in its %s, not %q: give the same name in both", skill.Name, SkillFile, request.Name)
	}
	if request.Name != "" && request.Name != skill.Name {
		return InstallReport{}, fmt.Errorf("the skill is named %q in its %s, not %q: leave the name out, or change the name in %s first",
			skill.Name, SkillFile, request.Name, SkillFile)
	}
	place := func() error {
		target := filepath.Join(s.layout.StateSkills(), skill.Name)
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		if err := os.Rename(finished, target); err != nil {
			return err
		}
		return s.register(skill.Name, store.CapSkill, request, source.Version, "", parent)
	}
	report := InstallReport{Name: skill.Name, Kind: store.CapSkill, Version: source.Version}

	if row, ok := s.agentsOwnSkill(skill.Name); ok && request.By == store.InstalledByAgent && parent == "" {
		// A pin says "keep this as it is", for a replacement as for an update.
		if row.Pinned {
			return InstallReport{}, fmt.Errorf("%s is pinned, so it is kept as it is and was not replaced; to change it, the owner unpins it first (sudo claw abilities unpin %s, or abilities.pin with pinned false when they ask for it)", row.Name, row.Name)
		}
		if err := s.replaceSkill(row, source.Version, place); err != nil {
			return InstallReport{}, err
		}
		report.Notes = append(report.Notes, fmt.Sprintf("This replaces the %s skill you had installed.", skill.Name))
		return report, nil
	}
	if err := s.nameIsFree(skill.Name, store.CapSkill, parent); err != nil {
		return InstallReport{}, err
	}
	if err := place(); err != nil {
		return InstallReport{}, err
	}
	return report, nil
}

// agentsOwnSkill finds the skill the agent itself installed under name.
// Another install of the agent's under that name replaces it: that is how
// it improves a skill it wrote, whose folder in a task was only ever
// temporary. What the owner installed or Claw ships keeps its name.
func (s *Service) agentsOwnSkill(name string) (store.Ability, bool) {
	if s.core == nil {
		return store.Ability{}, false
	}
	row, err := s.core.Ability(name)
	if err != nil || row.Kind != store.CapSkill || row.InstalledBy != store.InstalledByAgent || row.Parent != "" {
		return store.Ability{}, false
	}
	return row, true
}

// replaceSkill puts a new version of an installed skill in place of the
// old one, keeping its history. If that fails, the old one is put back as
// it was.
func (s *Service) replaceSkill(row store.Ability, version string, place func() error) error {
	backup, err := s.backup(row)
	if err != nil {
		return err
	}
	defer backup.discard()
	placeErr := place()
	if placeErr == nil {
		s.restoreRegistry(row, version)
		return nil
	}
	// A skill lives in no box, so putting it back rebuilds nothing
	// and needs no task's context.
	if err := backup.restore(context.Background(), s); err != nil {
		return fmt.Errorf("installing the new %s failed (%v) and so did putting the previous one back: %w", row.Name, placeErr, err)
	}
	return fmt.Errorf("installing the new %s failed, so the previous one stays: %w", row.Name, placeErr)
}

// skillBoxUsable refuses a box a skill cannot join: one that
// does not exist, or one whose runtime folder is ignored because it holds
// secrets.
func (s *Service) skillBoxUsable(name string) error {
	if name == "" {
		return nil
	}
	if _, ok := s.box(name); !ok {
		return fmt.Errorf("there is no box %q for the skill to join; name an existing box, or leave box out for a general skill", name)
	}
	if s.holdsSecrets(name) {
		return fmt.Errorf("the %s box holds secrets, so nothing installed at runtime joins it; leave box out for a general skill", name)
	}
	return nil
}

// joinBox adds a skill to a box's skills, in the box's
// runtime folder: root's description and skills stay as they are.
func (s *Service) joinBox(box, skill string) error {
	path := filepath.Join(s.runtimeBoxDir(box), BoxFile)
	data, err := os.ReadFile(path)
	var encoded []byte
	switch {
	case err == nil:
		spec, contract, err := ParseBoxFile(data)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if slices.Contains(contract.Skills, skill) {
			return nil
		}
		contract.Skills = append(contract.Skills, skill)
		if encoded, err = encodeBoxFile(spec, contract); err != nil {
			return err
		}
	case errors.Is(err, fs.ErrNotExist):
		// A box of root's with nothing installed at runtime yet: the
		// runtime file holds the skill alone, and root's spec stands.
		if encoded, err = yaml.Marshal(Contract{Skills: []string{skill}}); err != nil {
			return err
		}
	default:
		return err
	}
	if err := writeFileIn(path, encoded, 0o644); err != nil {
		return err
	}
	s.Refresh(true)
	return nil
}

// --- names ------------------------------------------------------------------

// nameIsFree refuses a name that is already taken by something that is not
// part of the same plugin: an installed ability, a built-in (switched
// on or off), a manifest the owner put under /etc/claw, or a skill.
// (The agent's install of a skill it installed before replaces it, and
// never gets here: see agentsOwnSkill.) What is installed at runtime never takes
// over a name; the owner replaces a built-in with a protected ability.
func (s *Service) nameIsFree(name, kind, parent string) error {
	if !ValidName(name) {
		return fmt.Errorf("%q is not a valid name: use lower-case letters, digits and dashes", name)
	}
	if existing, err := s.core.Ability(name); err == nil && (parent == "" || existing.Parent != parent) {
		return fmt.Errorf("%q is already installed (%s); remove it first or update it", name, existing.Kind)
	}
	another := renameHint(kind, parent)
	if s.reserved(name) {
		return fmt.Errorf("%q is the name of an ability built into Claw; %s. Only the owner can replace a built-in, with a protected ability in /etc/claw/abilities", name, another)
	}
	if manifest, taken := s.manifest(name); taken {
		where := "in the " + manifest.Box + " box"
		if manifest.Zone == ZoneProtected {
			where = "among the owner's protected abilities"
		}
		return fmt.Errorf("an ability named %q already exists %s; %s", name, where, another)
	}
	s.mu.RLock()
	_, taken := s.snapshot.Skills[name]
	s.mu.RUnlock()
	if taken {
		return fmt.Errorf("a skill named %q already exists; %s", name, another)
	}
	return nil
}

// reserved reports whether a name belongs to a built-in: one that is
// registered, or one that config.yaml switches on or off.
func (s *Service) reserved(name string) bool {
	if _, ok := s.builtin(name); ok {
		return true
	}
	_, switched := s.config().Features[name]
	return switched
}

// renameHint tells the installer how to give an ability another name.
func renameHint(kind, parent string) string {
	switch {
	case parent != "":
		return "choose another name: rename it inside the plugin"
	case kind == store.CapSkill:
		return "choose another name: change name in its SKILL.md (for a loose .md file, pass name)"
	case kind == store.CapPlugin:
		return "choose another name: change name in its plugin.json"
	}
	return "choose another name: pass name (or, for a manifest, change name in it)"
}

func (s *Service) register(name, kind string, request InstallRequest, version, box, parent string) error {
	return s.core.PutAbility(store.Ability{
		Name:        name,
		Kind:        kind,
		Source:      request.Source,
		Version:     version,
		InstalledBy: request.By,
		Box:         box,
		Parent:      parent,
		Enabled:     true,
	})
}

// --- copying ----------------------------------------------------------------

// confine opens a root that path lies in and returns path relative to it:
// the workspace for a path inside it, the state folder for the kernel's own
// files, else the path's parent. Nothing read or written through the root
// can leave it, whatever links are swapped in meanwhile. shared reports
// that the path is in the workspace, which the instances read too.
func (s *Service) confine(path string) (root *os.Root, relative string, shared bool, err error) {
	path = filepath.Clean(path)
	for _, base := range []string{s.layout.Workspace(), s.layout.State} {
		candidates := []string{filepath.Clean(base)}
		if resolved, err := filepath.EvalSymlinks(base); err == nil && resolved != candidates[0] {
			candidates = append(candidates, resolved)
		}
		for _, candidate := range candidates {
			inside, err := filepath.Rel(candidate, path)
			if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
				continue
			}
			root, err := os.OpenRoot(candidate)
			return root, inside, base == s.layout.Workspace(), err
		}
	}
	root, err = os.OpenRoot(filepath.Dir(path))
	return root, filepath.Base(path), false, err
}

// copyConfined copies a file or folder. Both sides are reached through
// confine. Symbolic links are refused: a link in an installed skill could
// point anywhere. Folders the copy creates are private (mode 700) unless
// they are in the workspace, where the instances must read them.
func (s *Service) copyConfined(from, to string) error {
	src, srcPath, _, err := s.confine(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, dstPath, shared, err := s.confine(to)
	if err != nil {
		return err
	}
	defer dst.Close()
	dirMode := os.FileMode(0o700)
	if shared {
		dirMode = 0o755
	}

	info, err := src.Lstat(srcPath)
	switch {
	case err != nil:
		return err
	case info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link, which cannot be installed", from)
	case info.Mode().IsRegular():
		if err := dst.MkdirAll(filepath.Dir(dstPath), dirMode); err != nil {
			return err
		}
		return copyFileConfined(src, srcPath, dst, dstPath)
	case !info.IsDir():
		return fmt.Errorf("%s is neither a file nor a folder", from)
	}

	return fs.WalkDir(src.FS(), filepath.ToSlash(srcPath), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(srcPath, filepath.FromSlash(name))
		if err != nil {
			return err
		}
		target := filepath.Join(dstPath, relative)
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symbolic link, which cannot be installed", relative)
		case entry.IsDir():
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return dst.MkdirAll(target, dirMode)
		case entry.Type().IsRegular():
			return copyFileConfined(src, filepath.FromSlash(name), dst, target)
		}
		return nil // sockets, devices and pipes are no part of a source
	})
}

// copyFileConfined copies one plain file between two roots. The file is
// checked after it is opened, so a pipe or device swapped in for it is
// refused rather than read (and opening it does not wait for a writer).
func copyFileConfined(src *os.Root, from string, dst *os.Root, to string) error {
	in, err := src.OpenFile(from, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a plain file", from)
	}
	mode := os.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		mode = 0o755 // keep scripts runnable
	}
	out, err := dst.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// removeConfined deletes a file or folder through confine, so that a link
// swapped into its path cannot make it delete something else.
func (s *Service) removeConfined(path string) error {
	root, relative, _, err := s.confine(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if relative == "." {
		return fmt.Errorf("refusing to delete %s itself", path)
	}
	return root.RemoveAll(relative)
}

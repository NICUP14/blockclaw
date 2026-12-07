// Installing an MCP server into a box: from a manifest, a
// package (npm, PyPI), a repository or a command; with its install steps
// added to the box's recipe, a smoke test, and effect classes proposed
// from the server's own hints.

package abilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// runtimeBoxDir is where a box's runtime additions live.
func (s *Service) runtimeBoxDir(box string) string {
	return filepath.Join(s.layout.StateBoxes(), box)
}

func (s *Service) stepPath(box, name string) string {
	return filepath.Join(s.runtimeBoxDir(box), RecipeSteps, name+".sh")
}

func (s *Service) manifestPath(box, name string) string {
	return filepath.Join(s.runtimeBoxDir(box), name+".yaml")
}

// mcpPlan is an MCP install worked out from a request, before anything is
// written.
type mcpPlan struct {
	manifest *Manifest
	steps    string
	version  string
	// needsEffects says the effect classes still have to be proposed from
	// what the server reports about its tools.
	needsEffects bool
	// pin, for a package or a repository, finds out which version the
	// steps installed and returns it with steps that install exactly it.
	pin func(ctx context.Context, run runner) (version, steps string, err error)
}

// runner runs a command as root in the box being installed into and
// returns what it printed.
type runner func(ctx context.Context, argv ...string) (string, error)

// installMCP installs one MCP server into a box: it adds the install
// steps to the box's recipe, runs them, smoke-tests the server and
// only then registers it. A failed install leaves the box rebuilt
// without it.
func (s *Service) installMCP(ctx context.Context, request InstallRequest, parent string) (InstallReport, error) {
	plan, err := s.planMCP(ctx, request)
	if err != nil {
		return InstallReport{}, err
	}
	name, box := plan.manifest.Name, plan.manifest.Box
	if err := s.nameIsFree(name, store.CapMCP, parent); err != nil {
		return InstallReport{}, err
	}
	if err := inBox(plan.manifest); err != nil {
		return InstallReport{}, err
	}

	isNewBox, err := s.prepareBox(box, request.Internet, request.BoxDescription, request.spec)
	if err != nil {
		return InstallReport{}, err
	}

	// From here on every failure must undo what was written, even when the
	// task that asked is cancelled: a half-done install left behind would
	// break the box for everyone.
	undo := func(cause error) (InstallReport, error) {
		ctx := context.WithoutCancel(ctx)
		s.disconnect(name)
		os.Remove(s.stepPath(box, name))
		os.Remove(s.manifestPath(box, name))
		s.Refresh(true)
		var cleanupErr error
		if isNewBox {
			cleanupErr = s.dropBox(ctx, box)
		} else if plan.steps != "" {
			cleanupErr = s.Rebuild(ctx, box, false)
		}
		s.Refresh(true)
		if cleanupErr != nil {
			return InstallReport{}, fmt.Errorf("%w (and cleaning up the %s box failed: %v)", cause, box, cleanupErr)
		}
		return InstallReport{}, cause
	}

	if plan.steps != "" {
		if err := writeFileIn(s.stepPath(box, name), []byte(plan.steps), 0o644); err != nil {
			return undo(err)
		}
	}
	s.Refresh(true)
	if err := s.applySteps(ctx, box, isNewBox, name, plan.steps); err != nil {
		return undo(fmt.Errorf("the install steps failed: %w", err))
	}
	if plan.pin != nil {
		// The recipe step is rewritten to install exactly what was just
		// installed, so a rebuild, or putting this version back after a
		// failed update, gets the same version.
		version, steps, err := plan.pin(ctx, s.runIn(box))
		if err != nil {
			return undo(fmt.Errorf("could not tell which version was installed, so it cannot be pinned: %w", err))
		}
		plan.version, plan.steps = version, steps
		if err := writeFileIn(s.stepPath(box, name), []byte(steps), 0o644); err != nil {
			return undo(err)
		}
		// The instance holds exactly what the pinned step installs, so
		// its mark follows the step instead of asking for a rebuild.
		s.Refresh(true)
		if err := s.remark(ctx, box); err != nil {
			return undo(err)
		}
	}

	tools, err := s.smokeTest(ctx, plan.manifest)
	if err != nil {
		s.report(contract.Problem{
			Kind: "tool-failure", Where: name, TaskID: guard.OriginFrom(ctx).TaskID,
			Summary:  fmt.Sprintf("the smoke test of %s failed during install", name),
			Evidence: s.redact(err.Error()),
		})
		return undo(fmt.Errorf("the smoke test failed, so %s was not installed: %w", name, err))
	}
	if plan.needsEffects {
		plan.manifest.Effects = proposeEffects(tools)
	}

	encoded, err := plan.manifest.Encode()
	if err != nil {
		return undo(err)
	}
	if err := writeFileIn(s.manifestPath(box, name), encoded, 0o644); err != nil {
		return undo(err)
	}
	if err := s.register(name, store.CapMCP, request, plan.version, box, parent); err != nil {
		return undo(err)
	}

	report := InstallReport{Name: name, Kind: store.CapMCP, Box: box, Version: plan.version}
	if plan.needsEffects {
		report.Notes = append(report.Notes, fmt.Sprintf(
			"Effect classes were proposed from the server's own hints (%s). Only the owner can change them, "+
				"in the manifest %s (`sudo claw abilities info %s` shows them).",
			describeEffects(plan.manifest.Effects), s.manifestPath(box, name), name))
	}
	return report, nil
}

// planMCP works out the manifest, install steps and version of a request.
func (s *Service) planMCP(ctx context.Context, request InstallRequest) (*mcpPlan, error) {
	if request.Box == "" {
		return nil, errors.New("an MCP needs a box: name an existing one, or a new one to create")
	}
	if !ValidName(request.Box) {
		return nil, fmt.Errorf("%q is not a valid box name", request.Box)
	}
	if s.holdsSecrets(request.Box) {
		return nil, fmt.Errorf("the %s box runs servers that hold secrets, so nothing is installed into it at runtime; choose another box", request.Box)
	}

	switch {
	case strings.HasPrefix(request.Source, "npm:"):
		return planPackage(request, strings.TrimPrefix(request.Source, "npm:"), npmPackages)
	case strings.HasPrefix(request.Source, "pypi:"):
		return planPackage(request, strings.TrimPrefix(request.Source, "pypi:"), pypiPackages)
	case isGitSource(request.Source):
		return planRepository(request)
	}

	// Otherwise the source must be one of our manifests.
	if !isManifestFile(request.Source) {
		if request.Command != "" {
			return planCommand(request)
		}
		return nil, fmt.Errorf("%s is not an MCP source: give a manifest (.yaml), npm:package, pypi:package, a git URL, or a command", request.Source)
	}
	source, err := s.fetch(ctx, request)
	if err != nil {
		return nil, err
	}
	defer source.cleanup()
	data, err := os.ReadFile(source.Path)
	if err != nil {
		return nil, err
	}
	manifest, err := ParseManifest(data, ZoneBox, request.Box)
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid manifest: %w", request.Source, err)
	}
	// A manifest that declares no effects gets them proposed from what the
	// server reports, like any other server installed without a manifest.
	undeclared := manifest.Effects.Default == "" && len(manifest.Effects.Tools) == 0
	return &mcpPlan{manifest: manifest, steps: withGiven("", request.Steps), needsEffects: undeclared}, nil
}

// givenMarker separates the steps Claw works out from a package or a
// repository from those given at install. Update works the first part out
// again, for the new version, and keeps the second.
const givenMarker = "# given at install; an update keeps the lines below\n"

// withGiven returns the step file for generated steps followed by those
// given at install.
func withGiven(generated, given string) string {
	if strings.TrimSpace(given) == "" {
		return generated
	}
	if !strings.HasSuffix(given, "\n") {
		given += "\n"
	}
	return generated + givenMarker + given
}

// givenSteps returns the steps that were given at install, from a step file.
func givenSteps(steps string) string {
	_, given, _ := strings.Cut(steps, givenMarker)
	return given
}

// installRoot is where a server installed from a package or repository
// lives inside its box's instance.
func installRoot(name string) string { return "/opt/mcp/" + name }

// packageKind is what differs between the package registries.
//
// Only the server's own package is pinned: its dependencies are resolved
// by npm or pip at each build. Install scripts stay on, because servers
// with native parts need them; they run inside the box's instance,
// which holds no secret and is rebuilt from its recipe.
type packageKind struct {
	// mark separates a package from its version in a source.
	mark string
	// steps installs a package, at version or else the newest.
	steps func(name, pkg, version string) string
	// command starts the installed server.
	command func(name, pkg string) (string, []string)
	// installed prints what the installed version is, and version reads
	// the version from what it printed.
	installed func(name, pkg string) []string
	version   func(printed string) string
	// program, when set, reads from the same output which program starts
	// the installed server, and replaces command's guess with it.
	program func(name, pkg, printed string) (string, error)
}

var npmPackages = packageKind{
	mark: "@",
	steps: func(name, pkg, version string) string {
		if version == "" {
			version = "latest"
		}
		return fmt.Sprintf("command -v npm >/dev/null || (apt-get update && apt-get install --yes --no-install-recommends nodejs npm)\n"+
			"npm install --prefix %s --no-audit --no-fund %s\n", shellQuote(installRoot(name)), shellQuote(pkg+"@"+version))
	},
	// The server's program is started where npm linked it, not through
	// npm exec: npm exec finds a package's programs only from the folder
	// it runs in, whatever --prefix says, and the server runs elsewhere.
	// Until the package is installed, its program is guessed from its
	// name, as npm names a single program.
	command: func(name, pkg string) (string, []string) {
		return npmProgram(name, unscoped(pkg)), nil
	},
	installed: func(name, pkg string) []string {
		return []string{"cat", installRoot(name) + "/node_modules/" + pkg + "/package.json"}
	},
	version: func(printed string) string {
		var metadata struct {
			Version string `json:"version"`
		}
		json.Unmarshal([]byte(printed), &metadata)
		return metadata.Version
	},
	program: func(name, pkg, printed string) (string, error) {
		var metadata struct {
			Bin json.RawMessage `json:"bin"`
		}
		if err := json.Unmarshal([]byte(printed), &metadata); err != nil {
			return "", fmt.Errorf("reading the package.json of %s: %w", pkg, err)
		}
		var single string
		if json.Unmarshal(metadata.Bin, &single) == nil && single != "" {
			return npmProgram(name, unscoped(pkg)), nil
		}
		var programs map[string]string
		json.Unmarshal(metadata.Bin, &programs)
		names := slices.Sorted(maps.Keys(programs))
		switch {
		case len(names) == 1:
			return npmProgram(name, names[0]), nil
		case slices.Contains(names, unscoped(pkg)):
			return npmProgram(name, unscoped(pkg)), nil
		case len(names) == 0:
			return "", fmt.Errorf("%s has no program to start; give command", pkg)
		}
		return "", fmt.Errorf("%s has several programs (%s); give command: %s with the one that starts the server",
			pkg, strings.Join(names, ", "), npmProgram(name, "<program>"))
	},
}

// npmProgram is where npm links a program of a package installed for the
// server name.
func npmProgram(name, program string) string {
	return installRoot(name) + "/node_modules/.bin/" + program
}

// unscoped is an npm package's name without its scope.
func unscoped(pkg string) string { return pkg[strings.LastIndex(pkg, "/")+1:] }

var pypiPackages = packageKind{
	mark: "==",
	steps: func(name, pkg, version string) string {
		spec := pkg
		if version != "" {
			spec += "==" + version
		}
		// A box may have python3 without what venv needs (Debian
		// splits ensurepip off), so that is what is checked for.
		return fmt.Sprintf("python3 -c 'import ensurepip' 2>/dev/null || (apt-get update && apt-get install --yes --no-install-recommends python3 python3-venv)\n"+
			"python3 -m venv %[1]s\n%[1]s/bin/pip install --quiet %[2]s\n", shellQuote(installRoot(name)), shellQuote(spec))
	},
	command: func(name, pkg string) (string, []string) {
		return installRoot(name) + "/bin/" + pkg, nil
	},
	installed: func(name, pkg string) []string {
		return []string{installRoot(name) + "/bin/pip", "show", pkg}
	},
	version: func(printed string) string {
		for _, line := range strings.Split(printed, "\n") {
			if value, ok := strings.CutPrefix(line, "Version:"); ok {
				return strings.TrimSpace(value)
			}
		}
		return ""
	},
}

// validPackage is the shape of an npm or PyPI package name, scope included.
var validPackage = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[A-Za-z0-9][A-Za-z0-9._-]*$`)

var validVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// validCommit is a full git object name.
var validCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// planPackage plans an install from a package registry. The version asked
// for may be a range or missing; pin turns it into the exact one installed.
func planPackage(request InstallRequest, reference string, kind packageKind) (*mcpPlan, error) {
	pkg, version := reference, ""
	// A scoped npm package starts with "@", so look for the version mark
	// after the first character.
	if at := strings.LastIndex(reference[min(1, len(reference)):], kind.mark); at >= 0 {
		pkg, version = reference[:at+1], reference[at+1+len(kind.mark):]
	}
	if !validPackage.MatchString(pkg) || (version != "" && !validVersion.MatchString(version)) {
		return nil, fmt.Errorf("%q is not a package reference", request.Source)
	}

	name := request.Name
	if name == "" {
		name = slugName(unscoped(pkg))
	}
	manifest, err := draftManifest(request, name)
	if err != nil {
		return nil, err
	}
	manifest.Transport.Command, manifest.Transport.Args = kind.command(name, pkg)
	if request.Command != "" {
		manifest.Transport.Command, manifest.Transport.Args = splitCommand(request.Command)
	}
	pin := func(ctx context.Context, run runner) (string, string, error) {
		printed, err := run(ctx, kind.installed(name, pkg)...)
		if err != nil {
			return "", "", err
		}
		exact := kind.version(printed)
		if !validVersion.MatchString(exact) {
			return "", "", fmt.Errorf("%s did not report the version of %s", strings.Join(kind.installed(name, pkg), " "), pkg)
		}
		if kind.program != nil && request.Command == "" {
			program, err := kind.program(name, pkg, printed)
			if err != nil {
				return "", "", err
			}
			manifest.Transport.Command, manifest.Transport.Args = program, nil
		}
		return exact, withGiven(kind.steps(name, pkg, exact), request.Steps), nil
	}
	return &mcpPlan{manifest: manifest, steps: withGiven(kind.steps(name, pkg, version), request.Steps), version: version,
		needsEffects: true, pin: pin}, nil
}

// repositorySteps clones a repository into the instance and checks out a
// ref (a branch, tag or commit), or stays on the default branch.
func repositorySteps(root, address, ref string) string {
	steps := "command -v git >/dev/null || (apt-get update && apt-get install --yes --no-install-recommends git ca-certificates)\n" +
		fmt.Sprintf("rm -rf %[1]s\ngit clone --quiet %[2]s %[1]s\n", shellQuote(root), shellQuote(address))
	if ref != "" {
		steps += fmt.Sprintf("git -C %s checkout --quiet %s\n", shellQuote(root), shellQuote(ref))
	}
	return steps + fmt.Sprintf("cd %s\n", shellQuote(root))
}

// planRepository plans an install from a git repository: it is cloned into
// the instance by the recipe step itself, and pin fixes the step to the
// commit that was checked out, so a rebuild repeats it exactly.
func planRepository(request InstallRequest) (*mcpPlan, error) {
	if request.Command == "" {
		return nil, errors.New("an MCP installed from a repository needs command: how to start the server once the steps have run")
	}
	address, ref, _ := strings.Cut(request.Source, "#")
	name := request.Name
	if name == "" {
		name = slugName(strings.TrimSuffix(filepath.Base(address), ".git"))
	}
	manifest, err := draftManifest(request, name)
	if err != nil {
		return nil, err
	}
	manifest.Transport.Command, manifest.Transport.Args = splitCommand(request.Command)

	root := installRoot(name)
	pin := func(ctx context.Context, run runner) (string, string, error) {
		printed, err := run(ctx, "git", "-C", root, "rev-parse", "HEAD")
		if err != nil {
			return "", "", err
		}
		commit := strings.TrimSpace(printed)
		if !validCommit.MatchString(commit) {
			return "", "", fmt.Errorf("git rev-parse printed %q, not a commit", textutil.OneLine(commit, 80))
		}
		return commit, withGiven(repositorySteps(root, address, commit), request.Steps), nil
	}
	return &mcpPlan{manifest: manifest, steps: withGiven(repositorySteps(root, address, ref), request.Steps), version: ref,
		needsEffects: true, pin: pin}, nil
}

// planCommand plans an install of a server that is started by a command,
// with whatever steps the caller gives.
func planCommand(request InstallRequest) (*mcpPlan, error) {
	if request.Name == "" {
		return nil, errors.New("an MCP given as a command needs a name")
	}
	manifest, err := draftManifest(request, request.Name)
	if err != nil {
		return nil, err
	}
	manifest.Transport.Command, manifest.Transport.Args = splitCommand(request.Command)
	return &mcpPlan{manifest: manifest, steps: withGiven("", request.Steps), needsEffects: true}, nil
}

func draftManifest(request InstallRequest, name string) (*Manifest, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("cannot use %q as an ability name; pass name explicitly", name)
	}
	description := textutil.OneLine(request.Description, 160)
	if description == "" {
		description = "Tools from " + request.Source
	}
	return &Manifest{
		Name:        name,
		Description: description,
		Transport:   Transport{Kind: TransportStdio},
		Zone:        ZoneBox,
		Box:         request.Box,
	}, nil
}

// splitCommand splits a command line on spaces. Arguments that need spaces
// inside them belong in a manifest, not in a one-line command.
func splitCommand(line string) (string, []string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], fields[1:]
}

// shellQuote quotes a value for a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// inBox refuses an http server, installed at runtime, that its own
// box's instance does not serve. The kernel connects from the host,
// so any other address would be reached outside every sandbox.
func inBox(manifest *Manifest) error {
	if manifest.Transport.Kind != TransportHTTP {
		return nil
	}
	if parsed, err := url.Parse(manifest.Transport.URL); err == nil && parsed.Hostname() == manifest.Box {
		return nil
	}
	return fmt.Errorf("%s is at %s, which is not the %s box's instance: a server installed into a box must be served there, "+
		"with the box's name as the host (http://%s:<port>/...). Remote servers belong in a protected ability the owner adds",
		manifest.Name, manifest.Transport.URL, manifest.Box, manifest.Box)
}

// runIn returns a runner for commands in a box.
func (s *Service) runIn(box string) runner {
	return func(ctx context.Context, argv ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		output, err := s.instances.Exec(ctx, box, ExecRequest{Root: true, Argv: argv})
		if err != nil {
			return "", err
		}
		if output.ExitCode != 0 {
			return "", fmt.Errorf("%s failed: %s", argv[0], textutil.OneLine(string(output.Stderr)+string(output.Stdout), 400))
		}
		return string(output.Stdout), nil
	}
}

// prepareBox makes sure a box folder exists for an install and
// reports whether it had to be created. A new one starts from given when
// set, else from the base image with internet and the description as
// asked. A new box may not take a built-in's name: both would be a
// tool of that name.
func (s *Service) prepareBox(name string, internet bool, description string, given *boxFile) (created bool, err error) {
	if _, exists := s.box(name); exists {
		return false, nil
	}
	if s.reserved(name) {
		return false, fmt.Errorf("%q is the name of an ability built into Claw; choose another name for the box", name)
	}
	file := boxFile{InstanceSpec: DefaultInstanceSpec(), Contract: Contract{Description: textutil.OneLine(description, 0)}}
	file.Internet = internet
	if given != nil {
		file = *given
	}
	encoded, err := encodeBoxFile(file.InstanceSpec, file.Contract)
	if err != nil {
		return false, err
	}
	if err := writeFileIn(filepath.Join(s.runtimeBoxDir(name), BoxFile), encoded, 0o644); err != nil {
		return false, err
	}
	s.Refresh(true)
	return true, nil
}

// applySteps brings a box's instance up to date with a new recipe
// step: a new box is built whole, an existing one runs just the new
// step, with outside network access switched on for its duration.
func (s *Service) applySteps(ctx context.Context, name string, isNew bool, ability, steps string) error {
	box, ok := s.box(name)
	if !ok {
		return fmt.Errorf("the %s box disappeared during the install", name)
	}
	if isNew || steps == "" {
		return s.ensureBox(ctx, box)
	}
	// The instance is checked against the box as it was before this
	// install, whose new step is then run in place and marked: adding a
	// ability does not rebuild everything else in its box.
	before := *box
	before.Steps = slices.DeleteFunc(slices.Clone(box.Steps), func(path string) bool { return path == s.stepPath(name, ability) })
	if err := s.ensureBox(ctx, &before); err != nil {
		return err
	}

	unlock := boxLocks.lock(name)
	defer unlock()
	s.setBuilding(name, true)
	defer s.setBuilding(name, false)

	if !box.Spec.Internet {
		if err := s.instances.SetInternet(ctx, name, true); err != nil {
			return err
		}
		defer func() {
			if err := s.instances.SetInternet(context.WithoutCancel(ctx), name, false); err != nil {
				s.logger.Error("could not take the box back off the internet", "box", name, "error", err)
			}
		}()
	}
	if err := s.runScript(ctx, name, "install steps for "+ability, steps); err != nil {
		return err
	}
	return s.markBuilt(ctx, box)
}

// remark writes the built mark of a box again, for a change to its
// steps that the instance already holds.
func (s *Service) remark(ctx context.Context, name string) error {
	box, ok := s.box(name)
	if !ok {
		return fmt.Errorf("the %s box disappeared during the install", name)
	}
	unlock := boxLocks.lock(name)
	defer unlock()
	return s.markBuilt(ctx, box)
}

// smokeTest starts a server that is not registered yet, lists its tools
// and makes one harmless call (the manifest's probe, or a ping).
func (s *Service) smokeTest(ctx context.Context, manifest *Manifest) ([]*mcp.Tool, error) {
	if manifest.Transport.Kind == TransportCLI {
		for _, command := range manifest.Transport.Commands {
			output, err := s.instances.Exec(ctx, manifest.Box, ExecRequest{Argv: []string{"sh", "-c", "command -v " + shellQuote(command)}})
			if err != nil {
				return nil, err
			}
			if output.ExitCode != 0 {
				return nil, fmt.Errorf("the program %s is not installed in the %s box", command, manifest.Box)
			}
		}
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, connectTimeout+listTimeout)
	defer cancel()
	open, err := s.connect(ctx, manifest)
	if err != nil {
		return nil, fmt.Errorf("the server did not answer an MCP handshake: %w", err)
	}
	defer open.close()

	var tools []*mcp.Tool
	for tool, err := range open.client.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("listing its tools failed: %w", err)
		}
		tools = append(tools, tool)
	}
	if len(tools) == 0 {
		return nil, errors.New("the server offers no tools")
	}

	if manifest.Probe != nil {
		args := manifest.Probe.Args
		if args == nil {
			args = map[string]any{}
		}
		response, err := open.client.CallTool(ctx, &mcp.CallToolParams{Name: manifest.Probe.Tool, Arguments: args})
		if err != nil {
			return nil, fmt.Errorf("its probe call failed: %w", err)
		}
		if response.IsError {
			return nil, errors.New("its probe call reported an error")
		}
	} else if err := alive(ctx, open.client); err != nil {
		return nil, fmt.Errorf("it did not answer a ping: %w", err)
	}
	return tools, nil
}

// proposeEffects derives effect classes from the hints a server gives
// about its tools: read-only tools are read, tools that say they are not
// destructive are local, and everything else is external.
func proposeEffects(tools []*mcp.Tool) Effects {
	effects := Effects{Default: guard.External, Tools: map[string]guard.Effect{}}
	for _, tool := range tools {
		hints := tool.Annotations
		switch {
		case hints == nil:
		case hints.ReadOnlyHint:
			effects.Tools[tool.Name] = guard.Read
		case hints.DestructiveHint != nil && !*hints.DestructiveHint:
			effects.Tools[tool.Name] = guard.Local
		}
	}
	return effects
}

func describeEffects(effects Effects) string {
	counts := map[guard.Effect]int{}
	for _, effect := range effects.Tools {
		counts[effect]++
	}
	return fmt.Sprintf("%d read, %d local, the rest %s", counts[guard.Read], counts[guard.Local], effects.Default)
}

// writeFileIn writes one of the kernel's own files, creating its folder
// first. The folders are private: only the kernel's user may enter them.
func writeFileIn(path string, data []byte, mode os.FileMode) error {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

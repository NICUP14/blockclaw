package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/config"
	"blockclaw/internal/guard"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
	"blockclaw/internal/vm"
)

// Status is the outcome of one check.
type Status string

const (
	OK   Status = "ok"
	Warn Status = "warn" // works, but not as intended
	Fail Status = "FAIL"
	Skip Status = "skip" // could not be checked from here
)

// Check is one line of the doctor's report.
type Check struct {
	Status Status
	Name   string
	Detail string
}

// Report is the result of a doctor run.
type Report []Check

// Failed reports whether any check failed.
func (r Report) Failed() bool {
	for _, check := range r {
		if check.Status == Fail {
			return true
		}
	}
	return false
}

// String renders the report, one check per line.
func (r Report) String() string {
	var out strings.Builder
	for _, check := range r {
		fmt.Fprintf(&out, "%-5s %s", check.Status, check.Name)
		if check.Detail != "" {
			out.WriteString(": " + check.Detail)
		}
		out.WriteString("\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

// Doctor checks the host without changing it: configuration, AppArmor,
// the user and the filesystem split, secrets, Incus, the databases and
// the service. Some checks need root to see what they check; run without
// it, those are reported as skipped rather than passed.
func (h *Host) Doctor(ctx context.Context) Report {
	return h.doctor(ctx).report
}

// DoctorAfterBootstrap runs the same checks as Doctor, for the end of a
// bootstrap. A service that is enabled but stopped is a warning there, not
// a failure: a fresh install has not started it yet, and an update stops
// Claw while it replaces its files and starts it again after.
func (h *Host) DoctorAfterBootstrap(ctx context.Context) Report {
	d := &doctor{host: h, ctx: ctx, root: h.IsRoot(), afterBootstrap: true}
	return d.checks().report
}

// IsRoot reports whether the checks run as root.
func (h *Host) IsRoot() bool {
	if h.AsRoot != nil {
		return h.AsRoot()
	}
	return os.Geteuid() == 0
}

// doctor runs the checks of Doctor and returns them, for DeepDoctor to
// add its own after them.
func (h *Host) doctor(ctx context.Context) *doctor {
	d := &doctor{host: h, ctx: ctx, root: h.IsRoot()}
	return d.checks()
}

// checks runs the checks every doctor runs.
func (d *doctor) checks() *doctor {
	d.configuration()
	d.appArmor()
	d.user()
	d.filesystem()
	d.noEnvironmentFiles()
	d.secrets()
	d.incus()
	d.databases()
	d.service()
	d.blockReceipts()
	return d
}

type doctor struct {
	host *Host
	// afterBootstrap is set for the checks at the end of a bootstrap
	// (DoctorAfterBootstrap).
	afterBootstrap bool
	ctx            context.Context
	report         Report
	config         config.Config
	// boxes are the boxes configuration found.
	boxes map[string]*abilities.Box
	// appArmorOn is set when the kernel has AppArmor on.
	appArmorOn bool
	// machines is what the boxes that ask for a virtual machine run as
	// here, once the Incus checks found out: machinesVM, machinesContainer,
	// or "" when they could not tell.
	machines string
	// root is set when the checks run as root. Some checks can only see
	// the truth as root: the TPM device, systemd's view of the services,
	// Incus's system networks. Run from anywhere else, such as from inside
	// the service when the agent asks for its health, the service's own
	// sandbox hides them, and a check would report a problem that is not
	// there; those are skipped instead.
	root bool
}

// needsRoot reports whether a check must be skipped because it does not
// run as root, and says so in the report.
func (d *doctor) needsRoot(name string) bool {
	if d.root {
		return false
	}
	d.add(Skip, name, "needs root to be checked; run: sudo claw doctor")
	return true
}

func (d *doctor) add(status Status, name, format string, args ...any) {
	d.report = append(d.report, Check{Status: status, Name: name, Detail: fmt.Sprintf(format, args...)})
}

// unreadable turns "permission denied" into a skipped check with advice,
// and anything else into a failure.
func (d *doctor) unreadable(name string, err error) {
	if errors.Is(err, fs.ErrPermission) {
		d.add(Skip, name, "not readable from this account; run: sudo claw doctor")
		return
	}
	d.add(Fail, name, "%v", err)
}

// configuration checks every file the owner edits. Mistakes in
// config.yaml are named with their line.
func (d *doctor) configuration() {
	layout := d.host.Layout
	cfg, err := config.Load(d.host.at(layout.ConfigFile()))
	if err != nil {
		d.add(Fail, "config.yaml", "%v", err)
		cfg = config.Default()
	} else {
		d.add(OK, "config.yaml", "")
	}
	for _, line := range cfg.Retired {
		d.add(Warn, "config.yaml", "%s", line)
	}
	d.config = cfg

	if rules, err := guard.LoadRules(d.host.at(layout.RulesFile())); err != nil {
		d.add(Fail, "rules.yaml", "%v", err)
	} else {
		d.add(OK, "rules.yaml", "")
		d.shippedRules(rules)
	}
	d.prompts()

	hostLayout := layout
	hostLayout.Etc, hostLayout.State, hostLayout.Home = d.host.at(layout.Etc), d.host.at(layout.State), d.host.at(layout.Home)
	snapshot := abilities.Scan(hostLayout)
	d.boxes = snapshot.Boxes
	for _, problem := range snapshot.Problems {
		d.add(Fail, "installed file", "%v", problem)
	}
	d.add(OK, "installed", "%d abilities, %d skills, %d boxes", len(snapshot.Manifests), len(snapshot.Skills), len(snapshot.Boxes))
	if _, ok := snapshot.Boxes[cfg.ShellBox]; !ok {
		d.add(Fail, "shell_box", "config.yaml names %q, which has no box folder", cfg.ShellBox)
	}
	// Reminders and schedules use the host's clock and zone.
	zone, offset := time.Now().Zone()
	d.add(OK, "timezone", "%s (UTC%+d), from the system", zone, offset/3600)

	d.features(cfg)
	d.providersAndChannels(cfg)
}

// shippedRules warns about rules that ship with this binary but are not in
// the owner's rules.yaml, which bootstrap keeps as theirs: a new release's
// rules would otherwise never reach the host. Rules match by name. Only a
// warning, as the owner may have left one out on purpose.
func (d *doctor) shippedRules(installed *guard.Rules) {
	data, err := fs.ReadFile(d.host.Files, "etc/rules.yaml")
	if err != nil {
		return // a binary without the shipped tree has nothing to compare
	}
	shipped, err := guard.ParseRules(data)
	if err != nil {
		d.add(Fail, "rules.yaml", "the copy this binary ships does not parse: %v", err)
		return
	}
	have := map[string]bool{}
	for _, rule := range installed.Rules {
		have[rule.Name] = true
	}
	var missing []string
	for _, rule := range shipped.Rules {
		if rule.Name != "" && !have[rule.Name] {
			missing = append(missing, rule.Name)
		}
	}
	if len(missing) > 0 {
		d.add(Warn, "rules.yaml", "lacks rules this Claw ships: %s. To take them in, compare yours with the shipped copy "+
			"(from the repository: diff %s etc/rules.yaml) and copy the rules you want, "+
			"or take the shipped file whole with sudo claw bootstrap --force (yours is kept as rules.yaml%s)",
			strings.Join(missing, ", "), d.host.Layout.RulesFile(), ForceSuffix)
	}
}

// providersAndChannels checks that config.yaml names only provider kinds
// and chat channels Claw has, that each provider's cache_ttl is one its
// kind offers, and that each channel's adapter accepts its keys.
func (d *doctor) providersAndChannels(cfg config.Config) {
	for _, name := range sortedNames(cfg.Providers) {
		if _, err := provider.New(cfg.Providers[name].Kind, provider.Connection{CacheTTL: cfg.Providers[name].CacheTTL.Std()}); err != nil {
			d.add(Fail, "provider "+name, "%v", err)
		}
	}
	for _, name := range sortedNames(cfg.Channels) {
		if d.host.CheckChannel == nil {
			continue
		}
		if err := d.host.CheckChannel(name, cfg.Channels[name]); err != nil {
			d.add(Fail, "channel "+name, "%v", err)
		}
	}
}

// sortedNames returns a map's keys in order.
func sortedNames[T any](m map[string]T) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// features checks that config.yaml switches only features Claw has.
func (d *doctor) features(cfg config.Config) {
	known := d.host.Features
	if unknown := cfg.UnknownFeatures(known); len(unknown) > 0 {
		d.add(Fail, "features", "config.yaml switches %s, which Claw does not have; the features are %s",
			strings.Join(unknown, ", "), strings.Join(known, ", "))
	}
}

func (d *doctor) appArmor() {
	active, err := d.host.appArmorActive()
	if err != nil {
		d.add(Fail, "AppArmor", "%v", err)
		return
	}
	d.appArmorOn = active
	if !active {
		d.add(Warn, "AppArmor", "%s", appArmorOff)
		return
	}
	d.add(OK, "AppArmor", "active")

	loaded, err := os.ReadFile(d.host.at(loadedProfiles))
	if err != nil {
		d.unreadable("AppArmor profiles", err)
		return
	}
	for _, name := range profiles {
		switch {
		case strings.Contains(string(loaded), name+" (enforce)"):
			d.add(OK, "AppArmor profile "+name, "enforcing")
		case strings.Contains(string(loaded), name+" (complain)"):
			d.add(Warn, "AppArmor profile "+name, "in complain mode: it logs but does not deny yet")
		default:
			d.add(Fail, "AppArmor profile "+name, "not loaded; run: sudo claw bootstrap")
		}
	}
}

func (d *doctor) user() {
	if _, _, ok := d.host.Lookup(ServiceUser); !ok {
		d.add(Fail, "user "+ServiceUser, "does not exist; run: sudo claw bootstrap")
		return
	}
	groups, err := d.host.Run(d.ctx, "id", "--groups", "--name", ServiceUser)
	if err != nil {
		d.add(Fail, "user "+ServiceUser, "%v", err)
		return
	}
	member := " " + strings.Join(strings.Fields(string(groups)), " ") + " "
	switch {
	case strings.Contains(member, " incus-admin "):
		d.add(Fail, "user "+ServiceUser, "is in incus-admin, which lets it leave its confined project")
	case !strings.Contains(member, " incus "):
		d.add(Fail, "user "+ServiceUser, "is not in the incus group")
	default:
		d.add(OK, "user "+ServiceUser, "in the incus group, not in incus-admin")
	}
}

// filesystem checks the split: who owns what, and what the kernel's user
// must not be able to change.
func (d *doctor) filesystem() {
	uid, _, ok := d.host.Lookup(ServiceUser)
	if !ok {
		return
	}
	layout := d.host.Layout
	d.expect(layout.Etc, 0, notWritableByOthers)
	d.expect(layout.ConfigFile(), 0, notWritableByOthers)
	d.expect(layout.RulesFile(), 0, notWritableByOthers)
	d.expect(layout.State, uid, privateToOwner)
	d.expect(layout.Home, uid, func(fs.FileMode) string { return "" })
	d.expect(d.host.binaryPath(), 0, notWritableByOthers)
}

// expect reports one path: that it exists, belongs to owner, and passes
// check, which returns what is wrong with its mode or "".
func (d *doctor) expect(path string, owner int, check func(mode fs.FileMode) string) {
	info, err := os.Stat(d.host.at(path))
	if err != nil {
		d.add(Fail, path, "%v", errors.Unwrap(err))
		return
	}
	actual, _, err := d.host.Owner(d.host.at(path))
	if err != nil {
		d.add(Fail, path, "%v", err)
		return
	}
	if actual != owner {
		d.add(Fail, path, "owned by uid %d, want uid %d; run: sudo claw bootstrap", actual, owner)
		return
	}
	if problem := check(info.Mode().Perm()); problem != "" {
		d.add(Fail, path, "%s (mode %o); run: sudo claw bootstrap", problem, info.Mode().Perm())
		return
	}
	d.add(OK, path, "")
}

func notWritableByOthers(mode fs.FileMode) string {
	if mode&0o022 != 0 {
		return "writable by users other than its owner"
	}
	return ""
}

func privateToOwner(mode fs.FileMode) string {
	if mode&0o077 != 0 {
		return "accessible to users other than its owner"
	}
	return ""
}

// noEnvironmentFiles checks that secrets cannot be sitting in plain files.
func (d *doctor) noEnvironmentFiles() {
	// systemd reads UnitDir first; a package's unit is in PackagedUnitDir.
	unit, err := os.ReadFile(d.host.at(filepath.Join(UnitDir, "claw.service")))
	if errors.Is(err, fs.ErrNotExist) && d.host.Packaged() {
		unit, err = os.ReadFile(d.host.at(filepath.Join(PackagedUnitDir, "claw.service")))
	}
	if err != nil {
		d.add(Fail, "service unit", "not installed; run: sudo claw bootstrap")
		return
	}
	text := string(unit)
	switch {
	case strings.Contains(text, "EnvironmentFile="):
		d.add(Fail, "service unit", "uses EnvironmentFile=; secrets belong in systemd-creds")
	case !strings.Contains(text, "User="+ServiceUser):
		d.add(Fail, "service unit", "does not run as "+ServiceUser)
	case !strings.Contains(text, "ExecStart="+d.host.binaryPath()+" "):
		d.add(Fail, "service unit", "does not start %s", d.host.binaryPath())
	default:
		d.add(OK, "service unit", "runs %s as %s, no environment files", d.host.binaryPath(), ServiceUser)
	}
	stray, _ := filepath.Glob(d.host.at(filepath.Join(d.host.Layout.Etc, "*.env")))
	hidden, _ := filepath.Glob(d.host.at(filepath.Join(d.host.Layout.Etc, ".env*")))
	if found := append(stray, hidden...); len(found) > 0 {
		d.add(Fail, "environment files", "found %s; move the values into `claw secret set`", strings.Join(found, ", "))
	}
}

// secrets checks that every secret the configuration and the protected
// manifests name is sealed, and, as root, that it can be unsealed here.
func (d *doctor) secrets() {
	sealer := d.host.Secrets
	if !d.needsRoot("secrets") {
		mode, err := sealer.Mode(d.ctx)
		switch {
		case err != nil:
			d.add(Fail, "secrets", "cannot tell what they are sealed to: %v; see: systemd-creds has-tpm2", err)
		case mode == secrets.ModeTPM:
			d.add(OK, "secrets", "sealed to the TPM")
		case sealer.HasTPM():
			d.add(Warn, "secrets", "sealed with the host key: root on this machine (and a VPS provider) could decrypt them. "+
				"A TPM is there but systemd cannot use it; see: systemd-creds has-tpm2")
		default:
			d.add(Warn, "secrets", "sealed with the host key: root on this machine (and a VPS provider) could decrypt them")
		}
	}

	uses := abilities.SecretUses(d.config, d.host.at(d.host.Layout.ProtectedAbilities()))
	for _, name := range gatewaySecrets(d.host.at(d.host.Layout.GatewayConfig())) {
		uses.Add(name, secrets.Target{Kind: secrets.TargetGateway})
	}
	names := make([]string, 0, len(uses))
	for name := range uses {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		label := "secret " + name
		if _, err := os.Stat(sealer.Path(name)); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				d.add(Skip, label, "not readable from this account; run: sudo claw doctor")
			} else {
				d.add(Fail, label, "not set; run: %s", uses.SetCommand(name))
			}
			continue
		}
		if os.Geteuid() != 0 {
			d.add(Skip, label, "sealed; to check that it can be unsealed, run: sudo claw doctor")
			continue
		}
		secret, err := sealer.Read(d.ctx, name)
		switch {
		case err != nil:
			d.add(Fail, label, "cannot be unsealed on this machine: %v", err)
		case secret.Disabled:
			d.add(Warn, label, "switched off; switch it on with: sudo claw secret enable %s", name)
		default:
			d.add(OK, label, "loadable: %s, targets %s", secret.Kind, secret.TargetList())
		}
	}
}

// blockReceipts checks that what blocks/install placed for each block,
// as its receipt lists it (blocks/receipt.sh), is still there. A receipt's
// entry is "<what>\t<path>[\t<checksum>]"; a secret's name and what the
// owner kept are not the block's files, and are not checked.
func (d *doctor) blockReceipts() {
	dir := d.host.at(d.host.Layout.BlockReceipts())
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return // no block was installed since receipts exist
	case err != nil:
		d.unreadable("block receipts", err)
		return
	}
	for _, entry := range entries {
		block, ok := strings.CutSuffix(entry.Name(), ".installed")
		if !ok || entry.IsDir() {
			continue
		}
		label := "block " + block
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			d.unreadable(label, err)
			continue
		}
		var missing []string
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) < 2 || strings.HasPrefix(fields[0], "#") || fields[0] == "secret" || strings.HasPrefix(fields[0], "kept-") {
				continue
			}
			if _, err := os.Lstat(d.host.at(fields[1])); err != nil {
				missing = append(missing, fields[1])
			}
		}
		if len(missing) > 0 {
			d.add(Warn, label, "missing what blocks/install placed: %s; install it again: sudo claw install %s", strings.Join(missing, ", "), block)
			continue
		}
		d.add(OK, label, "every file blocks/install placed is in place")
	}
}

// incus checks the daemon and the confinement of Claw's project.
func (d *doctor) incus() {
	uid, gid, ok := d.host.Lookup(ServiceUser)
	if !ok || d.needsRoot("Incus") {
		return
	}
	// One unit per call: systemctl is-active succeeds when any of the
	// units it is given is active.
	var inactive []string
	for _, socket := range []string{"incus.socket", "incus-user.socket"} {
		if _, err := d.host.Run(d.ctx, "systemctl", "--quiet", "is-active", socket); err != nil {
			inactive = append(inactive, socket)
		}
	}
	if len(inactive) > 0 {
		d.add(Fail, "Incus", "%s not active; run: sudo claw bootstrap", strings.Join(inactive, " and "))
		return
	}
	d.add(OK, "Incus", "sockets active")
	d.boxKind()

	project := vm.UserProjectName(uid)
	get := func(key string) (string, error) {
		output, err := d.host.Run(d.ctx, "incus", "project", "get", project, key)
		return strings.TrimSpace(string(output)), err
	}
	wanted := map[string]string{
		"restricted":                    "true",
		"restricted.devices.disk.paths": mountablePaths(d.host.Layout),
		"restricted.idmap.uid":          fmt.Sprint(uid),
		"restricted.idmap.gid":          fmt.Sprint(gid),
		// Exposed ports are proxy devices; without this no instance of a
		// box that exposes one can be made.
		"restricted.devices.proxy": "allow",
	}
	keys := make([]string, 0, len(wanted))
	for key := range wanted {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	confined := true
	for _, key := range keys {
		value, err := get(key)
		switch {
		case err != nil:
			d.add(Skip, "Incus project "+project, "cannot be read from this account; run: sudo claw doctor")
			return
		case value != wanted[key]:
			d.add(Fail, "Incus project "+project, "%s is %q, want %q; run: sudo claw bootstrap", key, value, wanted[key])
			confined = false
		}
	}
	if confined {
		d.add(OK, "Incus project "+project, "restricted; only %s can be mounted", mountablePaths(d.host.Layout))
	}

	for _, network := range []string{vm.UserNetworkName(uid), vm.OfflineNetworkName} {
		if _, err := d.host.Run(d.ctx, "incus", "network", "show", network); err != nil {
			d.add(Fail, "Incus network "+network, "does not exist; run: sudo claw bootstrap")
		}
	}
	if missing, err := d.host.missingDnsmasqRules(); err != nil {
		d.unreadable("dnsmasq profile", err)
	} else if len(missing) > 0 {
		d.add(Fail, "dnsmasq profile", "%s does not let Incus's dnsmasq read its network files (%d rule(s) missing from %s); run: sudo claw bootstrap",
			dnsmasqProfile, len(missing), dnsmasqLocal)
	}
	if output, err := d.host.Run(d.ctx, "incus", "network", "get", vm.OfflineNetworkName, "raw.dnsmasq"); err == nil && strings.TrimSpace(string(output)) != offlineDNS {
		d.add(Fail, "offline network", "%s looks names up for its instances upstream; run: sudo claw bootstrap, which sets raw.dnsmasq=%s", vm.OfflineNetworkName, offlineDNS)
	}
	if status, err := d.host.Run(d.ctx, "ufw", "status"); err == nil && strings.HasPrefix(string(status), "Status: active") {
		online := vm.UserNetworkName(uid)
		switch {
		case len(retiredUfwRules(string(status))) > 0:
			d.add(Fail, "firewall", "ufw still lets %s's instances ask the host for names (port 53), as earlier versions allowed; run: sudo claw bootstrap, which removes the rule", vm.OfflineNetworkName)
		case !strings.Contains(string(status), " on "+online+" "):
			d.add(Fail, "firewall", "ufw is active but does not let %s through, so the boxes have no network; run: sudo claw bootstrap", online)
		default:
			d.add(OK, "firewall", "ufw lets %s through, and %s only to ask for an address", online, vm.OfflineNetworkName)
		}
	}
	output, err := d.host.Run(d.ctx, "nft", "list", "table", "inet", "claw")
	switch {
	case err != nil:
		d.add(Skip, "offline network", "the firewall table cannot be read from this account; run: sudo claw doctor")
	case !strings.Contains(string(output), vm.OfflineNetworkName):
		d.add(Fail, "offline network", "the table that stops routing for %s is not loaded", vm.OfflineNetworkName)
	case !strings.Contains(string(output), "hook input"):
		d.add(Fail, "offline network", "the loaded table is an older one that lets %s's instances reach the host; run: sudo systemctl restart claw-offline-net", vm.OfflineNetworkName)
	default:
		d.add(OK, "offline network", "nothing is routed to or from %s, and the host answers it only DHCP", vm.OfflineNetworkName)
	}
}

// What the boxes that ask for a virtual machine run as.
const (
	machinesVM        = "virtual machines"
	machinesContainer = "containers"
)

// boxKind says what the boxes that ask for a virtual machine run as here:
// virtual machines where Incus can run them, which needs KVM, hardened
// containers where it cannot (vm.RunsVirtualMachines).
func (d *doctor) boxKind() {
	output, err := d.host.Run(d.ctx, "incus", "query", "/1.0")
	vms := false
	if err == nil {
		vms, err = vm.RunsVirtualMachines(output)
	}
	switch {
	case err != nil:
		d.add(Fail, "boxes", "cannot tell whether Incus runs virtual machines here: %v; see: incus info | grep driver", err)
	case vms:
		d.machines = machinesVM
		d.add(OK, "boxes", "virtual machines")
	default:
		d.machines = machinesContainer
		d.add(Warn, "boxes", "containers (no KVM): a kernel exploit inside a box could reach the host")
	}
}

// isIndex reports whether a database is only a cache that may simply be
// deleted: the kernel's catalog, and a module's index.db by convention.
func isIndex(file string) bool {
	return filepath.Base(file) == "catalog.db" || filepath.Base(file) == "index.db"
}

// databases checks the kernel's databases and those the modules keep in
// their folders.
func (d *doctor) databases() {
	files, err := filepath.Glob(d.host.at(filepath.Join(d.host.Layout.DBDir(), "*.db")))
	if err == nil {
		moduleFiles, _ := filepath.Glob(d.host.at(filepath.Join(d.host.Layout.ModulesDir(), "*", "*.db")))
		files = append(files, moduleFiles...)
	}
	if err != nil || len(files) == 0 {
		if _, statErr := os.Stat(d.host.at(d.host.Layout.DBDir())); errors.Is(statErr, fs.ErrPermission) {
			d.add(Skip, "databases", "not readable from this account; run: sudo claw doctor")
		}
		return
	}
	sort.Strings(files)
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".db")
		if module := filepath.Base(filepath.Dir(file)); filepath.Dir(filepath.Dir(file)) == d.host.at(d.host.Layout.ModulesDir()) {
			name = module + "/" + name
		}
		if err := store.CheckIntegrity(file); err != nil {
			if isIndex(file) {
				d.add(Fail, "database "+name, "%v. It is only an index: delete %s and restart the service to rebuild it", err, file)
			} else {
				d.add(Fail, "database "+name, "%v", err)
			}
			continue
		}
		d.add(OK, "database "+name, "")
	}
}

// service checks that the services run. One that is enabled, and so meant
// to run, but does not, has failed: systemd gave up restarting it.
func (d *doctor) service() {
	if d.needsRoot("service") {
		d.gatewayCredentials()
		return
	}
	for _, unit := range []string{"claw.service", "claw-litellm.service"} {
		switch {
		case d.host.unitActive(d.ctx, unit):
			d.add(OK, "service", "%s is running", unit)
		case d.host.UnitEnabled(d.ctx, unit) && d.afterBootstrap:
			d.add(Warn, "service", "%s is stopped; start it: sudo systemctl start %s", unit, unit)
		case d.host.UnitEnabled(d.ctx, unit):
			d.add(Fail, "service", "%s is enabled but not running; see: journalctl -u %s, then run: sudo systemctl restart %s", unit, unit, unit)
		default:
			d.add(Warn, "service", "%s is not running (not enabled; bootstrap enables it)", unit)
		}
	}
	d.gatewayCredentials()
}

// gatewayCredentials checks that the gateway is handed exactly the secrets
// litellm.yaml names.
func (d *doctor) gatewayCredentials() {
	wanted, wantedErr := d.host.gatewayCredentials(d.ctx)
	installed, err := os.ReadFile(d.host.at(GatewayCredentialsFile))
	switch {
	case wantedErr != nil:
		d.unreadable("model gateway secrets", wantedErr)
	case errors.Is(err, fs.ErrNotExist):
		d.add(Fail, "model gateway secrets", "%s is missing, so the gateway has no keys; run: sudo claw bootstrap", GatewayCredentialsFile)
	case err != nil:
		d.unreadable("model gateway secrets", err)
	case !bytes.Equal(installed, wanted):
		d.add(Fail, "model gateway secrets", "they no longer match litellm.yaml; run: sudo claw bootstrap")
	default:
		d.add(OK, "model gateway secrets", "only those litellm.yaml names")
	}
}

func (h *Host) unitActive(ctx context.Context, unit string) bool {
	_, err := h.Run(ctx, "systemctl", "--quiet", "is-active", unit)
	return err == nil
}

// UnitEnabled reports whether a unit is enabled, that is, meant to run.
func (h *Host) UnitEnabled(ctx context.Context, unit string) bool {
	_, err := h.Run(ctx, "systemctl", "--quiet", "is-enabled", unit)
	return err == nil
}

// gatewaySecret matches os.environ/NAME in the gateway's configuration.
var gatewaySecret = regexp.MustCompile(`os\.environ/([A-Za-z0-9_]+)`)

// gatewaySecrets returns the secrets the gateway's configuration names as
// os.environ/NAME: the secret is the name in lower case. Comments do not
// count.
func gatewaySecrets(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseGatewaySecrets(data)
}

// parseGatewaySecrets returns the secrets a gateway configuration names.
func parseGatewaySecrets(data []byte) []string {
	var names []string
	for _, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#")
		for _, match := range gatewaySecret.FindAllStringSubmatch(line, -1) {
			names = append(names, strings.ToLower(match[1]))
		}
	}
	return names
}

// prompts checks the instructions files: Claw's own, and those each
// module ships (Host.ModulePrompts), which bootstrap installs.
func (d *doctor) prompts() {
	layout := d.host.Layout
	wanted := map[string]string{"prompts/system.md": layout.SystemPrompt(), "prompts/classifier.md": layout.ClassifierPrompt(),
		"prompts/quick.md": layout.Prompt("quick"), "prompts/result-check.md": layout.Prompt("result-check"),
		"prompts/compact.md": layout.Prompt("compact"), "prompts/task-compact.md": layout.Prompt("task-compact"),
		"prompts/chat-log.md": layout.Prompt("chat-log")}
	for module, files := range d.host.ModulePrompts {
		shipped, err := fs.Glob(files, "*.md")
		if err != nil {
			d.add(Fail, "prompts/"+module, "the shipped prompts cannot be read: %v", err)
			continue
		}
		for _, file := range shipped {
			name := strings.TrimSuffix(file, ".md")
			wanted["prompts/"+module+"/"+file] = layout.ModulePrompt(module, name)
		}
	}
	names := make([]string, 0, len(wanted))
	for name := range wanted {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if info, err := os.Stat(d.host.at(wanted[name])); err != nil || info.Size() == 0 {
			d.add(Fail, name, "missing or empty")
		}
	}
}

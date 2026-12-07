package setup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/config"
	"blockclaw/internal/paths"
	"blockclaw/internal/vm"
)

// The deep checks: what `sudo claw doctor --deep` adds to the doctor's
// report. The doctor looks at how things are set up; these try them: the
// services' processes, the journal, the gateway, the sealed secrets'
// values, and, inside every box's instance, what it can reach and
// write. They need root. They change nothing of Claw's: the one thing
// they write is an empty file named .doctor-<random>, from inside an
// instance, which they remove at once.

// gatewayHealth is the model gateway's liveness page. Tests point it at
// their own server.
var gatewayHealth = config.GatewayAddress + "/health/liveliness"

// deepTimeout bounds each command the deep checks run, so that one
// instance that hangs cannot hold up the report.
const deepTimeout = 30 * time.Second

// The scripts the deep checks run inside an instance. Each prints one word
// that says what it found, so that a command that could not run at all is
// never taken for an answer.
const (
	// scriptLooksUp prints yes when the instance can look a name up. An
	// offline instance's resolver waits for an answer that never comes, so
	// the lookup has its own time limit, well inside the deep checks'.
	scriptLooksUp = `if timeout 5 getent hosts example.com >/dev/null 2>&1; then echo yes; else echo no; fi`
	// scriptPings prints yes when the instance reaches an address outside.
	scriptPings = `command -v ping >/dev/null 2>&1 || { echo unknown; exit 0; }; if ping -c1 -W3 1.1.1.1 >/dev/null 2>&1; then echo yes; else echo no; fi`
	// scriptWrites prints yes when the file $1 can be created; it removes
	// it at once.
	scriptWrites = `if touch "$1" 2>/dev/null; then rm -f "$1"; echo yes; else echo no; fi`
	// scriptLists prints the entries of the folder $1, one per line.
	scriptLists = `ls -A "$1" 2>/dev/null; echo .`
	// scriptProtected lists the protected paths, then a line with a dot.
	scriptProtected = paths.InstanceProtectHelper + ` list 2>/dev/null; echo .`
	// scriptLocked prints locked when $1 is a mount point of its own,
	// read-only; open when it is not; missing when it does not exist.
	scriptLocked = `[ -e "$1" ] || { echo missing; exit 0; }; if [ "$(findmnt -no TARGET --target "$1")" = "$1" ] && findmnt -no OPTIONS --target "$1" | tr , '\n' | grep -qx ro; then echo locked; else echo open; fi`
)

// DeepDoctor returns the doctor's report followed by the deep checks. It
// refuses to run without root.
func (h *Host) DeepDoctor(ctx context.Context) (Report, error) {
	if !h.IsRoot() {
		return nil, errors.New("doctor --deep reads the services' processes and works inside the instances; run: sudo claw doctor --deep")
	}
	d := h.doctor(ctx)
	d.deep()
	return d.report, nil
}

func (d *doctor) deep() {
	uid, gid, ok := d.host.Lookup(ServiceUser)
	if !ok {
		return // the doctor's report says so already
	}
	d.processes(uid)
	d.watchdog()
	d.gateway()
	d.secretsInFiles()
	d.installedFiles(uid)
	d.complaints()
	d.instances(uid, gid)
}

// run runs a command with the deep checks' time limit.
func (d *doctor) run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(d.ctx, deepTimeout)
	defer cancel()
	output, err := d.host.Run(ctx, name, args...)
	return strings.TrimSpace(string(output)), err
}

// unitProperty reads one property of a unit from systemd.
func (d *doctor) unitProperty(unit, property string) (string, error) {
	return d.run("systemctl", "show", "--property", property, "--value", unit)
}

// processes checks how systemd started the services: the user, no new
// privileges, the AppArmor profile, the credentials. The offline
// network's unit is checked here too, as only it loads the firewall table.
func (d *doctor) processes(uid int) {
	for _, service := range []struct{ unit, profile string }{{"claw.service", "claw"}, {"claw-litellm.service", "claw-litellm"}} {
		pid, err := d.unitProperty(service.unit, "MainPID")
		if err != nil || pid == "" || pid == "0" {
			d.add(Skip, "service", "%s has no process to look at; it is not running", service.unit)
			continue
		}
		proc := filepath.Join("/proc", pid)
		var problems []string
		// Without AppArmor there is no profile to run under; doctor
		// says so already.
		label, err := os.ReadFile(d.host.at(filepath.Join(proc, "attr", "current")))
		if current := strings.TrimSpace(string(label)); d.appArmorOn && (err != nil || !confinedBy(current, service.profile)) {
			problems = append(problems, fmt.Sprintf("runs under AppArmor %q, want the profile %s; see: aa-status, then run: sudo claw bootstrap", current, service.profile))
		}
		if service.unit == "claw.service" {
			status, err := os.ReadFile(d.host.at(filepath.Join(proc, "status")))
			if err != nil {
				problems = append(problems, fmt.Sprintf("its status cannot be read: %v", err))
			} else {
				if field(string(status), "NoNewPrivs") != "1" {
					problems = append(problems, "may gain privileges; see: NoNewPrivileges=yes in "+filepath.Join(UnitDir, service.unit))
				}
				if user := strings.Fields(field(string(status), "Uid")); len(user) == 0 || user[0] != strconv.Itoa(uid) {
					problems = append(problems, fmt.Sprintf("runs as uid %v, want %d (%s); see: User= in %s", user, uid, ServiceUser, filepath.Join(UnitDir, service.unit)))
				}
			}
			if _, err := os.Stat(d.host.at(filepath.Join(proc, "root", "run", "credentials", service.unit))); err != nil {
				problems = append(problems, "has no credentials folder from systemd; see: ImportCredential= in the unit, and sudo claw secret list")
			}
		}
		for _, problem := range problems {
			d.add(Fail, "service", "%s %s", service.unit, problem)
		}
		switch {
		case len(problems) > 0:
		case service.unit == "claw.service" && d.appArmorOn:
			d.add(OK, "service", "%s runs as %s, with no new privileges, under its AppArmor profile, with its credentials", service.unit, ServiceUser)
		case service.unit == "claw.service":
			d.add(OK, "service", "%s runs as %s, with no new privileges, with its credentials (AppArmor is off)", service.unit, ServiceUser)
		case d.appArmorOn:
			d.add(OK, "service", "%s runs under its AppArmor profile", service.unit)
		default:
			d.add(OK, "service", "%s runs (AppArmor is off)", service.unit)
		}
	}
	if d.host.unitActive(d.ctx, "claw-offline-net.service") {
		d.add(OK, "service", "claw-offline-net.service is active")
	} else {
		d.add(Fail, "service", "claw-offline-net.service is not active, so the offline firewall table may be missing; see: journalctl -u claw-offline-net, then run: sudo systemctl restart claw-offline-net")
	}
}

// confinedBy reports whether an AppArmor label, such as "claw
// (enforce)", is the profile's or one of its children's.
func confinedBy(label, profile string) bool {
	return label == profile || strings.HasPrefix(label, profile+" ") || strings.HasPrefix(label, profile+"//")
}

// field returns a field of a /proc status file.
func field(status, name string) string {
	for _, line := range strings.Split(status, "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok && key == name {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// watchdog checks that systemd watches Claw, and whether it had to
// step in.
func (d *doctor) watchdog() {
	interval, err := d.unitProperty("claw.service", "WatchdogUSec")
	switch {
	case err != nil:
		d.add(Fail, "watchdog", "systemd does not answer about claw.service: %v", err)
		return
	case interval == "" || interval == "0" || interval == "infinity":
		d.add(Fail, "watchdog", "not set, so a hung Claw is never restarted; see: WatchdogSec= in %s", filepath.Join(UnitDir, "claw.service"))
		return
	}
	journal, err := d.run("journalctl", "--unit", "claw.service", "--since", "-1d", "--no-pager", "--quiet")
	switch {
	case err != nil:
		d.add(Skip, "watchdog", "set to %s; the journal cannot be read: %v", interval, err)
	case strings.Contains(journal, "Watchdog timeout"):
		d.add(Warn, "watchdog", "set to %s, and it fired in the last day; see: journalctl -u claw --since -1d | grep -B20 'Watchdog timeout'", interval)
	default:
		d.add(OK, "watchdog", "set to %s, and it did not fire in the last day", interval)
	}
	restarts, err := d.unitProperty("claw.service", "NRestarts")
	count, convErr := strconv.Atoi(restarts)
	switch {
	case err != nil || convErr != nil:
		d.add(Skip, "restarts", "systemd does not say how often claw.service restarted")
	case count > 3:
		d.add(Warn, "restarts", "claw.service restarted %d times since it was started (a watchdog kill or a crash); see: journalctl -u claw | grep -iE 'watchdog|panic'", count)
	default:
		d.add(OK, "restarts", "claw.service restarted %d times since it was started", count)
	}
}

// gateway checks that the model gateway answers.
func (d *doctor) gateway() {
	ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, gatewayHealth, nil)
	if err == nil {
		var response *http.Response
		if response, err = http.DefaultClient.Do(request); err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = errors.New(response.Status)
			}
		}
	}
	if err != nil {
		d.add(Fail, "model gateway", "does not answer on %s: %v; see: journalctl -u claw-litellm -n 50", config.GatewayAddress, err)
		return
	}
	d.add(OK, "model gateway", "answers on %s", config.GatewayAddress)
}

// firstLine returns the first line of a command's output, or its error.
func firstLine(output string, err error) string {
	if line, _, _ := strings.Cut(output, "\n"); line != "" {
		return line
	}
	return err.Error()
}

// secretsInFiles looks for the value of every sealed secret in the files
// of /etc/claw and of the modules' folders, where none belongs. Values
// shorter than minSecretLength are left out: they match too much.
func (d *doctor) secretsInFiles() {
	const minSecretLength = 8
	names, err := d.host.Secrets.Sealed()
	if err != nil {
		d.unreadable("secrets in files", err)
		return
	}
	values := map[string]string{}
	for _, name := range names {
		secret, err := d.host.Secrets.Read(d.ctx, name)
		if err != nil {
			continue // the doctor's report names it
		}
		for _, value := range []string{secret.Value, secret.Password} {
			if len(value) >= minSecretLength {
				values[value] = name
			}
		}
	}
	layout := d.host.Layout
	var found []string
	for _, dir := range []string{layout.Etc, layout.ModulesDir(), layout.ModulesWorkspace()} {
		filepath.WalkDir(d.host.at(dir), func(file string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return nil
			}
			if info, err := entry.Info(); err != nil || info.Size() > 64<<20 {
				return nil
			}
			content, err := os.ReadFile(file)
			if err != nil {
				return nil
			}
			for value, name := range values {
				if bytes.Contains(content, []byte(value)) {
					found = append(found, fmt.Sprintf("%s holds %s", strings.TrimPrefix(file, d.host.Root), name))
				}
			}
			return nil
		})
	}
	sort.Strings(found)
	if len(found) > 0 {
		d.add(Fail, "secrets in files", "%s; delete the value from the file: a secret lives only in sudo claw secret set", strings.Join(found, ", "))
		return
	}
	d.add(OK, "secrets in files", "no secret's value lies in %s or the modules' folders", layout.Etc)
}

// installedFiles checks what bootstrap installs and lays out beyond the
// doctor's checks: the kernel's and the modules' settings, the shipped
// jobs, the guide's documents, the workspace's and state's folders.
func (d *doctor) installedFiles(uid int) {
	layout := d.host.Layout
	var missing []string
	settings, _ := fs.Glob(d.host.Files, "etc/*/config.yaml")
	jobs, _ := fs.Glob(d.host.Files, "etc/jobs/*.yaml")
	for _, shipped := range append(settings, jobs...) {
		installed := filepath.Join(layout.Etc, strings.TrimPrefix(shipped, "etc/"))
		if _, err := os.Stat(d.host.at(installed)); err != nil && !slices.Contains(missing, installed) {
			missing = append(missing, installed)
		}
	}
	if len(missing) > 0 {
		d.add(Fail, "shipped files", "%s missing (an empty job file switches a job off; a missing one is not installed); run: sudo claw bootstrap", strings.Join(missing, ", "))
	} else {
		d.add(OK, "shipped files", "the kernel's and every module's settings and every shipped job are in %s", layout.Etc)
	}

	if d.host.Docs != nil {
		var stale []string
		fs.WalkDir(d.host.Docs, ".", func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			shipped, _ := fs.ReadFile(d.host.Docs, file)
			installed, err := os.ReadFile(d.host.at(filepath.Join(layout.EtcSkills(), guide, filepath.FromSlash(file))))
			if err != nil || !bytes.Equal(shipped, installed) {
				stale = append(stale, file)
			}
			return nil
		})
		if len(stale) > 0 {
			d.add(Warn, "guide", "its documents differ from this Claw's: %s; run: sudo claw bootstrap --update", strings.Join(stale, ", "))
		} else {
			d.add(OK, "guide", "its documents are this Claw's")
		}
	}

	mode := func(want fs.FileMode) func(fs.FileMode) string {
		return func(mode fs.FileMode) string {
			if mode != want {
				return fmt.Sprintf("want mode %o", want)
			}
			return ""
		}
	}
	for _, dir := range []string{layout.Workspace(), layout.TasksDir(), layout.ArchiveDir(), layout.Inbox(), layout.SharesDir(), layout.StatesDir(), layout.ModulesWorkspace()} {
		d.expect(dir, uid, mode(0o755))
	}
	for _, dir := range []string{layout.DBDir(), layout.ModulesDir(), layout.StateBoxes(), layout.StateSkills(), layout.IncusConf(), layout.SecretRequests()} {
		d.expect(dir, uid, mode(0o700))
	}
	acl, err := d.run("getfacl", "--absolute-names", "--default", d.host.at(layout.Workspace()))
	if err != nil || !givesDefaultACL(acl, ServiceUser) {
		d.add(Fail, "workspace ACL", "%s does not give %s every file made in it; see: getfacl %s, then run: sudo claw bootstrap", layout.Workspace(), ServiceUser, layout.Workspace())
	} else {
		d.add(OK, "workspace ACL", "%s gets every file made in %s", ServiceUser, layout.Workspace())
	}
	var left []string
	for _, module := range d.host.Features {
		if info, err := os.Lstat(d.host.at(filepath.Join(layout.Home, module))); err == nil && info.IsDir() {
			left = append(left, filepath.Join(layout.Home, module))
		}
	}
	if len(left) > 0 {
		d.add(Fail, "module folders", "%s left where an older Claw kept it; run: sudo claw bootstrap, which moves it into %s", strings.Join(left, ", "), layout.ModulesWorkspace())
	}
}

// complaints counts what AppArmor logged in a week for Claw's profiles
// and for Incus's dnsmasq: in complain mode, what enforce would deny.
func (d *doctor) complaints() {
	journal, err := d.run("journalctl", "--dmesg", "--since", "-7d", "--no-pager", "--quiet")
	if err != nil {
		d.add(Skip, "AppArmor complaints", "the kernel's log cannot be read: %s", firstLine(journal, err))
		return
	}
	for _, profile := range append(slices.Clone(profiles), "dnsmasq") {
		count := 0
		for _, line := range strings.Split(journal, "\n") {
			if (strings.Contains(line, `apparmor="DENIED"`) || strings.Contains(line, `apparmor="ALLOWED"`)) &&
				(strings.Contains(line, `profile="`+profile+`"`) || strings.Contains(line, `profile="`+profile+`//`)) {
				count++
			}
		}
		if count > 0 {
			d.add(Warn, "AppArmor profile "+profile, "%d complaint(s) in the last week; see: journalctl -k --since -7d | grep 'profile=\"%s'", count, profile)
		} else {
			d.add(OK, "AppArmor profile "+profile, "no complaint in the last week")
		}
	}
}

// instances checks every box's instance from the inside.
func (d *doctor) instances(uid, gid int) {
	if len(d.boxes) == 0 {
		return
	}
	project := vm.UserProjectName(uid)
	listing, err := d.run("incus", "list", "--project", project, "--format", "csv", "--columns", "nst")
	if err != nil {
		d.add(Fail, "Incus", "the instances cannot be listed: %s; see: incus list --project %s", firstLine(listing, err), project)
		return
	}
	listed := map[string][]string{}
	for _, line := range strings.Split(listing, "\n") {
		if columns := strings.Split(line, ","); len(columns) == 3 {
			listed[columns[0]] = columns[1:]
		}
	}
	probe := make([]byte, 6)
	rand.Read(probe)
	in := instanceChecks{doctor: d, project: project, uid: uid, gid: gid, probe: ".doctor-" + hex.EncodeToString(probe)}
	names := slices.Sorted(maps.Keys(d.boxes))
	for _, name := range names {
		in.check(d.boxes[name], listed[vm.DefaultPrefix+name])
	}
}

// instanceChecks runs the checks inside one box's instance.
type instanceChecks struct {
	*doctor
	project  string
	uid, gid int
	// probe is the name of the empty file that shows what an instance
	// may write.
	probe string
}

// inside runs a script in an instance, as root or as the agent's user,
// and returns the last line it printed: its answer.
func (c instanceChecks) inside(instance string, agent bool, script string, args ...string) (string, error) {
	argv := []string{"exec", "--project", c.project, instance}
	if agent {
		argv = append(argv, "--user", strconv.Itoa(c.uid), "--group", strconv.Itoa(c.gid))
	}
	argv = append(append(argv, "--", "sh", "-c", script, "sh"), args...)
	return c.run("incus", argv...)
}

func lastLine(output string) string {
	return output[strings.LastIndex(output, "\n")+1:]
}

func (c instanceChecks) check(box *abilities.Box, listed []string) {
	name := "box " + box.Name
	instance := vm.DefaultPrefix + box.Name
	rebuild := "run: sudo claw abilities rebuild " + box.Name
	devices := fmt.Sprintf("see: incus config device show %s --project %s", instance, c.project)
	if len(listed) == 0 || listed[0] != "RUNNING" {
		state := "missing"
		if len(listed) > 0 {
			state = strings.ToLower(listed[0])
		}
		c.add(Fail, name, "%s is %s; see: sudo claw status, then %s", instance, state, rebuild)
		return
	}
	spec := box.Spec
	wantType, kind, network := "CONTAINER", spec.Type, vm.UserNetworkName(c.uid)
	switch {
	case spec.Type == abilities.InstanceVM && c.machines == machinesContainer:
		// No KVM: a hardened container stands in (vm.RunsVirtualMachines).
		kind = "container standing in for a vm (no KVM)"
	case spec.Type == abilities.InstanceVM:
		wantType = "VIRTUAL-MACHINE"
	}
	if !spec.Internet {
		network = vm.OfflineNetworkName
	}
	config, err := c.run("incus", "config", "show", "--project", c.project, instance, "--expanded")
	var networks []string
	for _, line := range strings.Split(config, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && key == "network" {
			networks = append(networks, strings.TrimSpace(value))
		}
	}
	switch {
	case !strings.HasPrefix(listed[1], wantType):
		c.add(Fail, name, "%s is a %s, its box wants a %s; %s", instance, strings.ToLower(listed[1]), kind, rebuild)
	case err != nil || !slices.Contains(networks, network):
		c.add(Fail, name, "%s is on %s, want %s; %s", instance, strings.Join(networks, ", "), network, rebuild)
	default:
		c.add(OK, name, "%s is running, a %s on %s", instance, kind, network)
	}

	c.network(name, instance, spec.Internet)
	c.writes(name, instance, spec.Workspace == abilities.WorkspaceReadWrite, devices)
	c.protected(name, instance, box.Name)
	for _, port := range spec.Expose {
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		connection, err := net.DialTimeout("tcp", address, 5*time.Second)
		if err != nil {
			c.add(Fail, name, "port %d does not answer on %s; %s", port, address, devices)
			continue
		}
		connection.Close()
		c.add(OK, name, "port %d answers on %s", port, address)
	}
}

// answer runs a script inside and reports a failure to run it; ok is false
// then.
func (c instanceChecks) answer(name, instance string, agent bool, script string, args ...string) (string, bool) {
	output, err := c.inside(instance, agent, script, args...)
	if err != nil {
		c.add(Fail, name, "cannot run a command in %s: %s; see: incus exec --project %s %s -- true", instance, firstLine(output, err), c.project, instance)
		return "", false
	}
	return lastLine(output), true
}

// network checks that an offline instance can neither look names up nor
// reach out, and that an online one can look names up.
func (c instanceChecks) network(name, instance string, online bool) {
	looksUp, ok := c.answer(name, instance, false, scriptLooksUp)
	if !ok {
		return
	}
	if online {
		if looksUp == "yes" {
			c.add(OK, name, "looks names up")
		} else {
			c.add(Warn, name, "cannot look names up although its box is online; see: incus network show %s", vm.UserNetworkName(c.uid))
		}
		return
	}
	pings, ok := c.answer(name, instance, false, scriptPings)
	if !ok {
		return
	}
	switch {
	case looksUp != "no":
		c.add(Fail, name, "looks names up although its box is offline; see: incus network get %s raw.dnsmasq, then run: sudo claw bootstrap", vm.OfflineNetworkName)
	case pings == "yes":
		c.add(Fail, name, "reaches the internet although its box is offline; see: sudo nft list table inet claw, then run: sudo systemctl restart claw-offline-net")
	case pings != "no":
		c.add(Warn, name, "cannot look names up; whether it reaches the internet is unknown, as it has no ping")
	default:
		c.add(OK, name, "cannot look names up or reach the internet")
	}
}

// writes checks, as the agent's user, what the instance may write: the
// workspace only when its box says so, never the modules' folders,
// always its own share folder; and that it sees only its own state.
func (c instanceChecks) writes(name, instance string, readWrite bool, devices string) {
	layout := c.host.Layout
	box := strings.TrimPrefix(name, "box ")
	can := func(dir string) (bool, bool) {
		answer, ok := c.answer(name, instance, true, scriptWrites, path.Join(dir, c.probe))
		return answer == "yes", ok
	}
	tasks, ok := can(layout.TasksDir())
	if !ok {
		return
	}
	modules, _ := can(layout.ModulesWorkspace())
	share, _ := can(layout.Share(box))
	switch {
	case readWrite && !tasks:
		c.add(Fail, name, "cannot write the workspace, though its box says read-write; %s", devices)
	case !readWrite && tasks:
		c.add(Fail, name, "writes the workspace, though its box does not say read-write; %s", devices)
	case modules:
		c.add(Fail, name, "writes the modules' folders %s; %s", layout.ModulesWorkspace(), devices)
	case !share:
		c.add(Fail, name, "cannot write its share folder %s; see: ls -ld %s", layout.Share(box), layout.Share(box))
	case readWrite:
		c.add(OK, name, "writes the workspace and its share folder, not the modules' folders")
	default:
		c.add(OK, name, "writes its share folder, not the workspace")
	}
	listing, err := c.inside(instance, true, scriptLists, layout.StatesDir())
	seen := strings.Fields(strings.TrimSuffix(listing, "."))
	switch {
	case err != nil:
		c.add(Fail, name, "cannot run a command in %s: %s", instance, firstLine(listing, err))
	case len(seen) == 0:
		c.add(Fail, name, "sees no state folder in %s; %s", layout.StatesDir(), devices)
	case len(seen) == 1 && seen[0] == box:
		c.add(OK, name, "sees only its own state")
	default:
		c.add(Fail, name, "sees the state of %s, want only %s; %s", strings.Join(seen, ", "), box, devices)
	}
}

// protected checks that each path the box's recipe protects is a
// read-only mount of its own.
func (c instanceChecks) protected(name, instance, box string) {
	list, err := c.inside(instance, false, scriptProtected)
	if err != nil {
		return // the write checks above said already that commands do not run
	}
	for _, rel := range strings.Split(strings.TrimSuffix(list, "."), "\n") {
		if rel = strings.TrimSpace(rel); rel == "" {
			continue
		}
		answer, ok := c.answer(name, instance, false, scriptLocked, path.Join(c.host.Layout.BoxState(box), rel))
		switch {
		case !ok:
		case answer == "locked":
			c.add(OK, name, "%s is locked", rel)
		case answer == "missing":
			c.add(Skip, name, "%s is protected but not written yet", rel)
		default:
			c.add(Fail, name, "%s is protected but not locked; see: incus exec %s --project %s -- systemctl status claw-protect", rel, instance, c.project)
		}
	}
}

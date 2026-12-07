package setup

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"blockclaw/internal/secrets"
)

// pretendInstance is a box's instance as the deep checks see it
// through incus.
type pretendInstance struct {
	state, kind, network string
	// looksUp and pings are what the instance answers to a name lookup
	// and a ping outside: yes or no.
	looksUp, pings string
	// writable lists the folders the agent's user may write.
	writable []string
	// states lists what the agent's user sees in the state folder.
	states []string
	// protected maps a protected path to locked, open or missing.
	protected map[string]string
	// broken makes every command inside fail.
	broken bool
}

// deepHost is a pretend host on which doctor --deep finds nothing wrong:
// two boxes, one online and one offline, each behaving as it should.
type deepHost struct {
	*machine
	units     map[string]map[string]string // unit -> property -> value
	journal   string                       // what journalctl prints
	kernelLog string                       // what journalctl --dmesg prints
	instances map[string]*pretendInstance
	gateway   *httptest.Server
	// probes are the files the agent's user was asked to create.
	probes []string
}

func newDeepHost(t *testing.T) *deepHost {
	t.Helper()
	m := newMachine(t)
	if err := m.bootstrap(t, BootstrapOptions{}); err != nil {
		t.Fatal(err)
	}
	m.write("/sys/kernel/security/apparmor/profiles", "claw (enforce)\nclaw-litellm (enforce)\n")
	m.host.Secrets.Seal(context.Background(), secrets.Secret{Name: "litellm_key", Kind: secrets.KindSecret, Value: "a-long-sealed-value",
		Targets: []secrets.Target{{Kind: secrets.TargetGateway}}})
	m.projectKeys["restricted"] = "true"
	for _, unit := range []string{"claw.service", "claw-litellm.service", "claw-offline-net.service"} {
		m.activeUnits[unit] = true
	}

	// The services' processes.
	m.write("/proc/100/status", "Name:\tclaw\nUid:\t961\t961\t961\t961\nNoNewPrivs:\t1\n")
	m.write("/proc/100/attr/current", "claw (enforce)\n")
	os.MkdirAll(filepath.Join(m.root, "/proc/100/root/run/credentials/claw.service"), 0o700)
	m.write("/proc/200/attr/current", "claw-litellm (enforce)\n")

	h := &deepHost{machine: m,
		units: map[string]map[string]string{
			"claw.service":         {"MainPID": "100", "WatchdogUSec": "3min", "NRestarts": "0"},
			"claw-litellm.service": {"MainPID": "200"},
		},
		instances: map[string]*pretendInstance{
			"claw-default": {state: "RUNNING", kind: "CONTAINER", network: "incusbr-961", looksUp: "yes", pings: "yes",
				writable: []string{"/home/claw/.claw/share/default"}, states: []string{"default"},
				protected: map[string]string{".config/app/settings.json": "locked", ".config/app/later.json": "missing"}},
			"claw-quiet": {state: "RUNNING", kind: "VIRTUAL-MACHINE", network: "claw-offline", looksUp: "no", pings: "no",
				writable: []string{"/home/claw/.claw/share/quiet"}, states: []string{"quiet"}},
		},
	}
	h.gateway = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/liveliness" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.gateway.Close)
	old := gatewayHealth
	gatewayHealth = h.gateway.URL + "/health/liveliness"
	t.Cleanup(func() { gatewayHealth = old })

	// The exposed port answers.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	m.write("/etc/claw/boxes/quiet/box.yaml", "type: vm\nimage: images:debian/13\ninternet: false\nexpose: ["+strconv.Itoa(port)+"]\n")

	m.answer = h.answer
	return h
}

// answer stands in for systemctl show, journalctl and incus list, config show and exec.
func (h *deepHost) answer(name string, args []string) ([]byte, bool, error) {
	line := name + " " + strings.Join(args, " ")
	fail := func() ([]byte, bool, error) { return []byte("it failed"), true, os.ErrInvalid }
	switch {
	case name == "systemctl" && args[0] == "show":
		return []byte(h.units[args[len(args)-1]][args[2]] + "\n"), true, nil
	case strings.HasPrefix(line, "journalctl --dmesg"):
		return []byte(h.kernelLog), true, nil
	case name == "journalctl":
		return []byte(h.journal), true, nil
	case strings.HasPrefix(line, "incus list"):
		var rows []string
		for instance, pretend := range h.instances {
			rows = append(rows, instance+","+pretend.state+","+pretend.kind)
		}
		return []byte(strings.Join(rows, "\n") + "\n"), true, nil
	case strings.HasPrefix(line, "incus config show"):
		pretend := h.instances[args[4]]
		return []byte("devices:\n  eth0:\n    network: " + pretend.network + "\n    type: nic\n"), true, nil
	case strings.HasPrefix(line, "incus exec"):
		pretend := h.instances[args[3]]
		if pretend == nil || pretend.broken {
			return fail()
		}
		dash := slices.Index(args, "--")
		script, rest := args[dash+3], args[dash+5:]
		agent := slices.Contains(args[:dash], "--user")
		return []byte(h.inside(pretend, agent, script, rest)), true, nil
	}
	return nil, false, nil
}

// inside answers a script the way a pretend instance would.
func (h *deepHost) inside(pretend *pretendInstance, agent bool, script string, args []string) string {
	switch script {
	case scriptLooksUp:
		return pretend.looksUp + "\n"
	case scriptPings:
		return pretend.pings + "\n"
	case scriptWrites:
		h.probes = append(h.probes, args[0])
		if agent && slices.Contains(pretend.writable, path.Dir(args[0])) {
			return "yes\n"
		}
		return "no\n"
	case scriptLists:
		return strings.Join(append(slices.Clone(pretend.states), "."), "\n")
	case scriptProtected:
		var list []string
		for rel := range pretend.protected {
			list = append(list, rel)
		}
		slices.Sort(list)
		return strings.Join(append(list, "."), "\n")
	case scriptLocked:
		for rel, answer := range pretend.protected {
			if strings.HasSuffix(args[0], "/"+rel) {
				return answer + "\n"
			}
		}
	}
	return "unexpected\n"
}

func (h *deepHost) deep(t *testing.T) string {
	t.Helper()
	report, err := h.host.DeepDoctor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report.String()
}

// One report, one format: --deep prints exactly the plain doctor's lines,
// then its own in the same form, each with a status the doctor uses.
func TestDeepDoctorIsThePlainReportAndMoreLinesInTheSameForm(t *testing.T) {
	h := newDeepHost(t)
	plain := h.host.Doctor(context.Background()).String()
	deep := h.deep(t)
	if !strings.HasPrefix(deep, plain+"\n") {
		t.Fatalf("the deep report does not start with the plain one.\nplain:\n%s\ndeep:\n%s", plain, deep)
	}
	extra := strings.Split(strings.TrimPrefix(deep, plain+"\n"), "\n")
	if len(extra) < 10 {
		t.Fatalf("too few deep lines:\n%s", deep)
	}
	form := regexp.MustCompile(`^(ok   |warn |FAIL |skip ) [^:]+(: .+)?$`)
	for _, line := range append(strings.Split(plain, "\n"), extra...) {
		if !form.MatchString(line) {
			t.Errorf("a line not in the doctor's form: %q", line)
		}
	}
}

func TestDeepDoctorPassesAHealthyHost(t *testing.T) {
	h := newDeepHost(t)
	h.commands = nil
	report, err := h.host.DeepDoctor(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	text := report.String()
	for _, want := range []string{
		"ok    service: claw.service runs as claw, with no new privileges, under its AppArmor profile, with its credentials",
		"ok    service: claw-litellm.service runs under its AppArmor profile",
		"ok    service: claw-offline-net.service is active",
		"ok    watchdog: set to 3min, and it did not fire in the last day",
		"ok    restarts: claw.service restarted 0 times",
		"ok    model gateway: answers on http://127.0.0.1:4000",
		"ok    secrets: sealed to the TPM",
		"ok    boxes: virtual machines",
		"ok    secrets in files: no secret's value lies in /etc/claw",
		"ok    shipped files: the kernel's and every module's settings and every shipped job",
		"ok    guide: its documents are this Claw's",
		"ok    /home/claw/.claw/share",
		"ok    /var/lib/claw/incus",
		"ok    workspace ACL",
		"ok    AppArmor profile dnsmasq: no complaint in the last week",
		"ok    box default: claw-default is running, a container on incusbr-961",
		"ok    box default: looks names up",
		"ok    box default: writes its share folder, not the workspace",
		"ok    box default: sees only its own state",
		"ok    box default: .config/app/settings.json is locked",
		"skip  box default: .config/app/later.json is protected but not written yet",
		"ok    box quiet: claw-quiet is running, a vm on claw-offline",
		"ok    box quiet: cannot look names up or reach the internet",
		"ok    box quiet: port ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if report.Failed() {
		t.Errorf("a healthy host failed:\n%s", text)
	}
	for _, probe := range h.probes {
		if !strings.HasPrefix(path.Base(probe), ".doctor-") {
			t.Errorf("a probe not named .doctor-<random>: %s", probe)
		}
	}
	if changing := h.changing(); len(changing) > 0 {
		// Everything it runs only looks: journalctl, systemctl show,
		// systemd-creds, incus list, config show and exec.
		for _, command := range changing {
			if !regexp.MustCompile(`^(journalctl|systemctl show|systemd-creds has-tpm2|incus (list|config show|exec))( |$)`).MatchString(command) {
				t.Errorf("doctor --deep ran a command that changes the host: %s", command)
			}
		}
	}
}

// Each deep check, broken on its own, says what is wrong and what to look
// at.
func TestDeepDoctorNamesWhatIsWrongAndWhereToLook(t *testing.T) {
	for _, c := range []struct {
		name   string
		breaks func(h *deepHost)
		want   string
	}{
		{"Claw may gain privileges", func(h *deepHost) {
			h.write("/proc/100/status", "Uid:\t961\t961\t961\t961\nNoNewPrivs:\t0\n")
		}, "FAIL  service: claw.service may gain privileges; see: NoNewPrivileges=yes"},
		{"Claw runs as root", func(h *deepHost) {
			h.write("/proc/100/status", "Uid:\t0\t0\t0\t0\nNoNewPrivs:\t1\n")
		}, "FAIL  service: claw.service runs as uid [0 0 0 0], want 961 (claw); see: User="},
		{"Claw is unconfined", func(h *deepHost) { h.write("/proc/100/attr/current", "unconfined\n") },
			`FAIL  service: claw.service runs under AppArmor "unconfined", want the profile claw; see: aa-status`},
		{"the gateway is unconfined", func(h *deepHost) { h.write("/proc/200/attr/current", "claw (enforce)\n") },
			`FAIL  service: claw-litellm.service runs under AppArmor "claw (enforce)", want the profile claw-litellm`},
		{"no credentials", func(h *deepHost) { os.RemoveAll(filepath.Join(h.root, "/proc/100/root")) },
			"FAIL  service: claw.service has no credentials folder from systemd; see: ImportCredential="},
		{"Claw does not run", func(h *deepHost) { h.units["claw.service"]["MainPID"] = "0" },
			"skip  service: claw.service has no process to look at; it is not running"},
		{"offline network unit", func(h *deepHost) { delete(h.activeUnits, "claw-offline-net.service") },
			"FAIL  service: claw-offline-net.service is not active"},
		{"no watchdog", func(h *deepHost) { h.units["claw.service"]["WatchdogUSec"] = "0" },
			"FAIL  watchdog: not set, so a hung Claw is never restarted; see: WatchdogSec="},
		{"the watchdog fired", func(h *deepHost) { h.journal = "claw.service: Watchdog timeout (limit 3min)!\n" },
			"warn  watchdog: set to 3min, and it fired in the last day; see: journalctl -u claw"},
		{"many restarts", func(h *deepHost) { h.units["claw.service"]["NRestarts"] = "7" },
			"warn  restarts: claw.service restarted 7 times"},
		{"the gateway does not answer", func(h *deepHost) { h.gateway.Close() },
			"FAIL  model gateway: does not answer on http://127.0.0.1:4000"},
		{"no TPM", func(h *deepHost) { os.Remove(filepath.Join(h.root, "/dev/tpmrm0")) },
			"warn  secrets: sealed with the host key: root on this machine (and a VPS provider) could decrypt them"},
		{"no KVM, and a box that is still a virtual machine", func(h *deepHost) { h.noKVM = true },
			"FAIL  box quiet: claw-quiet is a virtual-machine, its box wants a container standing in for a vm (no KVM); run: sudo claw abilities rebuild quiet"},
		{"a secret in a file", func(h *deepHost) {
			h.write("/home/claw/.claw/modules/memory/note.md", "key: a-long-sealed-value\n")
		}, "FAIL  secrets in files: /home/claw/.claw/modules/memory/note.md holds litellm_key; delete the value"},
		{"a shipped job missing", func(h *deepHost) { os.Remove(filepath.Join(h.root, "/etc/claw/jobs/evening.yaml")) },
			"FAIL  shipped files: /etc/claw/jobs/evening.yaml missing"},
		{"a stale guide", func(h *deepHost) {
			h.write("/etc/claw/skills/claw-guide/docs/security.md", "old\n")
		}, "warn  guide: its documents differ from this Claw's: docs/security.md; run: sudo claw bootstrap --update"},
		{"a workspace folder open to all", func(h *deepHost) {
			os.Chmod(filepath.Join(h.root, "/home/claw/.claw/tasks"), 0o777)
		}, "FAIL  /home/claw/.claw/tasks: want mode 755 (mode 777); run: sudo claw bootstrap"},
		{"no ACL", func(h *deepHost) { h.acl = false },
			"FAIL  workspace ACL: /home/claw/.claw does not give claw every file made in it; see: getfacl"},
		{"an old module folder", func(h *deepHost) { os.MkdirAll(filepath.Join(h.root, "/home/claw/memory"), 0o755) },
			"FAIL  module folders: /home/claw/memory left where an older Claw kept it"},
		{"complaints", func(h *deepHost) {
			h.kernelLog = `audit: apparmor="ALLOWED" operation="open" profile="claw" name="/x"` + "\n" +
				`audit: apparmor="DENIED" operation="open" profile="dnsmasq//helper" name="/y"` + "\n" +
				`audit: apparmor="ALLOWED" operation="open" profile="claw-litellm-other" name="/z"` + "\n"
		}, "warn  AppArmor profile claw: 1 complaint(s) in the last week; see: journalctl -k --since -7d"},
		{"a stopped instance", func(h *deepHost) { h.instances["claw-default"].state = "STOPPED" },
			"FAIL  box default: claw-default is stopped; see: sudo claw status, then run: sudo claw abilities rebuild default"},
		{"a missing instance", func(h *deepHost) { delete(h.instances, "claw-quiet") },
			"FAIL  box quiet: claw-quiet is missing"},
		{"the wrong type", func(h *deepHost) { h.instances["claw-quiet"].kind = "CONTAINER" },
			"FAIL  box quiet: claw-quiet is a container, its box wants a vm"},
		{"the wrong network", func(h *deepHost) { h.instances["claw-quiet"].network = "incusbr-961" },
			"FAIL  box quiet: claw-quiet is on incusbr-961, want claw-offline"},
		{"an offline instance looks names up", func(h *deepHost) { h.instances["claw-quiet"].looksUp = "yes" },
			"FAIL  box quiet: looks names up although its box is offline"},
		{"an offline instance reaches out", func(h *deepHost) { h.instances["claw-quiet"].pings = "yes" },
			"FAIL  box quiet: reaches the internet although its box is offline; see: sudo nft list table inet claw"},
		{"an online instance cannot look names up", func(h *deepHost) { h.instances["claw-default"].looksUp = "no" },
			"warn  box default: cannot look names up although its box is online"},
		{"an instance writes the workspace", func(h *deepHost) {
			h.instances["claw-default"].writable = append(h.instances["claw-default"].writable, "/home/claw/.claw/tasks")
		}, "FAIL  box default: writes the workspace, though its box does not say read-write; see: incus config device show"},
		{"an instance writes the modules' folders", func(h *deepHost) {
			h.instances["claw-default"].writable = append(h.instances["claw-default"].writable, "/home/claw/.claw/modules")
		}, "FAIL  box default: writes the modules' folders"},
		{"an instance cannot write its share", func(h *deepHost) { h.instances["claw-default"].writable = nil },
			"FAIL  box default: cannot write its share folder /home/claw/.claw/share/default"},
		{"an instance sees another's state", func(h *deepHost) { h.instances["claw-default"].states = []string{"default", "quiet"} },
			"FAIL  box default: sees the state of default, quiet, want only default"},
		{"a protected path is open", func(h *deepHost) {
			h.instances["claw-default"].protected[".config/app/settings.json"] = "open"
		}, "FAIL  box default: .config/app/settings.json is protected but not locked; see: incus exec claw-default"},
		{"an instance runs nothing", func(h *deepHost) { h.instances["claw-default"].broken = true },
			"FAIL  box default: cannot run a command in claw-default: it failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newDeepHost(t)
			c.breaks(h)
			text := h.deep(t)
			if !strings.Contains(text, c.want) {
				t.Errorf("the report lacks %q:\n%s", c.want, text)
			}
		})
	}
}

// Without KVM a box that asks for a virtual machine runs in a container,
// and doctor says so: a warning, with what it means.
func TestDoctorStatesThatBoxesAreContainersWithoutKVM(t *testing.T) {
	h := newDeepHost(t)
	h.noKVM = true
	h.instances["claw-quiet"].kind = "CONTAINER"
	text := h.deep(t)
	for _, want := range []string{
		"warn  boxes: containers (no KVM): a kernel exploit inside a box could reach the host",
		"ok    box quiet: claw-quiet is running, a container standing in for a vm (no KVM) on claw-offline",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "FAIL") {
		t.Errorf("a host without KVM failed:\n%s", text)
	}
}

// Without AppArmor (a VPS whose bootloader is not the owner's) the
// services run without their profiles: doctor warns, once, and the deep
// checks do not fail them for it.
func TestDoctorWarnsWithoutAppArmorAndDoesNotFailTheServicesForIt(t *testing.T) {
	h := newDeepHost(t)
	h.write("/sys/kernel/security/lsm", "lockdown,capability,landlock,yama,bpf")
	os.Remove(filepath.Join(h.root, loadedProfiles))
	h.write("/proc/100/attr/current", "unconfined\n")
	h.write("/proc/200/attr/current", "unconfined\n")
	text := h.deep(t)
	for _, want := range []string{
		"warn  AppArmor: not active, so Claw and its gateway run without their AppArmor profiles",
		"ok    service: claw.service runs as claw, with no new privileges, with its credentials (AppArmor is off)",
		"ok    service: claw-litellm.service runs (AppArmor is off)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "FAIL") {
		t.Errorf("a host without AppArmor failed:\n%s", text)
	}
}

func TestDeepDoctorChecksThatAnExposedPortAnswers(t *testing.T) {
	h := newDeepHost(t)
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	port := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	h.write("/etc/claw/boxes/quiet/box.yaml", "type: vm\nimage: images:debian/13\ninternet: false\nexpose: ["+strconv.Itoa(port)+"]\n")
	if text, want := h.deep(t), "FAIL  box quiet: port "+strconv.Itoa(port)+" does not answer on 127.0.0.1:"; !strings.Contains(text, want) {
		t.Errorf("the report lacks %q:\n%s", want, text)
	}
}

func TestDeepDoctorRefusesWithoutRootBeforeItChecksAnything(t *testing.T) {
	h := newDeepHost(t)
	h.host.AsRoot = func() bool { return false }
	h.commands = nil
	report, err := h.host.DeepDoctor(context.Background())
	if err == nil || !strings.Contains(err.Error(), "run: sudo claw doctor --deep") || report != nil || len(h.commands) > 0 {
		t.Errorf("err %v, report %v, commands %v", err, report, h.commands)
	}
}

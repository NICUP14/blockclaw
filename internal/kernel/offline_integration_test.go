package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/vm"
)

// A box without internet, for real. A developer's restricted Incus
// project can neither create a bridge nor reach claw-offline, so the
// test brings its own Incus: a container of the project with nesting runs
// a second Incus daemon, which has the two bridges bootstrap makes (the
// online one with address translation, claw-offline without, which
// asks no server upstream for names) and loads Claw's firewall table
// for it, etc/offline.nft. The kernel's Incus client is pointed at that
// daemon, and the test's folders are mounted into the container at the
// same path, so the kernel's mounts work there unchanged. Everything is
// deleted with the container.

// offlineBox is the new box the agent makes without internet.
const offlineBox = "itoffline"

// zabblyKey is the fingerprint of the key that signs the Incus packages
// the nested daemon is installed from. Debian 13's own Incus (6.0.4)
// cannot mount a folder read-only from inside a container, which every
// instance's workspace needs.
const zabblyKey = "4EFC590696CB15B87C73A3AD82CC8797C838DCFD"

// nestedSetup installs and configures the nested Incus. $1 is the uid
// and $2 the gid tools run as; the firewall table comes on standard input.
const nestedSetup = `set -eu
export DEBIAN_FRONTEND=noninteractive
cat > /etc/claw-offline.nft
apt-get update -qq
apt-get install --yes --no-install-recommends -qq curl ca-certificates gpg nftables >/dev/null
mkdir -p /etc/apt/keyrings
curl -fsSL https://pkgs.zabbly.com/key.asc -o /etc/apt/keyrings/zabbly.asc
GNUPGHOME=$(mktemp -d) gpg --show-keys --with-colons /etc/apt/keyrings/zabbly.asc | grep -q "^fpr:*:` + zabblyKey + `:" || { echo "the Zabbly key has an unexpected fingerprint"; exit 1; }
cat > /etc/apt/sources.list.d/zabbly-incus-stable.sources <<EOF
Enabled: yes
Types: deb
URIs: https://pkgs.zabbly.com/incus/stable
Suites: trixie
Components: main
Signed-By: /etc/apt/keyrings/zabbly.asc
EOF
apt-get update -qq
apt-get install --yes --no-install-recommends -qq incus >/dev/null
# Nested containers get ids from what this container has, and may map
# the tools' uid and gid to themselves, as the developer's project does.
printf 'root:1000000:65536\nroot:%s:1\n' "$1" > /etc/subuid
printf 'root:1000000:65536\nroot:%s:1\n' "$2" > /etc/subgid
systemctl restart incus
incus admin init --auto --storage-backend=dir --network-address=0.0.0.0 --network-port=8443
incus network create "$3" ipv4.address=auto ipv4.nat=true ipv6.address=none
incus network create ` + vm.OfflineNetworkName + ` ipv4.address=auto ipv4.nat=false ipv6.address=none raw.dnsmasq=no-resolv
incus profile device set default eth0 network="$3"
incus profile set default raw.idmap="uid $1 $1
gid $2 $2"
nft --file /etc/claw-offline.nft
`

// nestedIncus starts the nested Incus, mounts root into it and points the
// client configuration at confDir to it. It returns a function that runs
// incus against the nested daemon.
func nestedIncus(t *testing.T, root, confDir string) (incus func(args ...string) (string, error), outer string) {
	t.Helper()
	outer = fmt.Sprintf("itnest-%d", time.Now().UnixNano()%1_000_000)
	if output, err := exec.Command("incus", "launch", "images:debian/13", outer, "--config", "security.nesting=true").CombinedOutput(); err != nil {
		t.Fatalf("launching the container for the nested Incus: %v\n%s", err, output)
	}
	t.Cleanup(func() { exec.Command("incus", "delete", "--force", outer).Run() })
	if output, err := exec.Command("incus", "config", "device", "add", outer, "testroot", "disk", "source="+root, "path="+root).CombinedOutput(); err != nil {
		t.Fatalf("mounting the test's folders into %s: %v\n%s", outer, err, output)
	}
	table, err := os.ReadFile(filepath.Join("..", "..", "etc", "offline.nft"))
	if err != nil {
		t.Fatal(err)
	}
	// The container's network comes up a moment after it starts.
	address := ""
	for deadline := time.Now().Add(2 * time.Minute); address == "" && time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		listed, _ := exec.Command("incus", "list", outer, "--columns=4", "--format=csv").Output()
		address, _, _ = strings.Cut(strings.TrimSpace(string(listed)), " ")
	}
	if address == "" {
		t.Fatalf("%s got no address", outer)
	}
	setup := exec.Command("incus", "exec", outer, "--", "sh", "-c", nestedSetup, "sh",
		fmt.Sprint(os.Getuid()), fmt.Sprint(os.Getgid()), vm.UserNetworkName(os.Getuid()))
	setup.Stdin = strings.NewReader(string(table))
	if output, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("setting up the nested Incus: %v\n%s", err, output)
	}

	token, err := exec.Command("incus", "exec", outer, "--", "incus", "config", "trust", "add", "claw-test", "--quiet").Output()
	if err != nil {
		t.Fatalf("making a trust token: %v", err)
	}
	if err := os.MkdirAll(confDir, 0o700); err != nil {
		t.Fatal(err)
	}
	incus = func(args ...string) (string, error) {
		cmd := exec.Command("incus", args...)
		cmd.Env = append(os.Environ(), "INCUS_CONF="+confDir)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	if output, err := incus("remote", "add", "nested", "https://"+address+":8443", "--token", strings.TrimSpace(string(token)), "--accept-certificate"); err != nil {
		t.Fatalf("adding the nested Incus as a remote: %v\n%s", err, output)
	}
	if output, err := incus("remote", "switch", "nested"); err != nil {
		t.Fatalf("switching to the nested Incus: %v\n%s", err, output)
	}
	return incus, outer
}

// networkWatch records each network an instance is on, in order, by
// looking every half second.
type networkWatch struct {
	mu   sync.Mutex
	seen []string
}

func (n *networkWatch) run(ctx context.Context, incus func(args ...string) (string, error), instance string) {
	for ctx.Err() == nil {
		if output, err := incus("query", "/1.0/instances/"+instance); err == nil {
			var listed struct {
				Devices map[string]map[string]string `json:"expanded_devices"`
			}
			if json.Unmarshal([]byte(output), &listed) == nil {
				for _, device := range listed.Devices {
					if device["type"] == "nic" {
						n.note(device["network"])
					}
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (n *networkWatch) note(network string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.seen) == 0 || n.seen[len(n.seen)-1] != network {
		n.seen = append(n.seen, network)
	}
}

func (n *networkWatch) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	seen := n.seen
	n.seen = nil
	return seen
}

func TestRealAgentInstallsIntoANewBoxWithoutInternet(t *testing.T) {
	realIncus(t)
	var incus func(args ...string) (string, error)
	var outer string
	started := time.Now()
	w := realWorld(t, map[string]string{"box.yaml": "type: container\nimage: images:debian/13\ninternet: true\n"},
		func(layout *paths.Layout) {
			incus, outer = nestedIncus(t, filepath.Dir(layout.Etc), layout.IncusConf())
		})
	t.Logf("the nested Incus was ready in %s", time.Since(started).Round(time.Second))
	w.waitBuiltWithin(15 * time.Minute)
	instance := "claw-" + offlineBox
	online, offline := vm.UserNetworkName(os.Getuid()), vm.OfflineNetworkName

	watchCtx, stopWatching := context.WithCancel(context.Background())
	defer stopWatching()
	watch := &networkWatch{}
	go watch.run(watchCtx, incus, instance)

	// --- 1. The agent installs a server from PyPI into a new box
	// without internet; the next task, which the new box reaches, calls it.
	var installed, now string
	w.brain.agent = func(request provider.Request) provider.Response {
		if strings.Contains(goal(request), "what time is it in Tokyo") {
			if turns(request) == 0 {
				return tool(offlineBox, `{"action":"`+timeServer+`.get_current_time","arguments":{"timezone":"Asia/Tokyo"}}`)
			}
			now = lastText(request)
			return text("Told the time.")
		}
		if turns(request) == 0 {
			return tool("abilities", `{"action":"install","arguments":{"kind":"mcp","source":"pypi:`+timeServer+`==`+timeServerVersion+`",`+
				`"box":"`+offlineBox+`","description":"Tell the time in any time zone"}}`)
		}
		installed = lastText(request)
		return text("Step one done.")
	}
	started = time.Now()
	w.say("s1", "m1", "install a tool that tells the time")
	w.await("Step one done.", 25*time.Minute)
	t.Logf("install into a new offline box: %s", time.Since(started).Round(time.Second))
	w.finished(1) // a message to a task still at work would join it
	w.say("s1", "m1b", "what time is it in Tokyo")
	w.await("Told the time.", 5*time.Minute)

	if !strings.Contains(installed, "Installed mcp "+timeServer+" in the "+offlineBox+" box (version "+timeServerVersion+")") {
		t.Fatalf("abilities.install said:\n%s", installed)
	}
	if !strings.Contains(now, "Asia/Tokyo") || !strings.Contains(now, `"datetime"`) {
		t.Errorf("the time server answered:\n%s", now)
	}
	spec, err := abilities.ParseInstanceSpec(mustRead(t, filepath.Join(w.layout.StateBoxes(), offlineBox, abilities.BoxFile)))
	if err != nil || spec.Internet {
		t.Errorf("the new box is %+v, %v; want one without internet", spec, err)
	}
	// It was made on the offline bridge, built on the online one (pip
	// fetched the server from PyPI), and taken off again.
	if seen := watch.take(); !followsOnlineBuild(seen, online, offline) {
		t.Errorf("the instance was on %v; want it built on %s and left on %s", seen, online, offline)
	}
	assertNoOutsideNetwork(t, incus, instance, outer)

	// --- 2. A rebuild takes the same route and leaves it offline.
	var rebuilt, nowAgain string
	w.brain.agent = func(request provider.Request) provider.Response {
		switch turns(request) {
		case 0:
			return tool("abilities", `{"action":"rebuild","arguments":{"box":"`+offlineBox+`"}}`)
		case 2:
			rebuilt = lastText(request)
			return tool(offlineBox, `{"action":"`+timeServer+`.get_current_time","arguments":{"timezone":"UTC"}}`)
		case 4:
			nowAgain = lastText(request)
		}
		return text("Step two done.")
	}
	started = time.Now()
	w.say("s2", "m2", "rebuild the time box")
	w.await("Step two done.", 25*time.Minute)
	t.Logf("rebuild of the offline box: %s", time.Since(started).Round(time.Second))
	if !strings.Contains(rebuilt, "was rebuilt from its recipe") || !strings.Contains(nowAgain, "UTC") {
		t.Errorf("abilities.rebuild said:\n%s\nthen the server answered:\n%s", rebuilt, nowAgain)
	}
	if seen := watch.take(); !followsOnlineBuild(seen, online, offline) {
		t.Errorf("during the rebuild the instance was on %v; want it built on %s and left on %s", seen, online, offline)
	}
	assertNoOutsideNetwork(t, incus, instance, outer)
}

// followsOnlineBuild reports whether the networks seen end with a build
// online followed by the offline network.
func followsOnlineBuild(seen []string, online, offline string) bool {
	return len(seen) >= 2 && seen[len(seen)-2] == online && seen[len(seen)-1] == offline
}

// assertNoOutsideNetwork checks that an instance is on the offline bridge
// and reaches nothing outside, by name or by address, while the container
// that holds the nested Incus does.
func assertNoOutsideNetwork(t *testing.T, incus func(args ...string) (string, error), instance, outer string) {
	t.Helper()
	if output, err := incus("query", "/1.0/instances/"+instance); err != nil || !strings.Contains(output, `"network": "`+vm.OfflineNetworkName+`"`) {
		t.Errorf("%s is not on %s: %v\n%.600s", instance, vm.OfflineNetworkName, err, output)
	}
	// The marker is put together when it is printed, so that a traceback
	// quoting the line does not hold it.
	const fetch = `python3 -c 'import urllib.request; urllib.request.urlopen("https://pypi.org/simple/", timeout=10); print("FETCH" + "ED")'`
	const byAddress = `timeout 10 bash -c '</dev/tcp/1.1.1.1/443' && echo CONNECTED`
	output, _ := incus("exec", instance, "--", "su", "agent", "-s", "/bin/sh", "-c", fetch+"; "+byAddress+"; echo checked")
	if strings.Contains(output, "FETCHED") || strings.Contains(output, "CONNECTED") || !strings.Contains(output, "checked") {
		t.Errorf("%s reaches outside:\n%s", instance, output)
	}
	// Without this, the failures above might be the developer's network.
	if control, err := exec.Command("incus", "exec", outer, "--", "timeout", "10", "bash", "-c", "</dev/tcp/1.1.1.1/443").CombinedOutput(); err != nil {
		t.Errorf("the nested Incus's own container cannot reach 1.1.1.1:443 either (%v: %s), so the check proves nothing", err, control)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

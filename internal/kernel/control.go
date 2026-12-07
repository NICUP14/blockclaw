package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"blockclaw/internal/abilities"
	"blockclaw/internal/contract"
	"blockclaw/internal/paths"
	"blockclaw/internal/store"
)

// The control socket is how the command line reaches the running kernel.
// `claw abilities add` and the agent's abilities.install end up in the same
// install function this way, in the same process, with the same checks,
// and `claw <command> …` reaches a module's own commands.

// ControlRequest is one command from the command line.
type ControlRequest struct {
	// Command names what to do, such as "abilities.add" or "status".
	Command string `json:"command"`
	// Args are the command's named arguments.
	Args map[string]string `json:"args,omitempty"`
	// Words are the further words of a module's command on the command
	// line, in order, without its named arguments. The first may name a
	// subcommand (contract.Command.Name).
	Words []string `json:"words,omitempty"`
	// Archive is a gzipped tar of a local file or folder that the command
	// refers to. The kernel runs as another user and cannot read the
	// caller's files, so the command line sends them along.
	Archive []byte `json:"archive,omitempty"`
}

// ControlResponse is the kernel's answer: text to print, or an error.
type ControlResponse struct {
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

const (
	controlPath = "/v1/control"
	// controlTimeout bounds one command; installs and rebuilds are slow.
	controlTimeout = 90 * time.Minute
)

// serveControl listens on the control socket until ctx is cancelled.
func (k *Kernel) serveControl(ctx context.Context) (io.Closer, error) {
	socket := k.layout.ControlSocket()
	if err := os.MkdirAll(filepath.Dir(socket), 0o750); err != nil {
		return nil, fmt.Errorf("creating the control socket's folder: %w", err)
	}
	// A socket left behind by a kernel that was killed would block the bind.
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("listening on the control socket: %w", err)
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		listener.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST "+controlPath, k.controlHandler)
	server := &http.Server{
		Handler: mux,
		// The peer's identity is attached to each connection so the
		// handler can check who is asking.
		ConnContext: func(ctx context.Context, connection net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, peerUID(connection))
		},
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			k.logger.Error("the control socket stopped", "error", err)
		}
	}()
	return closerFunc(func() error {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}), nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// controlWork counts the control commands being carried out, so that
// shutting down waits for them before the databases they use are closed.
type controlWork struct {
	mu      sync.Mutex
	closing bool
	running sync.WaitGroup
}

// begin registers a command, or reports false when the kernel is stopping
// and takes no new ones.
func (c *controlWork) begin() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return false
	}
	c.running.Add(1)
	return true
}

func (c *controlWork) end() { c.running.Done() }

// stop takes no new commands and waits up to limit for those running,
// which see their context cancelled. It reports whether they all ended.
func (c *controlWork) stop(limit time.Duration) bool {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		c.running.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return true
	case <-time.After(limit):
		return false
	}
}

type peerKey struct{}

// peerUID returns the user id of the process on the other end of a unix
// socket connection, or -1 when it cannot be told.
func peerUID(connection net.Conn) int {
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return -1
	}
	raw, err := unixConnection.SyscallConn()
	if err != nil {
		return -1
	}
	uid := -1
	raw.Control(func(descriptor uintptr) {
		if credentials, err := syscall.GetsockoptUcred(int(descriptor), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
			uid = int(credentials.Uid)
		}
	})
	return uid
}

func (k *Kernel) controlHandler(w http.ResponseWriter, r *http.Request) {
	if !k.controls.begin() {
		writeControl(w, http.StatusServiceUnavailable, ControlResponse{Error: "Claw is stopping; try again once it has started"})
		return
	}
	defer k.controls.end()
	// Only root and the kernel's own user may give commands. File
	// permissions already say so; this is the second lock.
	if uid, _ := r.Context().Value(peerKey{}).(int); uid != 0 && uid != os.Getuid() {
		writeControl(w, http.StatusForbidden, ControlResponse{Error: "only root or the claw user may control the kernel; use sudo"})
		return
	}
	var request ControlRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, abilities.MaxArchive*2)).Decode(&request); err != nil {
		writeControl(w, http.StatusBadRequest, ControlResponse{Error: "the request could not be read: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), controlTimeout)
	defer cancel()

	text, err := k.control(ctx, request)
	if err != nil {
		writeControl(w, http.StatusOK, ControlResponse{Text: text, Error: err.Error()})
		return
	}
	writeControl(w, http.StatusOK, ControlResponse{Text: text})
}

func writeControl(w http.ResponseWriter, status int, response ControlResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(response)
}

// control carries out one command: the kernel's own, the ability
// system's (abilities.*), or a module's.
func (k *Kernel) control(ctx context.Context, request ControlRequest) (string, error) {
	switch request.Command {
	case "status":
		return k.StatusText(), nil
	case "health":
		// The command line checks the host itself, with more rights
		// than the kernel has; it asks only for what the kernel sees.
		return k.RuntimeHealth(ctx), nil
	}
	if strings.HasPrefix(request.Command, "abilities.") {
		return k.controlAbilities(ctx, request)
	}
	return k.controlModule(ctx, request)
}

// controlModule carries out a module's command. "claw a b c" is the
// command a.b with argument c when a module declares a.b, else a with
// argument "b c"; the named arguments go along as they are.
func (k *Kernel) controlModule(ctx context.Context, request ControlRequest) (string, error) {
	name, words := request.Command, request.Words
	declared := func(name string) bool {
		if _, ok := k.moduleCommands()[name]; ok {
			return true
		}
		return k.switchedOff(name, name) != ""
	}
	if len(words) > 0 && declared(name+"."+words[0]) {
		name, words = name+"."+words[0], words[1:]
	}
	if command, ok := k.moduleCommands()[name]; ok {
		args := request.Args
		if args == nil {
			args = map[string]string{}
		}
		return command.Run(ctx, contract.CommandRequest{Args: args, Argument: strings.Join(words, " "),
			CommandText: func(command string) string { return "claw " + command }})
	}
	if off := k.switchedOff(strings.ReplaceAll(name, ".", " "), name); off != "" {
		return "", errors.New(off)
	}
	return "", fmt.Errorf("unknown command %q; run `claw help`", strings.Join(append([]string{request.Command}, request.Words...), " "))
}

// controlAbilities carries out a abilities.* command.
func (k *Kernel) controlAbilities(ctx context.Context, request ControlRequest) (string, error) {
	arg := func(name string) string { return request.Args[name] }
	switch request.Command {
	case "abilities.list":
		return k.abilities.ListText(), nil
	case "abilities.info":
		return k.abilities.InfoText(arg("name"))
	case "abilities.add":
		// A local source arrives packed, because the kernel runs as
		// another user and cannot read the caller's files.
		report, err := k.abilities.Install(ctx, abilities.InstallRequest{
			Kind: arg("kind"), Source: arg("source"), Archive: request.Archive, By: store.InstalledByOwner,
			Box: arg("box"), Internet: arg("internet") == "true", BoxDescription: arg("box_description"),
			Name: arg("name"), Description: arg("description"), Command: arg("command"), Steps: arg("steps"),
		})
		if err != nil {
			return "", err
		}
		return report.Summary(), nil
	case "abilities.remove":
		return k.abilities.Remove(ctx, arg("name"))
	case "abilities.enable":
		return arg("name") + " is enabled.", k.abilities.SetEnabled(arg("name"), true)
	case "abilities.disable":
		return arg("name") + " is disabled.", k.abilities.SetEnabled(arg("name"), false)
	case "abilities.update":
		return k.abilities.Update(ctx, arg("name"))
	case "abilities.pin":
		pinned := arg("pinned") != "false"
		if err := k.abilities.SetPinned(arg("name"), pinned); err != nil {
			return "", err
		}
		if pinned {
			return arg("name") + " is pinned to its current version.", nil
		}
		return arg("name") + " is no longer pinned.", nil
	case "abilities.rebuild":
		if err := k.abilities.Rebuild(ctx, arg("box"), arg("reset_state") == "true"); err != nil {
			return "", err
		}
		return fmt.Sprintf("The %s box was rebuilt from its recipe.", arg("box")), nil
	}
	return "", fmt.Errorf("unknown command %q", request.Command)
}

// Control sends one command to the running kernel and returns its answer.
func Control(ctx context.Context, layout paths.Layout, request ControlRequest) (string, error) {
	socket := layout.ControlSocket()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	body, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://claw"+controlPath, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	call.Header.Set("Content-Type", "application/json")

	answer, err := client.Do(call)
	if err != nil {
		var missing *net.OpError
		if errors.As(err, &missing) && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)) {
			return "", errors.New("the claw service is not running (start it with: sudo systemctl start claw)")
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", errors.New("permission denied on the control socket; run this command with sudo")
		}
		return "", err
	}
	defer answer.Body.Close()

	var response ControlResponse
	if err := json.NewDecoder(answer.Body).Decode(&response); err != nil {
		return "", fmt.Errorf("the kernel's answer could not be read: %w", err)
	}
	if response.Error != "" {
		return response.Text, errors.New(response.Error)
	}
	return response.Text, nil
}

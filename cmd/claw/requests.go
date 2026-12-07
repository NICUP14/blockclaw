package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"

	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
	"blockclaw/internal/setup"
)

// Setup requests: a block's installer (`claw secret request`) and Claw
// (system.request_secret) ask the owner for a secret by filing a request;
// the owner sets them, one after another, with `sudo claw secret setup`.
// One store and one format for both (secrets.FileRequest).

// requestCommand handles `claw secret request`: one request from its
// flags, or a block's whole secrets.yaml with --from. A secret that is
// set already is not requested again.
func requestCommand(layout paths.Layout, sealer *secrets.Sealer, args []string, out io.Writer) error {
	requests, err := parseRequest(args)
	if err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("a request is filed by root, for a block or for yourself; run this with sudo")
	}
	for _, request := range requests {
		if _, err := os.Stat(sealer.Path(request.Name)); err == nil {
			fmt.Fprintf(out, "%s is set already; nothing to request.\n", request.Name)
			continue
		}
		if err := secrets.FileRequest(layout.SecretRequests(), request, true); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%w; %s is made by: sudo claw bootstrap", err, layout.SecretRequests())
			}
			return err
		}
		fmt.Fprintf(out, "Requested %s (%s); set it with: sudo claw secret setup\n", request.Name, targetList(request.Targets))
	}
	return nil
}

// parseRequest reads `request <name> --target T... [--about TEXT]
// [--login [--user NAME]]`, or `request --from <secrets.yaml>`.
func parseRequest(args []string) ([]secrets.Request, error) {
	usage := errors.New("usage: claw secret request <name> --target <target>... [--about \"<text>\"] [--login [--user <name>]], " +
		"or claw secret request --from <secrets.yaml>; see: claw secret help")
	request := secrets.Request{Kind: secrets.KindSecret}
	var from string
	var targets []string
	for i := 0; i < len(args); i++ {
		flagName, value, hasValue := strings.Cut(args[i], "=")
		next := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", flagName)
			}
			i++
			return args[i], nil
		}
		var err error
		switch flagName {
		case "--login", "-login":
			request.Kind = secrets.KindLogin
		case "--target", "-target":
			var target string
			target, err = next()
			targets = append(targets, target)
		case "--about", "-about":
			request.Description, err = next()
		case "--user", "-user":
			request.User, err = next()
		case "--from", "-from":
			from, err = next()
		default:
			if strings.HasPrefix(args[i], "-") || request.Name != "" {
				return nil, usage
			}
			request.Name = args[i]
		}
		if err != nil {
			return nil, err
		}
	}
	if from != "" {
		if request.Name != "" || targets != nil || request.Description != "" || request.User != "" || request.Kind == secrets.KindLogin {
			return nil, errors.New("--from takes the requests from the file, and nothing else; see: claw secret help")
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return nil, err
		}
		requests, err := secrets.ParseRequestFile(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", from, err)
		}
		return requests, nil
	}
	if request.Name == "" {
		return nil, usage
	}
	var err error
	if request.Targets, err = secrets.ParseTargets(targets); err != nil {
		return nil, err
	}
	if err := request.Validate(); err != nil {
		return nil, err
	}
	return []secrets.Request{request}, nil
}

// targetList writes targets on one line, as `claw secret list` does.
func targetList(targets []secrets.Target) string {
	return secrets.Secret{Targets: targets}.TargetList()
}

// prompter asks the owner for one line, shown as they type it, or for a
// value, never shown.
type prompter interface {
	Line(prompt string) (string, error)
	Hidden(prompt string) (string, error)
}

// terminalPrompter asks on the terminal; from a pipe it reads one line
// for each question, as `claw secret set` does.
type terminalPrompter struct{ input *bufio.Reader }

func (p terminalPrompter) Line(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
	}
	line, err := p.input.ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no answer was given on standard input")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (p terminalPrompter) Hidden(prompt string) (string, error) {
	return readSecret(p.input, prompt)
}

// setupSecrets goes through the pending requests one by one, each shown
// and handled the same way whoever asked. The owner types the value, or
// the password, unseen: typing it is the yes. It is sealed with the
// request's targets as `claw secret set` seals, and the request removed.
// An empty answer skips the request, which stays for the next time.
// Nothing of a value is ever written to out. It returns how many it
// sealed.
func setupSecrets(ctx context.Context, dir string, sealer *secrets.Sealer, asker func(secrets.Pending) string, ask prompter, out io.Writer) (int, error) {
	pending, problems := secrets.Requests(dir)
	for _, problem := range problems {
		fmt.Fprintf(out, "Not a request, left alone: %v\n", problem)
	}
	if len(pending) == 0 {
		fmt.Fprintln(out, "No secrets are waiting to be set.")
		return 0, nil
	}
	sealed, skipped := 0, 0
	for i, request := range pending {
		kind := "a single value"
		if request.Kind == secrets.KindLogin {
			kind = "a login: a user name and a password"
		}
		fmt.Fprintf(out, "\n%d of %d: %s asks for %s, %s.\n  It goes to: %s\n", i+1, len(pending), asker(request), request.Name, kind, targetList(request.Targets))
		if request.Description != "" {
			fmt.Fprintf(out, "  %s\n", request.Description)
		}
		if _, err := os.Stat(sealer.Path(request.Name)); err == nil {
			fmt.Fprintf(out, "  It is set already: a value typed now replaces it, with the target above.\n")
		}
		secret := secrets.Secret{Name: request.Name, Kind: request.Kind, Targets: request.Targets, About: request.Description}
		var err error
		if request.Kind == secrets.KindLogin {
			prompt := "User name for " + request.Name + " (Enter to skip): "
			if request.User != "" {
				prompt = "User name for " + request.Name + " [" + request.User + "] (Enter keeps it): "
			}
			if secret.User, err = ask.Line(prompt); err != nil {
				return sealed, err
			}
			if strings.TrimSpace(secret.User) == "" {
				secret.User = request.User
			}
			if secret.User != "" {
				secret.Password, err = ask.Hidden("Password for " + request.Name + ", Enter to skip")
			}
		} else {
			secret.Value, err = ask.Hidden("Value for " + request.Name + ", Enter to skip")
		}
		if err != nil {
			return sealed, err
		}
		skip := secret.Value == ""
		if request.Kind == secrets.KindLogin {
			skip = secret.User == "" || secret.Password == ""
		}
		if skip {
			fmt.Fprintf(out, "Skipped %s: it waits for the next sudo claw secret setup.\n", request.Name)
			skipped++
			continue
		}
		if err := sealer.Seal(ctx, secret); err != nil {
			return sealed, fmt.Errorf("sealing %s: %w", request.Name, err)
		}
		sealed++
		if err := secrets.RemoveRequest(dir, request.Name); err != nil {
			fmt.Fprintf(out, "%s is sealed, but its request could not be removed: %v\n", request.Name, err)
		}
		fmt.Fprintf(out, "Sealed %s %s (%s).\n%s\n", request.Name, sealedTo(ctx, sealer), sealer.Path(request.Name), describeSecret(secret))
	}
	fmt.Fprintf(out, "\n%d set · %d skipped\n", sealed, skipped)
	return sealed, nil
}

// asker says who filed a request, from the account that owns its file:
// root, which is a block's installer when a block's receipt lists the
// secret (or the owner, by hand), or the kernel's user, which is Claw.
func asker(layout paths.Layout) func(secrets.Pending) string {
	claw := -1
	if account, err := user.Lookup(setup.ServiceUser); err == nil {
		claw, _ = strconv.Atoi(account.Uid)
	}
	return func(request secrets.Pending) string {
		switch {
		case request.Owner == 0:
			if block := blockOfSecret(layout, request.Name, 0); block != "" {
				return "the " + block + " block"
			}
			return "root"
		case int(request.Owner) == claw:
			return "Claw"
		}
		return fmt.Sprintf("the account with user id %d", request.Owner)
	}
}

// blockOfSecret finds the block whose receipt lists a secret (blocks/receipt.sh),
// or "". Like blocks/uninstall it trusts only receipts of the account
// root, in their folder of root's, neither a link: /var/lib/claw around
// them is the kernel's user's.
func blockOfSecret(layout paths.Layout, name string, root uint32) string {
	if !rootsAlone(layout.BlockReceipts(), root) {
		return ""
	}
	receipts, _ := filepath.Glob(filepath.Join(layout.BlockReceipts(), "*.installed"))
	for _, receipt := range receipts {
		if !rootsAlone(receipt, root) {
			continue
		}
		data, err := os.ReadFile(receipt)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if fields := strings.Split(line, "\t"); len(fields) >= 2 && fields[0] == "secret" && fields[1] == name {
				return strings.TrimSuffix(filepath.Base(receipt), ".installed")
			}
		}
	}
	return ""
}

// rootsAlone reports whether path is a folder or a plain file, not a link,
// of the account root that no one else may write (blocks/receipt.sh,
// receipt_trusted).
func rootsAlone(path string, root uint32) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !(info.IsDir() || info.Mode().IsRegular()) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == root && info.Mode().Perm()&0o022 == 0
}

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"

	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
)

// secretUsage lists the secret commands and the targets.
const secretUsage = `usage:
  sudo claw secret set <name> --target <target> [--target <target>]... [--about "<text>"]
  sudo claw secret set <name> --login --target <target>... [--about "<text>"]
  sudo claw secret target <name> <target>...
  sudo claw secret disable|enable <name>
  sudo claw secret list
  sudo claw secret remove <name>
  sudo claw secret request <name> --target <target>... [--about "<text>"] [--login [--user <name>]]
  sudo claw secret request --from <secrets.yaml>
  sudo claw secret setup

A request asks you for a secret: a block's installer files its requests
(from the block's secrets.yaml), and Claw files one when a task needs a
secret. setup goes through them one by one: you type each value, or press
Enter to skip it.

A secret holds one value; a login (--login) a user name and a password, by
convention named login_<place>. Each is filled in only at its targets:
  gateway                          the model gateway, and Claw's own model connection
  channel:<name>                   the token of a chat channel in config.yaml
  start:<ability>               a protected ability's start (its env and headers)
  owner                            messages to you in chat, such as a link you open
  tool:<ability.tool>           a tool call's arguments, by name or pattern
  'tool:<ability.tool> at:<place>'      the same, only while the tool acts at that
                                   place, such as at:example.com; your own words,
                                   judged by the classifier from the task's
                                   recent calls, never matched by Claw
Placeholders: ${secret:name}, and for a login ${secret:name.user} and
${secret:name.password}. Setting a secret again keeps its targets and its
line about it unless you give new ones.`

// secretCommand handles `claw secret …`. Secrets are entered here, on
// the host, never through chat, whose history lives on someone else's
// servers. Everything but help needs root: only root reads or changes the
// credential store.
func secretCommand(ctx context.Context, layout paths.Layout, args []string) error {
	if len(args) == 0 {
		return errors.New("secret needs a subcommand: set, target, disable, enable, list, remove, request or setup\n" + secretUsage)
	}
	sealer := secrets.NewSealer()
	asRoot := func() error {
		if os.Geteuid() != 0 {
			return errors.New("secrets are sealed by root; run this with sudo")
		}
		return nil
	}

	switch args[0] {
	case "help":
		fmt.Println(secretUsage)
		return nil

	case "list":
		names, err := sealer.Sealed()
		if err != nil {
			return needsRoot(err)
		}
		if len(names) == 0 {
			fmt.Println("No secrets are set.")
			return nil
		}
		off, unreadable := 0, 0
		for _, name := range names {
			if secret, err := sealer.Read(ctx, name); err != nil {
				fmt.Printf("%s: cannot be read: %v\n", name, needsRoot(err))
				unreadable++
			} else {
				fmt.Println(describeSecret(secret))
				if secret.Disabled {
					off++
				}
			}
		}
		fmt.Println(secretCount(len(names), off, unreadable))
		return nil

	case "request":
		return requestCommand(layout, sealer, args[1:], os.Stdout)

	case "setup":
		if len(args) != 1 {
			return errors.New("usage: sudo claw secret setup")
		}
		if err := asRoot(); err != nil {
			return err
		}
		sealed, err := setupSecrets(ctx, layout.SecretRequests(), sealer, asker(layout), terminalPrompter{bufio.NewReader(os.Stdin)}, os.Stdout)
		if sealed == 0 {
			return err
		}
		return errors.Join(err, restartService(ctx, layout))

	case "set":
		name, login, targets, about, err := parseSet(args[1:])
		if err != nil {
			return err
		}
		if err := asRoot(); err != nil {
			return err
		}
		secret := secrets.Secret{Name: name, Kind: secrets.KindSecret}
		if existing, err := sealer.Read(ctx, name); err == nil {
			// Setting it again changes the value; the rest stays unless given.
			secret.Targets, secret.About, secret.Disabled = existing.Targets, existing.About, existing.Disabled
			login = login || existing.Kind == secrets.KindLogin
		}
		if targets != nil {
			if secret.Targets, err = secrets.ParseTargets(targets); err != nil {
				return err
			}
		}
		if about != nil {
			secret.About = *about
		}
		if len(secret.Targets) == 0 {
			return errors.New("say where the secret may go with --target; see: claw secret help")
		}
		input := bufio.NewReader(os.Stdin)
		if login {
			secret.Kind = secrets.KindLogin
			if secret.User, err = readSecret(input, "User name for "+name); err != nil {
				return err
			}
			if secret.Password, err = readSecret(input, "Password for "+name); err != nil {
				return err
			}
		} else if secret.Value, err = readSecret(input, "Value for "+name); err != nil {
			return err
		}
		if err := sealer.Seal(ctx, secret); err != nil {
			return err
		}
		fmt.Printf("Sealed %s %s (%s).\n%s\n", name, sealedTo(ctx, sealer), sealer.Path(name), describeSecret(secret))
		forgetRequest(layout, name, os.Stdout)
		return restartService(ctx, layout)

	case "target", "disable", "enable":
		if (args[0] == "target" && len(args) < 3) || (args[0] != "target" && len(args) != 2) {
			return errors.New("usage: claw secret " + args[0] + map[bool]string{true: " <name> <target>...", false: " <name>"}[args[0] == "target"])
		}
		if err := asRoot(); err != nil {
			return err
		}
		secret, err := sealer.Read(ctx, args[1])
		if err != nil {
			return needsRoot(err)
		}
		switch args[0] {
		case "target":
			if secret.Targets, err = secrets.ParseTargets(args[2:]); err != nil {
				return err
			}
		case "disable":
			secret.Disabled = true
		case "enable":
			secret.Disabled = false
		}
		if err := sealer.Seal(ctx, secret); err != nil {
			return err
		}
		fmt.Println(describeSecret(secret))
		return restartService(ctx, layout)

	case "remove":
		if len(args) != 2 {
			return errors.New("usage: claw secret remove <name>")
		}
		if err := sealer.Remove(args[1]); err != nil {
			return needsRoot(err)
		}
		fmt.Printf("Removed %s.\n", args[1])
		return restartService(ctx, layout)
	}
	return fmt.Errorf("unknown secret subcommand %q\n%s", args[0], secretUsage)
}

// forgetRequest removes the request for a secret just set with `claw
// secret set`, so it no longer waits in `sudo claw secret setup`.
func forgetRequest(layout paths.Layout, name string, out io.Writer) {
	if _, err := os.Lstat(filepath.Join(layout.SecretRequests(), name)); err != nil {
		return
	}
	if err := secrets.RemoveRequest(layout.SecretRequests(), name); err != nil {
		fmt.Fprintf(out, "Its request could not be removed: %v\n", err)
		return
	}
	fmt.Fprintln(out, "Its pending request was removed.")
}

// secretCount is the last line of `claw secret list`.
func secretCount(total, off, unreadable int) string {
	line := fmt.Sprintf("%d secrets", total)
	if total == 1 {
		line = "1 secret"
	}
	if off > 0 {
		line += fmt.Sprintf(" · %d switched off", off)
	}
	if unreadable > 0 {
		line += fmt.Sprintf(" · %d cannot be read", unreadable)
	}
	return line
}

// describeSecret is one line about a secret, never its value.
func describeSecret(secret secrets.Secret) string {
	line := fmt.Sprintf("%s (%s): %s", secret.Name, secret.Kind, secret.TargetList())
	if secret.About != "" {
		line += ". " + secret.About
	}
	if secret.Disabled {
		line += " [switched off]"
	}
	return line
}

// parseSet reads `set <name> [--login] [--target T]... [--about TEXT]`,
// the flags before or after the name. targets and about are nil when not
// given, so that setting a secret again keeps them.
func parseSet(args []string) (name string, login bool, targets []string, about *string, err error) {
	usage := errors.New("usage: claw secret set <name> [--login] --target <target>... [--about \"<text>\"]; see: claw secret help")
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
		switch flagName {
		case "--login", "-login":
			login = true
		case "--target", "-target":
			target, err := next()
			if err != nil {
				return "", false, nil, nil, err
			}
			targets = append(targets, target)
		case "--about", "-about":
			text, err := next()
			if err != nil {
				return "", false, nil, nil, err
			}
			about = &text
		default:
			if strings.HasPrefix(args[i], "-") || name != "" {
				return "", false, nil, nil, usage
			}
			name = args[i]
		}
	}
	if name == "" {
		return "", false, nil, nil, usage
	}
	if !secrets.ValidName(name) {
		return "", false, nil, nil, fmt.Errorf("invalid secret name %q: use lower-case letters, digits and underscores, starting with a letter", name)
	}
	return name, login, targets, about, nil
}

func needsRoot(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return errors.New("the credential store belongs to root; run this with sudo")
	}
	return err
}

// readSecret prompts for a value without showing it. When standard input
// is not a terminal the value is read from it instead, one line each, so
// it can be piped.
func readSecret(input *bufio.Reader, prompt string) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		line, err := input.ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no value was given on standard input")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	fmt.Fprintf(os.Stderr, "%s (not shown): ", prompt)
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return string(value), nil
}

// restartService makes the services that hold secrets load the changed
// ones: the kernel, and the model gateway, whose list of secrets is first
// brought in line with litellm.yaml (setup.GatewayCredentialsFile). Each
// is restarted only if it was running.
func restartService(ctx context.Context, layout paths.Layout) error {
	var failed []string
	if _, err := newHost(layout, io.Discard).SyncGatewayCredentials(ctx); err != nil {
		failed = append(failed, "handing the gateway its secrets: "+err.Error())
	}
	for _, unit := range []string{"claw-litellm.service", "claw.service"} {
		if output, err := exec.CommandContext(ctx, "systemctl", "try-restart", unit).CombinedOutput(); err != nil {
			failed = append(failed, "restarting "+unit+": "+strings.TrimSpace(string(output)))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the secret is stored, but %s", strings.Join(failed, "; "))
	}
	fmt.Println("Claw and its model gateway were restarted if they were running.")
	return nil
}

// sealedTo says what Seal sealed to on this machine (secrets.Mode).
func sealedTo(ctx context.Context, sealer *secrets.Sealer) string {
	switch mode, err := sealer.Mode(ctx); {
	case err != nil:
		return "on this machine"
	case mode == secrets.ModeTPM:
		return "to this machine's TPM"
	default:
		return "with this machine's host key (no TPM systemd can use: root here could decrypt it)"
	}
}

// Command claw is the kernel of the Claw agent and its command line.
//
// The same binary runs the kernel as a service (`claw run`), sets a
// host up (`claw bootstrap`), checks it (`claw doctor`) and manages
// abilities and secrets; any other command is a module's. Everything that concerns the running
// kernel goes to it over a local control socket, so the command line and
// the chat end up in the same functions.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"blockclaw"
	"blockclaw/internal/kernel"
	"blockclaw/internal/paths"
	"blockclaw/internal/setup"
)

const usage = `Claw - a near-autonomous personal agent

Usage:
  claw run                             run the kernel (what the service does)
  claw status                          show running and queued tasks, and every box
  claw doctor [--deep]                 check the host and the running kernel
                                       (--deep, with sudo: also try the services and every
                                       box's instance from the inside)
  claw bootstrap [--update|--force]    set up this host; safe to run again
                                       (--force also replaces your config.yaml, rules.yaml,
                                       litellm.yaml and profiles, keeping each as .before-force)
  claw bootstrap --remove [--dry-run]  remove Claw's own files from /etc/claw, each while
                                       unchanged; your configuration and files stay

  claw abilities list                  list installed abilities
  claw abilities info <name>
  claw abilities add <plugin|skill|mcp> <source> [flags]
  claw abilities remove <name>
  claw abilities enable|disable <name>
  claw abilities update <name>
  claw abilities pin|unpin <name>
  claw abilities rebuild <box> [--reset-state]

  claw secret set <name> --target <target>... [--login] [--about "<text>"]
                                       seal a secret to this machine: its TPM, or its host key
                                       where there is none (prompts for the value)
  claw secret target <name> <target>...
  claw secret disable|enable <name>
  claw secret list
  claw secret remove <name>
  claw secret request <name> --target <target>... [--about "<text>"] [--login [--user <name>]]
  claw secret request --from <secrets.yaml>
                                       ask for a secret: what a block's installer runs
  claw secret setup                    set the secrets that are asked for, one by one
  claw secret help                     the targets, and how to write a placeholder

  claw install [<block>]               install a block; without a name, list the blocks there are
  claw uninstall <block> [--dry-run] [--purge]
                                       remove what the block installed (--purge: its box's data too)
  claw receipt <command> <block> ...   a block's receipt: what blocks/install and blocks/uninstall run

  claw <command> [<subcommand>] [args] [--name value]
                                       a command of a built-in module, carried out by the
                                       running kernel (docs/reference.md lists them)

  claw version

Commands that change the host or talk to the kernel need sudo.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		var status exitStatus
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
		fmt.Fprintln(os.Stderr, "claw:", err)
		os.Exit(1)
	}
}

// run dispatches one invocation.
func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	layout := paths.Default()

	switch command, rest := args[0], args[1:]; command {
	case "run":
		return runKernel(ctx, layout)
	case "status":
		return ask(ctx, layout, kernel.ControlRequest{Command: "status"})
	case "doctor":
		return doctor(ctx, layout, rest)
	case "bootstrap":
		return bootstrap(ctx, layout, rest)
	case "abilities":
		return abilitiesCommand(ctx, layout, rest)
	case "secret":
		return secretCommand(ctx, layout, rest)
	case "receipt":
		return receiptCommand(layout, rest)
	case "install", "uninstall":
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		dir, err := newHost(layout, io.Discard).BlocksDir(binary)
		if err != nil {
			return err
		}
		return blocksCommand(dir, command, rest, os.Geteuid() == 0, os.Stdout, os.Stderr)
	case "version", "--version":
		fmt.Println(kernel.Version)
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	default:
		if strings.HasPrefix(command, "-") {
			return fmt.Errorf("unknown option %q; run `claw help`", command)
		}
		return ask(ctx, layout, moduleRequest(command, rest))
	}
}

// moduleRequest is a module's command for the running kernel, which knows
// the modules' commands: "--name value" and "--name=value" are named
// arguments ("--name" alone is "true"), and the other words go along in
// order.
func moduleRequest(command string, words []string) kernel.ControlRequest {
	request := kernel.ControlRequest{Command: command, Args: map[string]string{}}
	for i := 0; i < len(words); i++ {
		name, found := strings.CutPrefix(words[i], "--")
		if !found || name == "" {
			request.Words = append(request.Words, words[i])
			continue
		}
		if name, value, given := strings.Cut(name, "="); given {
			request.Args[name] = value
			continue
		}
		if i+1 < len(words) && !strings.HasPrefix(words[i+1], "--") {
			request.Args[name] = words[i+1]
			i++
			continue
		}
		request.Args[name] = "true"
	}
	return request
}

// runKernel builds the kernel and runs it until it is told to stop.
func runKernel(ctx context.Context, layout paths.Layout) error {
	// systemd adds the time itself, so the log lines stay short.
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: logLevel(),
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey && os.Getenv("JOURNAL_STREAM") != "" {
				return slog.Attr{}
			}
			return attr
		},
	}))
	host := newHost(layout, io.Discard)
	running, err := kernel.New(kernel.Options{
		Layout: layout,
		Logger: logger,
		Health: func(ctx context.Context) string { return host.Doctor(ctx).String() },
	})
	if err != nil {
		return err
	}
	defer running.Close()
	return running.Run(ctx)
}

// newHost returns the machine as bootstrap and doctor see it, knowing
// which features Claw has, the prompts its modules ship and how to
// check its chat channels.
func newHost(layout paths.Layout, out io.Writer) *setup.Host {
	host := setup.NewHost(blockclaw.Files, blockclaw.Docs, layout, out)
	host.Features = kernel.Features()
	host.ModulePrompts = kernel.ModulePrompts()
	host.CheckChannel = kernel.CheckChatChannel
	return host
}

func logLevel() slog.Level {
	if os.Getenv("CLAW_DEBUG") != "" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// ask sends one command to the running kernel and prints its answer.
func ask(ctx context.Context, layout paths.Layout, request kernel.ControlRequest) error {
	text, err := kernel.Control(ctx, layout, request)
	if text != "" {
		fmt.Println(text)
	}
	return err
}

// doctor checks the host, then asks the running kernel how it is. With
// --deep it also tries what the plain checks only look at, and ends with
// what only the owner can check.
func doctor(ctx context.Context, layout paths.Layout, args []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	deep := flags.Bool("deep", false, "also try the services, the gateway, the secrets and every box's instance from the inside (needs sudo)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("doctor takes no arguments, only --deep")
	}
	host := newHost(layout, os.Stdout)
	var report setup.Report
	if *deep {
		// It refuses without root before it checks anything.
		var err error
		if report, err = host.DeepDoctor(ctx); err != nil {
			return err
		}
	} else {
		report = host.Doctor(ctx)
	}
	health, err := kernel.Control(ctx, layout, kernel.ControlRequest{Command: "health"})
	switch {
	case err == nil:
	case host.UnitEnabled(ctx, "claw.service"):
		// It is meant to run, so not answering is a failure.
		health = "FAIL  the kernel does not answer: " + err.Error()
	default:
		health = "skip  " + err.Error()
	}
	problems, totals := summarize(report, health)
	printProblems(problems)
	fmt.Println(report)
	fmt.Println("\nThe running kernel:")
	fmt.Println(health)
	if *deep {
		fmt.Print(ownerChecklist)
	}
	fmt.Println("\n" + totals)
	if report.Failed() || strings.Contains(health, "FAIL  ") {
		return errors.New("some checks failed")
	}
	return nil
}

// summarize sorts the checks of a report, and the running kernel's health
// lines (each led by its status: ok, warn, FAIL, skip or info), into the
// problems, each with what it says to do, and one line that counts them
// all, such as "38 OK · 2 warnings · 1 FAIL".
func summarize(report setup.Report, health string) (problems []string, totals string) {
	counts := map[string]int{}
	count := func(status, line string) {
		counts[status]++
		if status == string(setup.Warn) || status == string(setup.Fail) {
			problems = append(problems, line)
		}
	}
	for _, check := range report {
		count(string(check.Status), setup.Report{check}.String())
	}
	for _, line := range strings.Split(health, "\n") {
		if status, _, _ := strings.Cut(strings.TrimSpace(line), " "); status != "" {
			count(status, strings.TrimSpace(line))
		}
	}
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	parts := []string{fmt.Sprintf("%d OK", counts[string(setup.OK)]), plural(counts[string(setup.Warn)], "warning", "warnings"),
		fmt.Sprintf("%d FAIL", counts[string(setup.Fail)])}
	if n := counts[string(setup.Skip)]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", n))
	}
	if n := counts["info"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d for information", n))
	}
	return problems, strings.Join(parts, " · ")
}

// printProblems puts the problems first, so none scrolls by unseen.
func printProblems(problems []string) {
	if len(problems) == 0 {
		return
	}
	fmt.Println("Problems:")
	for _, problem := range problems {
		fmt.Println("  " + problem)
	}
	fmt.Println()
}

// ownerChecklist is what no command can check: how Claw behaves in
// chat. doctor --deep prints it last.
const ownerChecklist = `
What only you can check, in chat (docs/operations.md, "Verifying a host"):
  [ ] A message: a status at once, then the answer.
  [ ] A change to a file: the result ends with what changed and an Undo button that takes it back.
  [ ] Something Claw should not do unasked: it asks with the plan; "yes" carries it out.
  [ ] A file with no words: Claw asks what to do with it.
  [ ] Two messages in a row in one chat: the second joins the running task.
  [ ] /jobs, then /jobs run <a job>: the run reports in its chat.
  [ ] A reminder falls due in its topic; delete the topic, and the next one brings it back.
  [ ] A change to a box's protected settings: Claw quotes the whole file; your yes writes it.
  [ ] A question about how Claw works: it answers from its guide.
  [ ] After a week: sudo aa-logprof, then switch the profiles to enforce.
`

func bootstrap(ctx context.Context, layout paths.Layout, args []string) error {
	flags := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	update := flags.Bool("update", false, "also replace shipped prompts, skills, recipes and manifests that differ (never config.yaml, rules.yaml or litellm.yaml)")
	force := flags.Bool("force", false, "replace every shipped file that differs, config.yaml, rules.yaml, litellm.yaml and the AppArmor profiles too; "+
		"each replaced file is kept as <name>.before-force (data and secrets are never touched)")
	remove := flags.Bool("remove", false, "remove Claw's own files from /etc/claw as bootstrap's receipt lists them, each while unchanged; "+
		"your configuration, your edits and your own files stay")
	dry := flags.Bool("dry-run", false, "with --remove: say what it would remove, remove nothing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	switch {
	case *remove && (*update || *force):
		return errors.New("--remove goes alone, or with --dry-run")
	case *dry && !*remove:
		return errors.New("--dry-run goes with --remove")
	}
	if os.Geteuid() != 0 {
		return errors.New("bootstrap changes the system; run it with sudo")
	}
	if *remove {
		return newHost(layout, os.Stdout).RemoveOwnFiles(*dry)
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	host := newHost(layout, os.Stdout)
	bootstrapErr := host.Bootstrap(ctx, setup.BootstrapOptions{Update: *update, Force: *force, Binary: binary})

	fmt.Println("\nChecking the result:")
	report := host.DoctorAfterBootstrap(ctx)
	problems, totals := summarize(report, "")
	printProblems(problems)
	fmt.Println(report)
	fmt.Print(`
Next, unless done already (docs/install.md, from step 5):
  - the secrets:  sudo claw secret set <name> --target <target>, for each the doctor report above asks for
  - start it:     sudo systemctl start claw
  - your account: in your chat channel's entry in /etc/claw/config.yaml (docs/install.md)
  - blocks:       sudo claw install, to list them; then sudo claw install <name>
Message Claw: "What can you do?" It answers from what is installed.
`)
	// The last lines, as doctor ends, so a failure cannot scroll by unseen:
	// how it went, then the checks counted.
	// A failed check does not fail bootstrap: on a fresh host the secrets
	// are not set yet, and the report above says what each check asks for.
	switch {
	case bootstrapErr != nil:
	case report.Failed():
		fmt.Println("\nclaw bootstrap: done, but some checks failed: see FAIL above")
	default:
		fmt.Println("\nclaw bootstrap: done, every step and check ok")
	}
	fmt.Println(totals)
	return bootstrapErr
}

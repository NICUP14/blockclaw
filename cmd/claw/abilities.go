package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"blockclaw/internal/abilities"
	"blockclaw/internal/kernel"
	"blockclaw/internal/paths"
	"blockclaw/internal/secrets"
)

// abilitiesCommand handles `claw abilities …`.
func abilitiesCommand(ctx context.Context, layout paths.Layout, args []string) error {
	if len(args) == 0 {
		return errors.New("abilities needs a subcommand: list, info, add, remove, enable, disable, update, pin, unpin or rebuild")
	}
	named := func(command string) error {
		if len(args) != 2 {
			return fmt.Errorf("usage: claw abilities %s <name>", args[0])
		}
		return ask(ctx, layout, kernel.ControlRequest{Command: command, Args: map[string]string{"name": args[1]}})
	}

	switch args[0] {
	case "list":
		return ask(ctx, layout, kernel.ControlRequest{Command: "abilities.list"})
	case "info":
		return named("abilities.info")
	case "remove":
		return named("abilities.remove")
	case "enable":
		return named("abilities.enable")
	case "disable":
		return named("abilities.disable")
	case "update":
		return named("abilities.update")
	case "pin", "unpin":
		if len(args) != 2 {
			return fmt.Errorf("usage: claw abilities %s <name>", args[0])
		}
		pinned := "true"
		if args[0] == "unpin" {
			pinned = "false"
		}
		return ask(ctx, layout, kernel.ControlRequest{Command: "abilities.pin", Args: map[string]string{"name": args[1], "pinned": pinned}})
	case "rebuild":
		return abilitiesRebuild(ctx, layout, args[1:])
	case "add":
		return abilitiesAdd(ctx, layout, args[1:])
	}
	return fmt.Errorf("unknown abilities subcommand %q", args[0])
}

func abilitiesRebuild(ctx context.Context, layout paths.Layout, args []string) error {
	flags := flag.NewFlagSet("abilities rebuild", flag.ContinueOnError)
	resetState := flags.Bool("reset-state", false, "also wipe the box's application settings (logins, preferences)")
	// Accept the flag before or after the box name.
	var box string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		if box != "" {
			return errors.New("usage: claw abilities rebuild <box> [--reset-state]")
		}
		box, args = flags.Arg(0), flags.Args()[1:]
	}
	if box == "" {
		return errors.New("usage: claw abilities rebuild <box> [--reset-state]")
	}
	fmt.Printf("Rebuilding %s from its recipe; this can take several minutes…\n", box)
	return ask(ctx, layout, kernel.ControlRequest{Command: "abilities.rebuild", Args: map[string]string{
		"box": box, "reset_state": fmt.Sprint(*resetState),
	}})
}

// abilitiesAdd installs an ability. The kind is always stated, never guessed.
func abilitiesAdd(ctx context.Context, layout paths.Layout, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: claw abilities add <plugin|skill|mcp> <source> [--box B] [--internet] [--box-description D] [--name N] [--description D] [--command CMD] [--steps FILE] [--protected]")
	}
	kind, source := args[0], args[1]
	flags := flag.NewFlagSet("abilities add", flag.ContinueOnError)
	box := flags.String("box", "", "the box its servers run in (created if it does not exist); for a skill, the box it joins")
	internet := flags.Bool("internet", false, "give a newly created box outside network access")
	boxDescription := flags.String("box-description", "", "a newly created box's description: one line on what its tools are for")
	name := flags.String("name", "", "the ability's name, when its source does not give one")
	description := flags.String("description", "", "for an mcp that is not a manifest: one line on what it does, for its box's catalog")
	command := flags.String("command", "", "for an mcp that is not a manifest: the command that starts the server over stdio")
	stepsFile := flags.String("steps", "", "a file of shell steps, run as root in the box, that install the mcp")
	protected := flags.Bool("protected", false, "install an mcp manifest into the protected zone, /etc/claw/abilities (needs sudo)")
	if err := flags.Parse(args[2:]); err != nil {
		return err
	}

	if *protected {
		return addProtected(layout, kind, source)
	}

	request := kernel.ControlRequest{Command: "abilities.add", Args: map[string]string{
		"kind": kind, "source": source, "box": *box, "internet": fmt.Sprint(*internet), "box_description": *boxDescription,
		"name": *name, "description": *description, "command": *command,
	}}
	if *stepsFile != "" {
		steps, err := os.ReadFile(*stepsFile)
		if err != nil {
			return err
		}
		request.Args["steps"] = string(steps)
	}
	// A source that is a file or folder here is sent along: the kernel
	// runs as another user and cannot read it in place.
	if _, err := os.Stat(source); err == nil {
		absolute, err := filepath.Abs(source)
		if err != nil {
			return err
		}
		archive, err := abilities.PackSource(absolute)
		if err != nil {
			return err
		}
		request.Args["source"], request.Archive = absolute, archive
	}
	return ask(ctx, layout, request)
}

// addProtected installs a manifest into /etc/claw/abilities. This is
// the only way into the protected zone, and it happens on the host, as root,
// without the kernel taking part. A server it starts runs in the box
// it names, which must be one of root's that allow secrets.
func addProtected(layout paths.Layout, kind, source string) error {
	if kind != "mcp" {
		return errors.New("only an mcp can be protected: `claw abilities add mcp <manifest.yaml> --protected`")
	}
	if os.Geteuid() != 0 {
		return errors.New("the protected zone belongs to root; run this with sudo")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	manifest, err := abilities.ParseManifest(data, abilities.ZoneProtected, "")
	if err != nil {
		return fmt.Errorf("%s is not a valid protected ability: %w", source, err)
	}
	if manifest.Box != "" {
		path := filepath.Join(layout.EtcBoxes(), manifest.Box, abilities.BoxFile)
		spec, err := readSpec(path)
		if err != nil || !spec.AllowsSecrets() {
			return fmt.Errorf("%s names the box %s, which is not one of root's boxes that allow secrets (secrets: %s in %s); "+
				"bootstrap installs Claw's own", source, manifest.Box, abilities.SecretsAllowed, path)
		}
	}
	target := filepath.Join(layout.ProtectedAbilities(), manifest.Name+".yaml")
	if err := os.MkdirAll(layout.ProtectedAbilities(), 0o755); err != nil {
		return err
	}
	previous, readErr := os.ReadFile(target)
	if readErr == nil && bytes.Equal(previous, data) {
		fmt.Printf("%s is already installed as a protected ability (%s), unchanged.\n", manifest.Name, target)
		return nil
	}
	if err := writeAtomically(target, data); err != nil {
		return err
	}
	if readErr == nil {
		fmt.Printf("Replaced the protected ability %s (%s) with the new manifest. The kernel picks it up within a few seconds.\n", manifest.Name, target)
	} else {
		fmt.Printf("Installed %s as a protected ability (%s). The kernel picks it up within a few seconds.\n", manifest.Name, target)
	}
	if len(manifest.Secrets) > 0 {
		fmt.Println("It needs these secrets; set each on this machine:")
		for _, name := range manifest.Secrets {
			fmt.Printf("  %s\n", secrets.SetCommand(name, secrets.KindSecret, secrets.Target{Kind: secrets.TargetStart, Name: manifest.Name}))
		}
	}
	return nil
}

// readSpec reads a box.yaml.
func readSpec(path string) (abilities.InstanceSpec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return abilities.InstanceSpec{}, err
	}
	return abilities.ParseInstanceSpec(data)
}

// writeAtomically writes a file in a folder the kernel watches: beside it
// first, then renamed into place, so the kernel never reads half of it.
// The temporary name ends in .tmp, which the kernel does not load.
func writeAtomically(target string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o644); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), target)
}

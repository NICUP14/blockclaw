// Command-line abilities: programs installed in a box, each offered
// as one tool that takes an argument list, without a shell.

package abilities

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

// cliSchema is the argument schema of every command-line tool.
const cliSchema = `{"type":"object","properties":{` +
	`"args":{"type":"array","items":{"type":"string"},"description":"Command-line arguments, one per element; no shell is involved, so no quoting or pipes"},` +
	`"stdin":{"type":"string","description":"Text to feed to the program's standard input"},` +
	`"cwd":{"type":"string","description":"Working directory inside the workspace; defaults to this task's work folder in the box, where the program may write"}` +
	`},"additionalProperties":false}`

// cliToolName turns a program name into a tool name: "make-report" becomes
// "make_report". Two programs that would get the same tool name are
// refused when the manifest is read.
func cliToolName(command string) string {
	return strings.NewReplacer("-", "_", ".", "_", "+", "_").Replace(command)
}

// describeCLI builds one tool per program, described by the program's own
// usage text so that its box's catalog says what it does.
func (s *Service) describeCLI(ctx context.Context, manifest *Manifest) []contract.Tool {
	fallback := s.guard.DefaultEffect()
	var tools []contract.Tool
	for _, command := range manifest.Transport.Commands {
		name := cliToolName(command)
		if manifest.Excludes(name) {
			continue
		}
		description := fmt.Sprintf("Run the %s command-line program in the %s box.", command, manifest.Box)
		if help := s.usageText(ctx, manifest.Box, command); help != "" {
			description += " Its usage: " + help
		}
		tools = append(tools, contract.Tool{
			Name:        name,
			Description: description,
			Schema:      json.RawMessage(cliSchema),
			Effect:      manifest.Effects.For(name, fallback),
		})
	}
	return tools
}

func (s *Service) usageText(ctx context.Context, box, command string) string {
	ctx, cancel := context.WithTimeout(ctx, helpTimeout)
	defer cancel()
	output, err := s.instances.Exec(ctx, box, ExecRequest{
		Argv: []string{command, "--help"},
		Env:  s.instanceEnv(box),
		Dir:  s.layout.BoxState(box),
	})
	if err != nil {
		return ""
	}
	text := string(output.Stdout)
	if strings.TrimSpace(text) == "" {
		text = string(output.Stderr)
	}
	return textutil.OneLine(text, maxHelpChars)
}

// runCLI runs one program with an argument list. No shell is involved, so
// arguments cannot be turned into other commands.
func (s *Service) runCLI(ctx context.Context, manifest *Manifest, tool string, args json.RawMessage) (contract.Result, error) {
	var program string
	for _, command := range manifest.Transport.Commands {
		if cliToolName(command) == tool {
			program = command
		}
	}
	if program == "" {
		return contract.ErrorResult(fmt.Sprintf("%s does not expose a program for %q", manifest.Name, tool)), nil
	}

	var request struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
		Cwd   string   `json:"cwd"`
	}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &request); err != nil {
			return contract.ErrorResult("the arguments could not be read: " + err.Error()), nil
		}
	}
	dir, err := s.workFolder(manifest.Box, guard.OriginFrom(ctx).TaskID)
	if err != nil {
		return contract.Result{}, err
	}
	if request.Cwd != "" {
		resolved, err := s.layout.InWorkspace(request.Cwd)
		if err != nil {
			return contract.ErrorResult(err.Error()), nil
		}
		dir = resolved
	}

	output, err := s.instances.Exec(ctx, manifest.Box, ExecRequest{
		Argv:  append([]string{program}, request.Args...),
		Env:   s.instanceEnv(manifest.Box),
		Dir:   dir,
		Stdin: strings.NewReader(request.Stdin),
	})
	if err != nil {
		return contract.Result{}, err
	}
	return commandResult(output), nil
}

// commandResult renders a finished command for the model.
func commandResult(output ExecOutput) contract.Result {
	var text strings.Builder
	if stdout := strings.TrimRight(string(output.Stdout), "\n"); stdout != "" {
		text.WriteString(stdout)
	}
	if stderr := strings.TrimRight(string(output.Stderr), "\n"); stderr != "" {
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString("stderr:\n" + stderr)
	}
	if output.ExitCode != 0 {
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		fmt.Fprintf(&text, "exit status %d", output.ExitCode)
		return contract.ErrorResult(text.String())
	}
	if text.Len() == 0 {
		return contract.TextResult("(done; no output)")
	}
	return contract.TextResult(text.String())
}

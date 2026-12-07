package loop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"blockclaw/internal/chat"
	"blockclaw/internal/config"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/paths"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
	"blockclaw/internal/textutil"
)

// runTool executes one tool call and returns its result. It never fails:
// whatever goes wrong is told to the model, which decides what to do about
// it. A blocked result is settled with the rest of the step (settleBlocked).
func (a *agent) runTool(ctx context.Context, call provider.Block) (result contract.Result) {
	// A tool that crashes, or a result that crashes what reads it, fails
	// that one call: the task, and the kernel, carry on.
	defer func() {
		if crash := recover(); crash != nil {
			e := a.state.engine
			e.Logger.Error("a tool call crashed", "task", a.state.task.ID, "tool", call.ToolName, "panic", crash, "stack", string(debug.Stack()))
			e.Report(contract.Problem{Kind: "tool-failure", Where: "loop", Summary: "a tool call crashed the kernel's handling of it",
				Evidence: fmt.Sprintf("%s: %v", call.ToolName, crash), TaskID: a.state.task.ID})
			result = contract.ErrorResult(call.ToolName + " failed inside the kernel; the problem was filed. Try another way.")
		}
	}()
	// The classifier's note is shown here, and only here: to the task's
	// model, for its own call.
	return a.dispatchTool(ctx, call).WithNote()
}

func (a *agent) dispatchTool(ctx context.Context, call provider.Block) contract.Result {
	// Models occasionally change the case of a tool name; accept that.
	switch strings.ToLower(call.ToolName) {
	case toolLoadSkill:
		var args loadSkillArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.guarded(ctx, toolLoadSkill, guard.Read, call.Input, func(context.Context) (contract.Result, error) {
			body, err := a.state.engine.Abilities.LoadSkill(args.Name)
			if err != nil {
				return contract.ErrorResult(err.Error()), nil
			}
			return contract.TextResult(body), nil
		})

	case toolShell:
		var args shellArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.shell(ctx, call.Input, args)

	case toolFiles:
		var args filesArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.files(ctx, call.Input, args)

	case toolSpawn:
		var args spawnArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.spawn(ctx, call.Input, args)

	case toolReport:
		var args reportArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.report(ctx, call.Input, args)
	}
	if name, ok := a.givenTool(call.ToolName); ok {
		var args toolArgs
		if problem := decode(call, &args); problem != nil {
			return *problem
		}
		return a.useTool(ctx, name, call.Input, args)
	}
	return contract.ErrorResult(fmt.Sprintf("there is no tool named %q. Your tools are the ones you were given when this task began: %s.",
		call.ToolName, strings.Join(a.toolNames(), ", ")))
}

// givenTool finds the tool of that name, in any case, among those the
// context was given. A box created since is not among them: the
// tools stay as they were when the context began.
func (a *agent) givenTool(name string) (string, bool) {
	for _, given := range a.toolNames() {
		if strings.EqualFold(given, name) {
			return given, true
		}
	}
	return "", false
}

func (a *agent) toolNames() []string {
	var names []string
	for _, tool := range a.prefix().Tools {
		names = append(names, tool.Name)
	}
	return names
}

// useTool runs an action of a box's or a built-in's tool. Reading a
// box's catalog is a read, guarded and audited like find was; every
// other action is a tool call, which the ability service guards and
// audits itself under the tool's full name.
func (a *agent) useTool(ctx context.Context, name string, raw json.RawMessage, args toolArgs) contract.Result {
	abilities := a.state.engine.Abilities
	if strings.TrimSpace(args.Action) == contract.CatalogAction {
		return a.guarded(ctx, name+"."+contract.CatalogAction, guard.Read, raw, func(ctx context.Context) (contract.Result, error) {
			result, err := abilities.Use(ctx, name, contract.CatalogAction, nil)
			if err == nil && !result.IsError {
				a.readCatalog(name)
			}
			return result, err
		})
	}
	result, err := abilities.Use(guard.WithOrigin(ctx, a.origin), name, args.Action, args.Arguments)
	if err != nil {
		return contract.ErrorResult("the call was cancelled")
	}
	if !result.IsError && len(result.Reverse) > 0 {
		tool := strings.TrimSpace(args.Action)
		if !strings.Contains(tool, ".") {
			tool = name + "." + tool // a built-in's action
		}
		a.state.recordChange(change{Tool: tool, Text: textutil.FirstLine(result.Text(), 200), Reverse: result.Reverse})
	}
	return result
}

// decode reads a tool call's arguments into a struct. A non-nil result is
// the error to hand back to the model.
func decode(call provider.Block, into any) *contract.Result {
	input := call.Input
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage("{}")
	}
	if err := json.Unmarshal(input, into); err != nil {
		problem := contract.ErrorResult(fmt.Sprintf("the arguments of %s could not be read: %v", call.ToolName, err))
		return &problem
	}
	return nil
}

// guarded runs a core tool under the guard and writes it to the audit
// log, the same as any ability call.
func (a *agent) guarded(ctx context.Context, tool string, effect guard.Effect, args json.RawMessage,
	run func(context.Context) (contract.Result, error)) contract.Result {

	e := a.state.engine
	ctx = guard.WithOrigin(ctx, a.origin)
	action := guard.Action{Tool: tool, Effect: effect, Args: args}

	verdict := e.Guard.Decide(ctx, action)
	if !verdict.Allow {
		e.Guard.Record(ctx, action, verdict, guard.Outcome{})
		return contract.Refused(e.Guard.Quote(action), verdict).Describing(tool, coreAbout(tool))
	}

	started := e.Now()
	result, err := run(ctx)
	outcome := guard.Outcome{Duration: e.Now().Sub(started)}
	if err != nil {
		outcome.Error = err.Error()
		e.Guard.Record(ctx, action, verdict, outcome)
		return contract.ErrorResult(e.Redact(fmt.Sprintf("%s failed: %v", tool, err)))
	}

	result = a.tidy(result)
	outcome.OK, outcome.ResultTokens = !result.IsError, provider.EstimateTokens(result.Blocks)
	if result.IsError {
		outcome.Error = result.Text()
	}
	e.Guard.Record(ctx, action, verdict, outcome)
	return contract.Allowed(result, e.Guard.Quote(action), verdict)
}

// tidy keeps a core tool's result small and free of secret values.
func (a *agent) tidy(result contract.Result) contract.Result {
	e := a.state.engine
	redact := func(text string) string { return e.Guard.RedactFields(e.Redact(text)) }
	tools := e.settings().Tools
	trimmer := contract.Trimmer{
		SpillDir: func() string { return filepath.Join(e.Layout.TaskDir(a.state.task.ID), "results") },
		// Again after a web page becomes text, which decodes what the
		// first pass could not recognise.
		Redact:    redact,
		ListItems: tools.ListItems, Images: tools.Images,
	}
	// Secrets and credential fields go before anything is trimmed, so a
	// long result spilled to a file is as clean as the part the model sees.
	for i := range result.Blocks {
		if result.Blocks[i].Type == provider.BlockText {
			result.Blocks[i].Text = redact(result.Blocks[i].Text)
		}
	}
	return trimmer.Trim(result)
}

// maxShellTimeout is the longest a single shell command may run.
const maxShellTimeout = time.Hour

func (a *agent) shell(ctx context.Context, raw json.RawMessage, args shellArgs) contract.Result {
	e := a.state.engine
	if strings.TrimSpace(args.Cmd) == "" {
		return contract.ErrorResult("shell needs cmd: the command to run")
	}
	dir := ""
	if args.Cwd != "" {
		resolved, err := e.Layout.InWorkspace(args.Cwd)
		if err != nil {
			return contract.ErrorResult(err.Error())
		}
		dir = resolved
	}

	// The box a command runs in is part of what it may do (home writes
	// the whole workspace, others only their own folders), so the check and
	// the audit log always see it, even when the call left it out.
	if args.Box == "" {
		args.Box = e.Config().ShellBox
		raw = withBox(raw, args.Box)
	}
	timeout := e.Config().Supervisor.ToolTimeout.Std()
	if args.TimeoutSeconds > 0 {
		timeout = min(time.Duration(args.TimeoutSeconds)*time.Second, maxShellTimeout)
	}
	return a.guarded(ctx, toolShell, guard.Local, raw, func(ctx context.Context) (contract.Result, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		result, err := e.Abilities.Shell(ctx, args.Box, args.Cmd, dir, a.state.task.ID)
		if err != nil && ctx.Err() == context.DeadlineExceeded {
			return contract.Result{}, fmt.Errorf("timeout after %s; pass timeout_seconds for a longer run", timeout)
		}
		return result, err
	})
}

// withBox returns a shell call's arguments with the box it runs
// in written out.
func withBox(raw json.RawMessage, box string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return raw
	}
	fields["box"], _ = json.Marshal(box)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return encoded
}

// Limits on what files.read returns; the others, the lines one read
// returns, the text it returns at once (the trimmer saves whatever of it
// is too long for the context to a file) and the entries a listing shows,
// are in the kernel's settings (tools).
const (
	maxImageBytes = 20_000_000
	// binarySniff is how much of a file is looked at to tell text from
	// binary.
	binarySniff = 8000
)

// imageTypes maps the extensions files.read returns as pictures.
var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

func (a *agent) files(ctx context.Context, raw json.RawMessage, args filesArgs) contract.Result {
	e := a.state.engine
	owners, named, err := e.ownerPath(args.Path)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	if named {
		switch args.Action {
		case "read":
			return a.guarded(ctx, toolFiles, guard.Read, raw, func(context.Context) (contract.Result, error) {
				return readFile(owners, args.Offset, args.Limit, e.settings().Tools), nil
			})
		case "list":
			return a.guarded(ctx, toolFiles, guard.Read, raw, func(context.Context) (contract.Result, error) {
				return listDir(owners, e.settings().Tools), nil
			})
		}
		return contract.ErrorResult(fmt.Sprintf("%s is the owner's and read-only: work on a copy in the workspace", args.Path))
	}

	path, err := e.Layout.InWorkspace(args.Path)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}

	switch args.Action {
	case "read":
		return a.guarded(ctx, toolFiles, guard.Read, raw, func(context.Context) (contract.Result, error) {
			return readFile(path, args.Offset, args.Limit, e.settings().Tools), nil
		})
	case "list":
		return a.guarded(ctx, toolFiles, guard.Read, raw, func(context.Context) (contract.Result, error) {
			return listDir(path, e.settings().Tools), nil
		})
	case "write", "append":
		for _, folder := range e.ModuleFolders {
			if within(path, folder) {
				return contract.ErrorResult(fmt.Sprintf("%s belongs to a built-in ability and is read-only here; change it with that module's own tool", folder))
			}
		}
		// A box's state holds what its programs start from and
		// trust (settings, profiles); only the box writes it, and
		// its protected configuration only the owner.
		if _, inside, _ := paths.Inside(e.Layout.StatesDir(), path); inside {
			return a.writeProtected(ctx, raw, path, args)
		}
		return a.guarded(ctx, toolFiles, guard.Local, raw, func(context.Context) (contract.Result, error) {
			return writeFile(path, args.Content, args.Action == "append"), nil
		})
	case "send":
		if a.worker != nil {
			return contract.ErrorResult("a worker cannot send files to the owner; name the file in your finding instead")
		}
		return a.guarded(ctx, toolFiles, guard.Local, raw, func(context.Context) (contract.Result, error) {
			if err := e.Messenger.CheckFiles(a.state.chat, []string{path}); err != nil {
				return contract.ErrorResult(err.Error()), nil
			}
			a.outbox = append(a.outbox, path)
			return contract.TextResult(fmt.Sprintf("%s will be attached to your next report or to the final result.", path)), nil
		})
	}
	return contract.ErrorResult(fmt.Sprintf("files has no action %q: use read, write, append, list or send", args.Action))
}

// within reports whether path is folder or lies inside it.
func within(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, folder+string(filepath.Separator))
}

// ownerPath resolves a path inside one of the owner's folders. named
// reports whether the path names one; a path that does, but leads out of
// it through ".." or a link, is an error.
func (e *Engine) ownerPath(path string) (resolved string, named bool, err error) {
	if !filepath.IsAbs(path) {
		return "", false, nil
	}
	clean := filepath.Clean(path)
	for known, folder := range e.OwnerFolders {
		relative, err := filepath.Rel(known, clean)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		resolved, inside, err := paths.Inside(folder, filepath.Join(folder, relative))
		if err != nil {
			return "", true, err
		}
		if !inside {
			return "", true, fmt.Errorf("%s leads out of the owner's folder %s", path, known)
		}
		return resolved, true, nil
	}
	return "", false, nil
}

func readFile(path string, offset, limit int, tools config.ToolSettings) contract.Result {
	info, err := os.Stat(path)
	if err != nil {
		return contract.ErrorResult(fmt.Sprintf("%s cannot be read: %v", path, errors.Unwrap(err)))
	}
	if info.IsDir() {
		return contract.ErrorResult(path + " is a folder; use the list action")
	}
	if mediaType, isImage := imageTypes[strings.ToLower(filepath.Ext(path))]; isImage {
		if info.Size() > maxImageBytes {
			return contract.ErrorResult(fmt.Sprintf("%s is %s, too large to look at; make a smaller preview first", path, chat.FormatSize(info.Size())))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return contract.ErrorResult(err.Error())
		}
		return contract.Result{Blocks: []provider.Block{{Type: provider.BlockImage, MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(data)}}}
	}

	return readText(path, info.Size(), offset, limit, tools)
}

// readText returns lines of a text file, tools.ReadLines when limit is
// not given and at most tools.ReadKB of them. The file is read in pieces
// and only the lines asked for are kept, however large it is.
func readText(path string, size int64, offset, limit int, tools config.ToolSettings) contract.Result {
	file, err := os.Open(path)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64<<10)
	if start, err := reader.Peek(binarySniff); looksBinary(start, err != nil) {
		return contract.TextResult(fmt.Sprintf("%s is a binary file of %s. Convert or inspect it with an ability or the shell.", path, chat.FormatSize(size)))
	}
	if offset < 1 {
		offset = 1
	}
	if limit < 1 {
		limit = tools.ReadLines
	}
	maxReadBytes := tools.ReadKB << 10

	var kept bytes.Buffer
	lines, cut := 0, false
	lineStart := true
	for {
		piece, err := reader.ReadSlice('\n')
		if len(piece) > 0 {
			if lineStart {
				lines++
			}
			lineStart = piece[len(piece)-1] == '\n'
			if lines >= offset && lines < offset+limit && !cut {
				room := maxReadBytes - kept.Len()
				if len(piece) > room {
					piece, cut = piece[:room], true
				}
				kept.Write(piece)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return contract.ErrorResult(fmt.Sprintf("%s could not be read: %v", path, err))
			}
			break
		}
	}

	if lines == 0 {
		return contract.TextResult(path + " is empty.")
	}
	if offset > lines {
		return contract.ErrorResult(fmt.Sprintf("%s has only %d lines", path, lines))
	}
	end := min(offset-1+limit, lines)
	text := strings.ToValidUTF8(strings.TrimRight(kept.String(), "\n"), "�")
	if cut {
		text += fmt.Sprintf("\n[Cut after %s: read fewer lines at a time.]", chat.FormatSize(int64(maxReadBytes)))
	}
	return contract.TextResult(fmt.Sprintf("%s (lines %d-%d of %d)\n", path, offset, end, lines) + text)
}

// looksBinary reports whether the start of a file is not text: it holds a
// zero byte or is not UTF-8 (a character cut by the end of the sample does
// not count).
func looksBinary(start []byte, whole bool) bool {
	if bytes.IndexByte(start, 0) >= 0 {
		return true
	}
	if utf8.Valid(start) {
		return false
	}
	for cut := 1; !whole && cut < utf8.UTFMax && cut < len(start); cut++ {
		if utf8.Valid(start[:len(start)-cut]) {
			return false
		}
	}
	return true
}

func listDir(path string, tools config.ToolSettings) contract.Result {
	entries, err := os.ReadDir(path)
	if err != nil {
		return contract.ErrorResult(fmt.Sprintf("%s cannot be listed: %v", path, errors.Unwrap(err)))
	}
	var listing strings.Builder
	fmt.Fprintf(&listing, "%s (%d entries)\n", path, len(entries))
	for i, entry := range entries {
		if i == tools.ListEntries {
			fmt.Fprintf(&listing, "… and %d more", len(entries)-tools.ListEntries)
			break
		}
		if entry.IsDir() {
			listing.WriteString(entry.Name() + "/\n")
			continue
		}
		size := ""
		if info, err := entry.Info(); err == nil {
			size = "  " + chat.FormatSize(info.Size())
		}
		listing.WriteString(entry.Name() + size + "\n")
	}
	return contract.TextResult(strings.TrimRight(listing.String(), "\n"))
}

func writeFile(path, content string, appendTo bool) contract.Result {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return contract.ErrorResult(err.Error())
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	verb := "Wrote"
	if appendTo {
		flags, verb = os.O_CREATE|os.O_WRONLY|os.O_APPEND, "Appended"
	}
	file, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return contract.ErrorResult(err.Error())
	}
	defer file.Close()
	if _, err := file.WriteString(content); err != nil {
		return contract.ErrorResult(err.Error())
	}
	return contract.TextResult(fmt.Sprintf("%s %s to %s.", verb, chat.FormatSize(int64(len(content))), path))
}

// listFiles returns the paths of the files directly inside a folder.
func listFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	sort.Strings(files)
	return files, nil
}

// Bounds on how long a task waits for the owner.
const (
	defaultAnswerWait = time.Hour
	maxAnswerWait     = 24 * time.Hour
)

func (a *agent) report(ctx context.Context, raw json.RawMessage, args reportArgs) contract.Result {
	e, state := a.state.engine, a.state
	if a.worker != nil {
		return contract.ErrorResult("a worker does not report to the owner: finish with your finding as your final message")
	}
	if strings.TrimSpace(args.Text) == "" && args.Kind != reportNothing {
		return contract.ErrorResult("report needs text")
	}

	files := make([]string, 0, len(args.Files))
	for _, file := range args.Files {
		resolved, err := e.Layout.InWorkspace(file)
		if err != nil {
			return contract.ErrorResult(err.Error())
		}
		files = append(files, resolved)
	}
	if err := e.Messenger.CheckFiles(state.chat, files); err != nil {
		return contract.ErrorResult(err.Error())
	}
	replies := make([]string, 0, len(args.Replies))
	for _, reply := range args.Replies {
		replies = append(replies, e.Redact(reply))
	}
	// The separate requests of a question or a plan, each one the owner
	// approves on its own.
	var requests []string
	for _, request := range args.Requests {
		if request = strings.TrimSpace(e.Redact(request)); request != "" {
			requests = append(requests, request)
		}
	}
	// A task a module started may end quietly, and may tell the module
	// that what it was for is done.
	fromModule := state.task.Kind == store.KindModule
	// A message that carries a secret is checked before it goes anywhere.
	fill, refused := a.checkMessage(ctx, strings.Join(append([]string{args.Text}, requests...), "\n"))
	if refused != nil {
		return *refused
	}

	// Telling the owner something changes nothing in the world, so it is a
	// read-class action: a job limited to reading can still report.
	return a.guarded(ctx, toolReport, guard.Read, raw, func(ctx context.Context) (contract.Result, error) {
		switch args.Kind {
		case "", reportUpdate:
			post := chat.Post{Kind: chat.KindUpdate, Text: e.Redact(args.Text), Files: append(files, a.outbox...), Replies: replies, TaskID: state.task.ID, Fill: fill}
			if _, err := state.send(ctx, args.Chat, post); err != nil {
				return contract.ErrorResult("the update could not be posted: " + err.Error()), nil
			}
			a.outbox = nil
			return contract.TextResult("Posted."), nil

		case reportResult:
			a.ending = &ending{Status: store.TaskDone, Kind: chat.KindResult, Text: args.Text, Files: files, Replies: replies,
				Important: args.Important, Urgent: args.Urgent, Done: fromModule && args.Done, Chat: strings.TrimSpace(args.Chat), Fill: fill}
			return contract.TextResult("The task ends with this result."), nil

		case reportFailed:
			a.ending = &ending{Status: store.TaskFailed, Kind: chat.KindFailed, Text: args.Text, Files: files, Replies: replies, Chat: strings.TrimSpace(args.Chat), Fill: fill}
			return contract.TextResult("The task ends as failed with this explanation."), nil

		case reportNothing:
			if !fromModule {
				return contract.ErrorResult("only a task Claw started on its own can end with nothing to report; give the owner a result"), nil
			}
			a.ending = &ending{Status: store.TaskDone, Kind: chat.KindResult, Text: textutil.Or(args.Text, "Nothing to report."), Silent: true,
				Done: args.Done}
			return contract.TextResult("The task ends without posting."), nil

		case reportNeedsYou:
			return a.askOwner(ctx, args, requests, files, replies, fill), nil

		case reportPlan:
			return a.askPlan(ctx, args.Text, requests), nil
		}
		return contract.ErrorResult(fmt.Sprintf("report has no kind %q", args.Kind)), nil
	})
}

// askOwner posts the agent's question and waits for the answer, up to a
// deadline. A question about one request (or none named) is answered as
// any: a yes accepts what it asked. One about several lists them
// numbered, and the owner picks which they approve (askEach).
func (a *agent) askOwner(ctx context.Context, args reportArgs, requests, files, replies, fill []string) contract.Result {
	e := a.state.engine

	wait := defaultAnswerWait
	if args.Deadline != "" {
		parsed, err := time.ParseDuration(strings.TrimSpace(args.Deadline))
		if err != nil || parsed <= 0 {
			return contract.ErrorResult(fmt.Sprintf("deadline %q is not a duration such as 30m or 2h", args.Deadline))
		}
		wait = min(parsed, maxAnswerWait)
	} else if args.Default == "" {
		wait = maxAnswerWait
	}

	asked := e.Redact(args.Text)
	question := asked
	switch {
	case len(requests) == 1:
		question += "\n\n" + requests[0]
	case len(requests) > 1:
		question += "\n\n" + numbered(requests) + "\n" + replyPick
	}
	if args.Default != "" {
		question += fmt.Sprintf("\n\nGoing with **%s** at %s unless you reply.", e.Redact(args.Default), e.Now().Add(wait).Format("15:04"))
	}
	post := chat.Post{Kind: chat.KindNeedsYou, Text: question, Files: files, Replies: replies, Fill: fill}
	if len(requests) > 1 {
		reply, approved, verdict, err := a.askEach(ctx, args.Chat, post, requests, wait)
		if verdict == noAnswer && err == nil {
			return a.unanswered(ctx, args)
		}
		return a.picked(asked, requests, reply, approved, verdict, err)
	}
	reply, answered, err := a.waitForOwner(ctx, args.Chat, post, wait)
	switch {
	case err != nil:
		return contract.ErrorResult(err.Error())
	case answered && reply.untrusted:
		return contract.TextResult("The owner answered by passing something on. " + passedOn(reply.text))
	case answered && approves(reply.words):
		// A yes, typed or a thumbs-up, accepts what the question offered.
		// The question is the agent's words, so the yes alone would cover
		// nothing; recorded together as an approval, the owner's words
		// cover what they agreed to, and doing it is not blocked and asked
		// about again.
		a.approve(reply, []guard.Approval{{Asked: "The question: " + question, Reply: reply.words, Covers: guard.Cover{Any: true}}})
		return contract.TextResult("The owner answered: " + reply.text)
	case answered:
		return contract.TextResult("The owner answered: " + reply.text)
	}
	return a.unanswered(ctx, args)
}

// unanswered handles a question whose deadline passed without an answer.
// With a default the model is told it and goes on. Without one nothing
// may stand in for the owner: the task stops, as when the owner stops it
// (Engine.Stop), and the step is not recorded.
func (a *agent) unanswered(ctx context.Context, args reportArgs) contract.Result {
	if args.Default != "" {
		return contract.TextResult("The owner did not answer by the deadline. Your default: " + args.Default)
	}
	a.state.engine.Stop(ctx, a.state.task.ID)
	return contract.ErrorResult("The owner did not answer by the deadline. The task stops.")
}

// picked records and tells the model what the owner picked of a
// question's several requests (askEach). Each request approved is an
// approval of its own, naming the question and the request, so the
// classifier allows what it asked and nothing else of the question.
func (a *agent) picked(question string, requests []string, reply inboxItem, approved []int, verdict ownerVerdict, err error) contract.Result {
	switch {
	case err != nil:
		return contract.ErrorResult(err.Error())
	case verdict == answerPassedOn:
		return contract.TextResult("The owner answered by passing something on. " + passedOn(reply.text))
	case verdict == answeredNo:
		return contract.TextResult("The owner approved none of the requests: " + reply.text)
	case verdict == answeredInWords:
		return contract.TextResult("The owner answered without picking which requests they approve, so none of them is approved: " + reply.text)
	}
	if approved == nil {
		approved = make([]int, len(requests))
		for i := range approved {
			approved[i] = i
		}
	}
	var lines []string
	var approvals []guard.Approval
	for _, i := range approved {
		approvals = append(approvals, guard.Approval{Asked: fmt.Sprintf("Request %d of the question \"%s\": %s", i+1, question, requests[i]),
			Reply: reply.words, Covers: guard.Cover{Any: true}})
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, requests[i]))
	}
	a.approve(reply, approvals)
	if len(approved) == len(requests) {
		return contract.TextResult("The owner approved every request:\n" + strings.Join(lines, "\n"))
	}
	return contract.TextResult("The owner approved only these requests:\n" + strings.Join(lines, "\n"))
}

// waitForOwner posts a question for the owner and waits for their reply,
// up to wait. answered is false when the wait ran out; err is set when the
// question could not be posted or the task was stopped meanwhile.
//
// While it waits the task makes no other calls, so the owner can step in
// where the task cannot, such as a sign-in, without the task interfering.
// It holds no task slot while it waits: once answered, or once the deadline
// passes, it queues for a slot again and goes on where it was. What the
// owner writes in reply joins the words the task's actions are checked
// against; what they pass on never does.
func (a *agent) waitForOwner(ctx context.Context, name string, post chat.Post, wait time.Duration) (reply inboxItem, answered bool, err error) {
	e, state := a.state.engine, a.state

	answer := make(chan inboxItem, 1)
	e.mu.Lock()
	state.active.answer = answer
	state.active.view.Status = store.TaskWaiting
	e.mu.Unlock()
	state.setStatus(store.TaskWaiting)
	defer func() {
		e.mu.Lock()
		state.active.answer = nil
		state.active.view.Status = store.TaskRunning
		// A reply that came in the moment the wait ended is not lost: the
		// task sees it at its next step.
		select {
		case late := <-answer:
			state.active.inbox = append(state.active.inbox, late)
		default:
		}
		e.mu.Unlock()
		state.setStatus(store.TaskRunning)
	}()

	post.TaskID = state.task.ID
	askedIn, heading, err := state.resolve(ctx, name)
	if err != nil {
		return inboxItem{}, false, fmt.Errorf("the question could not be posted: %w", err)
	}
	// The owner answers where they read the question, so where it is asked
	// is recorded before it is posted: an answer sent the moment it
	// appears finds the task. Unrecorded, a plain answer there would never
	// reach it, so the question is not posted at all.
	if err := e.Core.Set(askedInKey(state.task.ID), fmt.Sprint(askedIn.ID)); err != nil {
		return inboxItem{}, false, fmt.Errorf("the question could not be posted: where it is asked could not be recorded: %w", err)
	}
	if _, err := state.post(ctx, askedIn, headed(heading, post)); err != nil {
		return inboxItem{}, false, fmt.Errorf("the question could not be posted: %w", err)
	}

	asked := e.Now()
	defer func() { a.waited += e.Now().Sub(asked) }()
	e.park(state.active)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case reply = <-answer:
		// The answer is the question's, delivered: it leaves the inbox at
		// once, so it can never come back as a message of its own, such as
		// a follow-up that reopens the task after it ends. What the owner
		// wrote is kept as intent (ContinueWith).
		if err := e.Core.RemoveInbox(reply.id); err != nil {
			e.Logger.Error("could not clear an answer from the inbox", "task", state.task.ID, "error", err)
		}
		answered = true
		if reply.intent != "" {
			// An approval takes its place later (approve); any other
			// answer stays one of the owner's messages.
			a.origin.AddMessage(reply.intent, post.Text)
			// What the reply answers, for the modules that learn from
			// the owner's messages (contract.TaskEnd).
			if err := e.Core.MarkAnswer(state.task.ID, reply.intent, post.Text, asked); err != nil {
				e.Logger.Error("could not record what the owner answered", "task", state.task.ID, "error", err)
			}
		}
	case <-timer.C:
	case <-ctx.Done():
		return inboxItem{}, false, errors.New("the task was stopped while waiting for an answer")
	}
	// Answered or not, the task needs a slot again before it goes on. A
	// message sent meanwhile waits in its inbox for the next step.
	e.mu.Lock()
	state.active.answer = nil
	e.mu.Unlock()
	if err := e.unpark(ctx, state.active); err != nil {
		return inboxItem{}, false, errors.New("the task was stopped while waiting for an answer")
	}
	return reply, answered, nil
}

// AskedIn returns the chat a task's latest question was posted in, or 0.
// A plain message there may answer it, as one in the task's own chat may.
func (e *Engine) AskedIn(taskID int64) int64 {
	stored, err := e.Core.Get(askedInKey(taskID))
	if err != nil {
		return 0
	}
	var chatID int64
	fmt.Sscan(stored, &chatID)
	return chatID
}

// askedInKey holds the chat a task's latest question was posted in.
func askedInKey(taskID int64) string { return fmt.Sprintf("task:%d:asked-in", taskID) }

// setStatus stores a change of the task's status.
func (s *taskState) setStatus(status store.TaskStatus) {
	s.mu.Lock()
	s.task.Status = status
	task := s.task
	s.mu.Unlock()
	if err := s.engine.Core.SaveTask(task); err != nil {
		s.engine.Logger.Error("could not save a task's status", "task", task.ID, "error", err)
	}
}

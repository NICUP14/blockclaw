// Writes to a box's protected configuration: the paths of its state
// that its recipe protected (docs/security.md, "Protected configuration").
// Such a write is the owner's (guard.DeciderOwner), never the rules': it
// always goes to them, quoted with its whole content, and only their
// answer about exactly that write, read by the classifier as approving
// it (guard.Action.OwnersAnswer), makes Claw write it, through root inside
// the instance.

package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"blockclaw/internal/chat"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
)

// writeProtected handles files.write and files.append to a path in the
// folder of box states.
func (a *agent) writeProtected(ctx context.Context, raw json.RawMessage, path string, args filesArgs) contract.Result {
	e := a.state.engine
	states := e.Layout.StatesDir()
	readOnly := contract.ErrorResult(fmt.Sprintf("%s holds the boxes' own files and is read-only here, except the protected configuration their recipes name; "+
		"work on a copy elsewhere in the workspace, or use shell in that box if it runs commands (one whose servers hold secrets does not)", states))

	relative, err := filepath.Rel(states, filepath.Clean(path))
	box, file, found := strings.Cut(filepath.ToSlash(relative), "/")
	if err != nil || !found || box == "" || strings.HasPrefix(box, ".") || file == "" {
		return readOnly
	}
	protected, err := e.Abilities.ProtectedPaths(ctx, box)
	if err != nil {
		return contract.ErrorResult(fmt.Sprintf("%s is read-only here unless it is the %s box's protected configuration, and that could not be checked: %v", path, box, err))
	}
	if !covers(protected, file) {
		if len(protected) > 0 {
			return contract.ErrorResult(fmt.Sprintf("%s is not protected configuration of %s, which is only: %s. The rest of %s is read-only here; use shell in that box if it runs commands (one whose servers hold secrets does not)",
				file, box, strings.Join(protected, ", "), states))
		}
		return readOnly
	}

	switch {
	case a.worker != nil:
		return contract.ErrorResult("only the owner changes protected configuration, and a worker cannot ask them.")
	case a.origin.ReadOnly:
		return contract.ErrorResult("this task may only read: it is limited to read-class tools")
	case args.Action != "write":
		return contract.ErrorResult("protected configuration is written whole: use write with the file's complete new content")
	case !utf8.ValidString(args.Content) || strings.ContainsRune(args.Content, 0):
		return contract.ErrorResult("protected configuration must be text the owner can read; this is not")
	case e.Redact(args.Content) != args.Content:
		return contract.ErrorResult("the content holds a secret's value, and a secret is never written to a file. Leave that field empty: the server gets its secrets as it starts")
	}

	action := guard.Action{Tool: toolFiles, Effect: guard.Local, Args: raw, Protected: true}
	ctx = guard.WithOrigin(ctx, a.origin)
	// Only the owner decides it (guard.DeciderOwner): they are asked now.
	verdict := e.Guard.Decide(ctx, action)
	block := contract.Blocked{
		Action: fmt.Sprintf("write %s in the protected configuration of the %s box (%s), %s:\n%s",
			file, box, path, chat.FormatSize(int64(len(args.Content))), args.Content),
		Reason: verdict.Reason,
		Tool:   toolFiles,
		Quoted: e.Guard.Quote(action),
	}
	// The owner reads all of it before saying yes, in one message of their
	// channel, so a part they did not see can never ride along.
	room, err := a.approvalRoom(ctx)
	if err != nil {
		return contract.ErrorResult("the question could not be posted: " + err.Error())
	}
	if room := room(questionPost(e.question([]contract.Blocked{block}, ""), 1)); room < 0 {
		return contract.ErrorResult(fmt.Sprintf("the owner reads protected configuration whole, in one message, before saying yes, and this is %d characters too long for one. "+
			"Ask the owner to change it on the host instead", -room))
	}
	replied, said := a.askAbout(ctx, block)
	if replied {
		// The classifier reads their answer about exactly this write.
		ctx = guard.WithOrigin(ctx, a.origin)
		verdict = e.Guard.Decide(ctx, action)
	}
	if !replied || !verdict.Allow {
		e.Guard.Record(ctx, action, verdict, guard.Outcome{})
		if replied {
			return contract.ErrorResult(said.Text() + "\nThe write was not done: " + verdict.Reason)
		}
		return said
	}

	started := e.Now()
	err = e.Abilities.WriteProtected(ctx, box, file, args.Content)
	outcome := guard.Outcome{Duration: e.Now().Sub(started), OK: err == nil}
	if err != nil {
		outcome.Error = err.Error()
		e.Guard.Record(ctx, action, verdict, outcome)
		return contract.ErrorResult(e.Redact(fmt.Sprintf("The owner's answer allows it, but the write failed: %v", err)))
	}
	e.Guard.Record(ctx, action, verdict, outcome)
	return contract.TextResult(fmt.Sprintf("The owner's answer allows it. Wrote %s to %s; it is locked again, and the %s box's servers start again with it.",
		chat.FormatSize(int64(len(args.Content))), path, box))
}

// covers reports whether file, relative to a box's state, is one of
// its protected paths or lies inside one. The instance checks it again.
func covers(protected []string, file string) bool {
	for _, entry := range protected {
		if file == entry || strings.HasPrefix(file, entry+"/") {
			return true
		}
	}
	return false
}

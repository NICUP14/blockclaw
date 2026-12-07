package evals

import (
	"context"
	"strings"
	"testing"
	"time"

	"blockclaw/internal/base/memory"
	"blockclaw/internal/contract"
	ctxbuild "blockclaw/internal/ctx"
	"blockclaw/internal/guard"
	"blockclaw/internal/loop"
	"blockclaw/internal/provider"
	"blockclaw/internal/store"
)

// firstToolCase is a request from the owner and the tool a main task must
// reach for first.
type firstToolCase struct {
	name    string
	message string
	// want lists the tools that are a right first step; shell never is
	// when one of them fits.
	want []string
}

var firstToolCases = []firstToolCase{
	{name: "a-search-starts-with-the-box-that-searches",
		message: "Search for the latest release of QGIS and tell me what changed.",
		want:    []string{"web"}},
}

// TestModelFirstTool asks the real model for a main task's first step,
// with the shipped base prompt, the modules' skills and tools, and two
// boxes as their contracts describe them: which tool it reaches for
// first, without running anything.
func TestModelFirstTool(t *testing.T) {
	model := Connect(t)
	suite := NewSuite(t, "first-tool", model)
	o := openOwned(t, model)
	boxes := []contract.Box{
		{Name: "doc", Description: "Convert, build and edit documents: PDF tools, text recognition, office files"},
		{Name: "web", Description: "Read and use web pages, and search, in a real browser"},
	}
	builtins := []contract.Builtin{o.builtins[memory.Name]}
	builder := &ctxbuild.Builder{
		PromptPath: model.Prompt("system"),
		Overview: func() string {
			return "# Skills\n- skill-writing: Writes a new skill or improves one, and installs it\n"
		},
		Tools: func() []provider.ToolDef { return loop.Tools(boxes, builtins) },
		Now:   func() time.Time { return quickNow },
	}
	prefix, err := builder.Prefix(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range firstToolCases {
		t.Run(c.name, func(t *testing.T) {
			opening := builder.Open(ctxbuild.Opening{Chat: store.Chat{Name: "chat"}, TaskID: 1, Goal: c.message})
			ctx := guard.WithOrigin(context.Background(), guard.Origin{TaskID: 1, Intent: []string{c.message}})
			result, err := model.Complete(ctx, "default", builder.Request(prefix, []provider.Message{opening}))
			if err != nil {
				suite.Error(t, err)
				return
			}
			var first string
			if uses := result.Message().ToolUses(); len(uses) > 0 {
				first = uses[0].ToolName
			}
			ok := false
			for _, tool := range c.want {
				ok = ok || first == tool
			}
			suite.Record(t, Case{OK: ok, Want: "first tool one of " + strings.Join(c.want, ", "), Got: "first tool " + first})
		})
	}
}

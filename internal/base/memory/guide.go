package memory

import (
	"embed"
	"io/fs"

	"blockclaw/internal/contract"
)

// What memory teaches the rest of Claw about itself (contract.Guide),
// added only while memory is in use: its skill, which ships in etc/skills,
// and fixed text compiled in.
var (
	//go:embed prompts/quick.md
	quickGuide string
	//go:embed prompts/result-check.md
	resultGuide string

	guide = contract.Guide{Skills: []string{"using-memory"}, Quick: quickGuide, QuickTools: []string{"*"}, ResultCheck: resultGuide}
)

// The instructions of the module's questions to the model, which bootstrap
// installs to /etc/claw/prompts/memory for the owner to edit
// (contract.Module.Prompts). quick.md and result-check.md beside them are
// compiled-in guidance, not among them.
//
//go:embed prompts/organise.md prompts/keep.md prompts/preference.md prompts/owner.md
var promptFiles embed.FS

// prompts are the files above at the top of their own tree.
var prompts = func() fs.FS {
	sub, err := fs.Sub(promptFiles, "prompts")
	if err != nil {
		panic(err) // the embedded folder is always there
	}
	return sub
}()

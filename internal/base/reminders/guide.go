package reminders

import (
	_ "embed"

	"blockclaw/internal/contract"
)

// What reminders teaches the rest of Claw about itself (contract.Guide),
// added only while reminders is in use: its skill, which ships in etc/skills,
// and fixed text compiled in.
var (
	//go:embed prompts/quick.md
	quickGuide string
	//go:embed prompts/result-check.md
	resultGuide string

	guide = contract.Guide{Skills: []string{"using-reminders"}, Quick: quickGuide, QuickTools: []string{"*"}, ResultCheck: resultGuide}
)

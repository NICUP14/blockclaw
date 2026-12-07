package issues

import "blockclaw/internal/contract"

// What issues teaches the rest of Claw about itself (contract.Guide),
// added only while issues is in use: its skill, which ships in etc/skills,
// and fixed text compiled in.
var guide = contract.Guide{Skills: []string{"using-issues"}}

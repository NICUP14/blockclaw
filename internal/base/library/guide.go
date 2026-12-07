package library

import "blockclaw/internal/contract"

// What the library teaches the rest of Claw about itself (contract.Guide),
// added only while the library is in use: its skill, which ships in etc/skills,
// and fixed text compiled in.
var guide = contract.Guide{Skills: []string{"using-library"}}

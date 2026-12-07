package system

import "blockclaw/internal/contract"

// Guide is what the system module teaches the rest of Claw about
// itself (contract.Guide), which the kernel adds only while the module
// is in use, as it does a module's. Its skill ships in etc/skills.
var Guide = contract.Guide{Skills: []string{"using-system"}}

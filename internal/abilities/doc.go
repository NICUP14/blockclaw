// Package abilities is the ability system: everything the agent can use
// beyond its handful of core tools.
//
// An ability is a named set of tools. It is either an MCP server described
// by a manifest, or a built-in that runs inside the kernel and implements
// the same contract (Builtin). The model reaches an MCP through its
// box's tool and catalog, and a built-in through a tool of its own
// (catalog.go); every call goes through Call either way.
package abilities

// Package blockclaw holds the files that ship with the binary: the default
// configuration, policy, prompts, skills, box recipes and the service
// unit. `claw bootstrap` installs them from here, so a single
// binary is enough to set up a new machine.
package blockclaw

import "embed"

// Files is the tree of shipped files:
//
//	etc/           installs to /etc/claw (root-owned, read-only to the kernel)
//	boxes/         the shell's default box, installs to /etc/claw/boxes
//	tools/deploy/  the systemd units, the AppArmor profiles and the pinned model gateway
//
// Blocks are not here: they live in blocks/ and install with their
// own script, so adding or changing one never needs a new binary.
//
//go:embed etc boxes tools/deploy
var Files embed.FS

// Docs is the repository's documentation: README.md and docs/*.md. Bootstrap
// installs it as the reference files of the claw-guide skill, so the
// agent reads the same documents the owner does and nothing is copied by
// hand. It is apart from Files because the documents describe blocks
// too, which nothing else in the binary may name.
//
//go:embed README.md docs/*.md
var Docs embed.FS

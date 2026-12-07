package receipt

import (
	"path/filepath"
	"regexp"
	"strings"
)

// The kinds of entry blocks/install writes in a block's receipt.
const (
	Box         = "box"        // the block's own box folder
	Step        = "step"       // its step in one of Claw's boxes, recipe.d/<block>.sh
	StepFiles   = "step-files" // the files that step installs from, recipe.d/<block>
	BoxPart     = "box-part"   // its part of that box's contract, box.d/<block>.yaml
	Skill       = "skill"      // a skill's folder
	Job         = "job"        // a job it installed, with its checksum
	Ability     = "ability"    // its protected ability's manifest, with its checksum
	KeptJob     = "kept-job"   // a job of the owner's it found and kept
	KeptAbility = "kept-ability"
	Secret      = "secret" // a secret's name: never removed
)

// The kinds of entry bootstrap writes in Claw's own receipt.
const (
	File   = "file"   // a file it installed into /etc/claw, with its checksum
	Folder = "folder" // a folder it made there, removed only when empty
)

// Summed says whether an entry of a block's receipt keeps the checksum of
// its file: a job and an ability are the owner's to change, so one changed
// since is kept.
func Summed(what string) bool { return what == Job || what == Ability }

// Owners says whether an entry of a block's receipt is not the block's:
// a secret, which may serve something else too, or what the owner kept.
func Owners(what string) bool { return what == Secret || strings.HasPrefix(what, "kept-") }

var (
	part       = `[a-z0-9][a-zA-Z0-9_.-]*`
	secretName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Blocks are the places blocks/install writes, in etc (/etc/claw).
func Blocks(etc string) Places {
	quoted := regexp.QuoteMeta(filepath.Clean(etc))
	at := func(pattern string) *regexp.Regexp { return regexp.MustCompile("^" + quoted + pattern + "$") }
	kinds := map[string]*regexp.Regexp{
		Box:         at("/boxes/" + part),
		Step:        at("/boxes/" + part + `/recipe\.d/` + part + `\.sh`),
		StepFiles:   at("/boxes/" + part + `/recipe\.d/` + part),
		BoxPart:     at("/boxes/" + part + `/box\.d/` + part + `\.yaml`),
		Skill:       at("/skills/" + part),
		Job:         at("/jobs/" + part + `\.yaml`),
		KeptJob:     at("/jobs/" + part + `\.yaml`),
		Ability:     at("/abilities/" + part + `\.yaml`),
		KeptAbility: at("/abilities/" + part + `\.yaml`),
	}
	return func(what, path string) bool {
		if what == Secret {
			return secretName.MatchString(path)
		}
		pattern, ok := kinds[what]
		return ok && pattern.MatchString(path)
	}
}

// Claws are the places bootstrap writes Claw's own files: anything inside
// etc (/etc/claw), never etc itself.
func Claws(etc string) Places {
	etc = filepath.Clean(etc)
	return func(what, path string) bool {
		return (what == File || what == Folder) && strings.HasPrefix(path, etc+"/") && path != etc+"/"
	}
}

package paths

// Where an instance sees the skill folders, mounted read-only. Instances
// never get a writable copy of a skill, so nothing running in one can
// change the instructions or scripts a later task trusts.
const (
	InstanceOwnerSkills     = "/opt/claw/skills/owner"
	InstanceInstalledSkills = "/opt/claw/skills/installed"
)

// InstanceSource is where a build copies the files a recipe of root's
// installs from: the box's src/ here, a step's in a folder of the
// step's name. Root's, read-only to the agent user.
const InstanceSource = "/opt/claw/src"

// InstanceBuiltMarker is written inside an instance when its recipe
// finished, holding the recipe's fingerprint. An instance without it
// was interrupted mid-build, and one with another fingerprint was built
// from something that has changed since: either is rebuilt.
const InstanceBuiltMarker = "/var/lib/claw-built"

// InstanceProtectHelper is where the base setup installs the helper that
// protects a box's configuration (protect.sh); doctor --deep runs it too.
const InstanceProtectHelper = "/usr/local/sbin/claw-protect"

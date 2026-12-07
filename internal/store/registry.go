package store

import (
	"database/sql"
	"time"
)

// Ability kinds.
const (
	CapMCP    = "mcp"
	CapSkill  = "skill"
	CapPlugin = "plugin"
)

// Who installed an ability.
const (
	InstalledByOwner = "owner"
	InstalledByAgent = "agent"
)

// Ability is one row of the registry: an installed MCP, skill or plugin.
type Ability struct {
	Name        string
	Kind        string
	Source      string // git URL, path or package name it came from
	Version     string // version or commit
	InstalledBy string
	Box         string // the box it lives in, if any
	Parent      string // the plugin that installed it, if any
	Enabled     bool
	Pinned      bool // update skips it
	Uses        int  // successful uses
	Installed   time.Time
}

const abilityColumns = `name, kind, source, version, installed_by, category, parent,
	enabled, pinned, uses, installed`

func scanAbility(row interface{ Scan(...any) error }) (Ability, error) {
	var c Ability
	var enabled, pinned int
	var installed int64
	err := row.Scan(&c.Name, &c.Kind, &c.Source, &c.Version, &c.InstalledBy, &c.Box,
		&c.Parent, &enabled, &pinned, &c.Uses, &installed)
	c.Enabled, c.Pinned, c.Installed = enabled != 0, pinned != 0, fromUnix(installed)
	return c, notFound(err)
}

// PutAbility inserts or replaces a registry row.
func (c *Core) PutAbility(r Ability) error {
	if r.Installed.IsZero() {
		r.Installed = time.Now()
	}
	_, err := c.db.Exec(`INSERT INTO capabilities (`+abilityColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET kind = excluded.kind, source = excluded.source,
			version = excluded.version, installed_by = excluded.installed_by,
			category = excluded.category, parent = excluded.parent, enabled = excluded.enabled,
			pinned = excluded.pinned, uses = excluded.uses`,
		r.Name, r.Kind, r.Source, r.Version, r.InstalledBy, r.Box, r.Parent,
		boolToInt(r.Enabled), boolToInt(r.Pinned), r.Uses, toUnix(r.Installed))
	return err
}

// Ability returns one registry row.
func (c *Core) Ability(name string) (Ability, error) {
	return scanAbility(c.db.QueryRow("SELECT "+abilityColumns+" FROM capabilities WHERE name = ?", name))
}

// Abilities lists the whole registry by name.
func (c *Core) Abilities() ([]Ability, error) {
	rows, err := c.db.Query("SELECT " + abilityColumns + " FROM capabilities ORDER BY name")
	if err != nil {
		return nil, err
	}
	return collect(rows, scanAbility)
}

// AbilityParts lists what a plugin installed.
func (c *Core) AbilityParts(plugin string) ([]Ability, error) {
	rows, err := c.db.Query("SELECT "+abilityColumns+" FROM capabilities WHERE parent = ? ORDER BY name", plugin)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanAbility)
}

// DeleteAbility removes a registry row and, for a plugin, every row it
// installed, in one step.
func (c *Core) DeleteAbility(name string) error {
	return c.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM capabilities WHERE parent = ?", name); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM capabilities WHERE name = ?", name)
		return err
	})
}

// RecordUse counts one successful use of an ability. Built-ins and
// protected abilities have no registry row, so for them it does nothing.
func (c *Core) RecordUse(name string) error {
	_, err := c.db.Exec("UPDATE capabilities SET uses = uses + 1 WHERE name = ?", name)
	return err
}

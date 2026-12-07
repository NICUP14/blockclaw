package abilities

import (
	"blockclaw/internal/contract"
	"database/sql"
	"encoding/json"
	"errors"

	"blockclaw/internal/guard"
	"blockclaw/internal/store"
)

// Index is catalog.db: every tool, resource and skill, with what each
// ability reported about it. It is only a cache of what the abilities themselves report,
// so the file can be deleted and is rebuilt from the manifests.
type Index struct{ db *sql.DB }

// Kinds of thing the index holds.
const (
	KindTool     = "tool"
	KindResource = "resource"
	KindSkill    = "skill"
)

// skillOwner is the pseudo-ability skills are indexed under.
const skillOwner = ""

var indexMigrations = []string{`
CREATE TABLE entries (
    id          INTEGER PRIMARY KEY,
    capability  TEXT NOT NULL,           -- '' for skills
    kind        TEXT NOT NULL,           -- tool | resource | skill
    name        TEXT NOT NULL,           -- tool name, resource URI or skill name
    title       TEXT NOT NULL DEFAULT '',-- a resource's human name
    description TEXT NOT NULL,
    schema      TEXT NOT NULL DEFAULT '',-- a tool's argument schema
    effect      TEXT NOT NULL DEFAULT '',
    UNIQUE (capability, kind, name)
);

-- The searchable text of each entry; rowid matches entries.id. The porter
-- stemmer makes "exporting" match "export"; diacritics are ignored.
CREATE VIRTUAL TABLE entries_fts USING fts5(
    capability, name, description, params,
    tokenize = 'porter unicode61 remove_diacritics 2'
);

-- What each capability looked like when it was indexed, so an unchanged
-- one is not listed again after a restart.
CREATE TABLE indexed (
    capability  TEXT PRIMARY KEY,
    fingerprint TEXT NOT NULL
);
`, `
-- Nothing is searched by keyword any more: every tool is read in its
-- category's catalog.
DROP TABLE entries_fts;
`}

// OpenIndex opens (and if needed creates) the index at path.
func OpenIndex(path string) (*Index, error) {
	db, err := store.Open(path, indexMigrations)
	if err != nil {
		return nil, err
	}
	return &Index{db: db}, nil
}

// Close releases the database.
func (i *Index) Close() error { return i.db.Close() }

// Replace stores an ability's tools and resources, dropping whatever was
// indexed for it before. fingerprint identifies the state that was listed.
func (i *Index) Replace(ability, fingerprint string, tools []contract.Tool, resources []contract.Resource) error {
	return i.inTx(func(tx *sql.Tx) error {
		if err := removeEntries(tx, ability, KindTool, KindResource); err != nil {
			return err
		}
		for _, tool := range tools {
			if err := insertEntry(tx, ability, KindTool, tool.Name, "", tool.Description,
				string(tool.Schema), string(tool.Effect)); err != nil {
				return err
			}
		}
		for _, resource := range resources {
			if err := insertEntry(tx, ability, KindResource, resource.URI, resource.Name,
				resource.Description, "", string(guard.Read)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO indexed (capability, fingerprint) VALUES (?, ?)
			ON CONFLICT (capability) DO UPDATE SET fingerprint = excluded.fingerprint`, ability, fingerprint)
		return err
	})
}

// ReplaceSkills stores the current set of skills.
func (i *Index) ReplaceSkills(skills []*Skill) error {
	return i.inTx(func(tx *sql.Tx) error {
		if err := removeEntries(tx, skillOwner, KindSkill); err != nil {
			return err
		}
		for _, skill := range skills {
			if err := insertEntry(tx, skillOwner, KindSkill, skill.Name, "", skill.Description, "", ""); err != nil {
				return err
			}
		}
		return nil
	})
}

// Remove drops everything indexed for an ability.
func (i *Index) Remove(ability string) error {
	return i.inTx(func(tx *sql.Tx) error {
		if err := removeEntries(tx, ability, KindTool, KindResource); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM indexed WHERE capability = ?", ability)
		return err
	})
}

func removeEntries(tx *sql.Tx, ability string, kinds ...string) error {
	for _, kind := range kinds {
		if _, err := tx.Exec("DELETE FROM entries WHERE capability = ? AND kind = ?", ability, kind); err != nil {
			return err
		}
	}
	return nil
}

func insertEntry(tx *sql.Tx, ability, kind, name, title, description, schema, effect string) error {
	_, err := tx.Exec(`INSERT INTO entries (capability, kind, name, title, description, schema, effect)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, ability, kind, name, title, description, schema, effect)
	return err
}

// Fingerprint returns what an ability looked like when it was indexed,
// or "" when it is not indexed.
func (i *Index) Fingerprint(ability string) (string, error) {
	var fingerprint string
	err := i.db.QueryRow("SELECT fingerprint FROM indexed WHERE capability = ?", ability).Scan(&fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return fingerprint, err
}

// Indexed lists the abilities that have been indexed.
func (i *Index) Indexed() ([]string, error) {
	rows, err := i.db.Query("SELECT capability FROM indexed ORDER BY capability")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// Hit is one entry of the index.
type Hit struct {
	Kind        string
	Ability     string
	Name        string // tool name, resource URI or skill name
	Title       string
	Description string
	Schema      json.RawMessage
	Effect      guard.Effect
}

// FullName is how the model refers to a tool: "ability.tool".
func (h Hit) FullName() string { return h.Ability + "." + h.Name }

const hitColumns = "e.kind, e.capability, e.name, e.title, e.description, e.schema, e.effect"

func scanHit(row interface{ Scan(...any) error }) (Hit, error) {
	var hit Hit
	var schema, effect string
	err := row.Scan(&hit.Kind, &hit.Ability, &hit.Name, &hit.Title, &hit.Description, &schema, &effect)
	hit.Schema, hit.Effect = json.RawMessage(schema), guard.Effect(effect)
	return hit, err
}

// Tool looks one tool up by ability and name.
func (i *Index) Tool(ability, name string) (Hit, bool, error) {
	hit, err := scanHit(i.db.QueryRow("SELECT "+hitColumns+` FROM entries e
		WHERE e.capability = ? AND e.kind = ? AND e.name = ?`, ability, KindTool, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Hit{}, false, nil
	}
	return hit, err == nil, err
}

// Of lists everything indexed for an ability: tools first, by name.
func (i *Index) Of(ability string) ([]Hit, error) {
	rows, err := i.db.Query("SELECT "+hitColumns+` FROM entries e
		WHERE e.capability = ? AND e.kind != ? ORDER BY e.kind DESC, e.name`, ability, KindSkill)
	if err != nil {
		return nil, err
	}
	return collectHits(rows)
}

// All returns every entry of the index, grouped by ability and sorted
// by name within it. Skills come under the empty ability name.
func (i *Index) All() (map[string][]Hit, error) {
	rows, err := i.db.Query("SELECT " + hitColumns + " FROM entries e ORDER BY e.capability, e.kind, e.name")
	if err != nil {
		return nil, err
	}
	hits, err := collectHits(rows)
	if err != nil {
		return nil, err
	}
	grouped := map[string][]Hit{}
	for _, hit := range hits {
		grouped[hit.Ability] = append(grouped[hit.Ability], hit)
	}
	return grouped, nil
}

func collectHits(rows *sql.Rows) ([]Hit, error) {
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		hit, err := scanHit(rows)
		if err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

func (i *Index) inTx(fn func(*sql.Tx) error) error {
	tx, err := i.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

package abilities

import (
	"blockclaw/internal/contract"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"blockclaw/internal/guard"
)

func openIndex(t *testing.T) *Index {
	t.Helper()
	index, err := OpenIndex(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { index.Close() })
	return index
}

func tool(name, description, schema string, effect guard.Effect) contract.Tool {
	return contract.Tool{Name: name, Description: description, Schema: json.RawMessage(schema), Effect: effect}
}

// seedIndex fills an index with a small but realistic set of abilities.
func seedIndex(t *testing.T, index *Index) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(index.Replace("cad", "v1", []contract.Tool{
		tool("export", "Export the current drawing to a file", `{"type":"object","properties":{"format":{"type":"string","enum":["pdf","dxf"],"description":"Output format"},"sheet":{"type":"string"},"path":{"type":"string"}},"required":["format","path"]}`, guard.Local),
		tool("draw_line", "Draw a line between two points", `{"type":"object","properties":{"from":{"type":"array"},"to":{"type":"array"}}}`, guard.Local),
		tool("list_layers", "List the layers of the drawing", `{"type":"object","properties":{}}`, guard.Read),
		tool("preview", "Render a preview image of the drawing", `{"type":"object","properties":{}}`, guard.Read),
	}, []contract.Resource{{URI: "cad://drawings/current", Name: "Current drawing", Description: "The drawing that is open", MIMEType: "application/dxf"}}))
	must(index.Replace("browser", "v1", []contract.Tool{
		tool("open", "Open a web page and return its readable text", `{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`, guard.Read),
		tool("click", "Click an element on the page", `{"type":"object","properties":{"selector":{"type":"string"}}}`, guard.External),
		tool("screenshot", "Take a screenshot of the page", `{"type":"object","properties":{}}`, guard.Read),
		tool("pdf_save", "Save the current page as a PDF file", `{"type":"object","properties":{"path":{"type":"string"}}}`, guard.Local),
	}, nil))
	must(index.Replace("mail", "v1", []contract.Tool{
		tool("imap_search_emails", "Search for emails in a mailbox", `{"type":"object","properties":{"query":{"type":"string"}}}`, guard.Read),
		tool("imap_save_draft", "Save an email as a draft without sending it", `{"type":"object","properties":{"to":{"type":"string"},"subject":{"type":"string"}}}`, guard.Local),
	}, nil))
	must(index.ReplaceSkills([]*Skill{
		{Name: "plot-sheets", Description: "Plot drawing sheets to PDF with the CAD ability"},
		{Name: "research", Description: "Fan sub-questions out to workers and write a report"},
	}))
}

func TestReplaceRemoveAndLookup(t *testing.T) {
	index := openIndex(t)
	seedIndex(t, index)

	hit, found, err := index.Tool("cad", "export")
	if err != nil || !found || hit.Effect != guard.Local || !strings.Contains(string(hit.Schema), `"format"`) {
		t.Fatalf("contract.Tool(cad, export) = %+v, %v, %v", hit, found, err)
	}
	if _, found, _ := index.Tool("cad", "nonexistent"); found {
		t.Error("a tool that does not exist was found")
	}

	of, _ := index.Of("cad")
	if len(of) != 5 || of[0].Kind != KindTool || of[4].Kind != KindResource {
		t.Errorf("Of(cad) = %d entries, want 4 tools then 1 resource: %+v", len(of), of)
	}

	// Re-indexing replaces the old tool list entirely.
	index.Replace("cad", "v2", []contract.Tool{tool("plot", "Plot a sheet", `{"type":"object"}`, guard.Local)}, nil)
	if _, found, _ := index.Tool("cad", "export"); found {
		t.Error("a tool removed by the server is still indexed")
	}
	if fingerprint, _ := index.Fingerprint("cad"); fingerprint != "v2" {
		t.Errorf("fingerprint = %q, want v2", fingerprint)
	}

	index.Remove("browser")
	if of, _ := index.Of("browser"); len(of) != 0 {
		t.Errorf("a removed ability is still indexed: %v", of)
	}
	if fingerprint, _ := index.Fingerprint("browser"); fingerprint != "" {
		t.Errorf("fingerprint of a removed ability = %q", fingerprint)
	}
	if indexed, _ := index.Indexed(); strings.Join(indexed, ",") != "cad,mail" {
		t.Errorf("Indexed() = %v", indexed)
	}

	// Skills are replaced as a set.
	index.ReplaceSkills([]*Skill{{Name: "new-skill", Description: "Something new about drawings"}})
	all, _ := index.All()
	var skills []string
	for _, hit := range all[skillOwner] {
		skills = append(skills, hit.Name)
	}
	if strings.Join(skills, ",") != "new-skill" {
		t.Errorf("skills after ReplaceSkills = %q", skills)
	}
}

func TestCompactSchema(t *testing.T) {
	long := strings.Repeat("very long ", 40)
	schema := json.RawMessage(`{
		"$schema": "http://json-schema.org/draft-07/schema#",
		"title": "ExportArgs",
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"format": {"type": "string", "enum": ["pdf", "dxf"], "description": "` + long + `", "examples": ["pdf"]},
			"scale": {"type": "number", "description": "1 < scale"}
		},
		"required": ["format"]
	}`)
	compact := CompactSchema(schema)

	for _, gone := range []string{"$schema", "title", "additionalProperties", "examples", "\n", "  "} {
		if strings.Contains(compact, gone) {
			t.Errorf("compact schema still contains %q: %s", gone, compact)
		}
	}
	for _, kept := range []string{`"enum":["pdf","dxf"]`, `"required":["format"]`, `"type":"number"`, `1 < scale`} {
		if !strings.Contains(compact, kept) {
			t.Errorf("compact schema lost %q: %s", kept, compact)
		}
	}
	if !strings.Contains(compact, strings.Join(strings.Fields(long), " ")) {
		t.Errorf("a %d-character description was not kept whole: %s", len(long), compact)
	}
	if CompactSchema(schema) != compact {
		t.Error("CompactSchema is not deterministic")
	}
	if got := CompactSchema(nil); got != emptyObjectSchema {
		t.Errorf("CompactSchema(nil) = %s", got)
	}
}

func TestValidateArgs(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"format":{"type":"string","enum":["pdf","dxf"]},"sheet":{"type":"integer"}},"required":["format"],"additionalProperties":false}`)
	tests := []struct {
		name, args, want string // want "" means valid
	}{
		{"valid", `{"format":"pdf","sheet":2}`, ""},
		{"missing required", `{}`, `missing properties: ["format"]`},
		{"not in enum", `{"format":"png"}`, "enum: png does not equal any of"},
		{"wrong type", `{"format":"pdf","sheet":"one"}`, `has type "string", want "integer"`},
		{"unknown property", `{"format":"pdf","extra":1}`, `unexpected additional properties ["extra"] (the tool's arguments are: format, sheet)`},
		{"not an object", `[1]`, "must be a JSON object, not an array"},
		{"not JSON", `{bad`, "not valid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateArgs(schema, json.RawMessage(tt.args))
			if tt.want == "" {
				if err != nil {
					t.Errorf("valid arguments were rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}

	// Empty arguments mean an empty object; a schema that is not even JSON
	// leaves nothing to check, and lets the call through to the server.
	if err := ValidateArgs(json.RawMessage(`{"type":"object"}`), nil); err != nil {
		t.Errorf("empty arguments: %v", err)
	}
	if err := ValidateArgs(json.RawMessage(`{"type":`), json.RawMessage(`{}`)); err != nil {
		t.Errorf("unreadable schema: %v", err)
	}
}

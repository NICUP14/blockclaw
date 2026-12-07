package loop

import (
	"encoding/json"
	"fmt"
	"strings"

	"blockclaw/internal/contract"
	"blockclaw/internal/provider"
	"blockclaw/internal/textutil"
)

// Names of the core tools. Beside them the model is given one tool per
// box that holds abilities and one per built-in in use (Tools);
// a task keeps the tools it started with, so its cached prefix never
// changes while it runs.
const (
	toolLoadSkill = "load_skill"
	toolShell     = "shell"
	toolFiles     = "files"
	toolSpawn     = "spawn"
	toolReport    = "report"
)

// CoreTools returns the definitions of the core tools, in a fixed order.
func CoreTools() []provider.ToolDef {
	return []provider.ToolDef{
		{
			Name:        toolLoadSkill,
			Description: "Load a skill's instructions into this conversation. Skills describe how to approach a kind of request.",
			Schema:      schema(`{"name":{"type":"string","description":"The skill's name, as the list of skills or a box's catalog gives it"}}`, "name"),
		},
		{
			Name: toolShell,
			Description: "Run programs and skill scripts in a box (never on the host). " +
				"It reads the workspace except other boxes' state, and writes only its box's state and share folders: " +
				"$CLAW_STATE and $CLAW_SHARE name them, $CLAW_BOX the box. " +
				"It starts in this task's work folder in the box, which keeps its files from one call to the next. " +
				"Box home (offline) is the only one that writes the rest of the workspace, such as the task's out/; it sees no box's state.",
			Schema: schema(`{`+
				`"cmd":{"type":"string","description":"The command line, run with bash"},`+
				`"box":{"type":"string","description":"The box to run in, or home; defaults to the shell's own, normally default (online)"},`+
				`"cwd":{"type":"string","description":"Working directory inside the workspace; defaults to this task's work folder in the box"},`+
				`"timeout_seconds":{"type":"integer","minimum":1,"maximum":3600,"description":"How long the command may run; defaults to the standard tool timeout"}`+
				`}`, "cmd"),
		},
		{
			Name: toolFiles,
			Description: "Work with files in the workspace /home/claw/.claw. read returns text (or an image); write and append create or change a file; " +
				"list shows a folder; send attaches a file to your next report or to the final result. " +
				"read and list also open the owner's skills (/opt/claw/skills/owner), the owner's folders in /etc/claw, " +
				"and Claw's settings /etc/claw/config.yaml, /etc/claw/rules.yaml and /etc/claw/litellm.yaml; these are read-only. " +
				"A box's state (state/<box>) is read-only too, except its protected configuration, the paths its recipe protects: " +
				"a write there always goes to the owner, who sees the whole content and says yes or no.",
			Schema: schema(`{`+
				`"action":{"type":"string","enum":["read","write","append","list","send"],"description":"What to do"},`+
				`"path":{"type":"string","description":"A path inside the workspace (relative paths start at the workspace root), or for read and list one inside the owner's skills, folders or settings"},`+
				`"content":{"type":"string","description":"For write and append: the text"},`+
				`"offset":{"type":"integer","minimum":1,"description":"For read: the first line to return (1 is the first line)"},`+
				`"limit":{"type":"integer","minimum":1,"description":"For read: how many lines to return"}`+
				`}`, "action", "path"),
		},
		{
			Name: toolSpawn,
			Description: "Start a worker: a sub-agent with its own small context that works on one narrow brief and returns a short finding. " +
				"Workers spawned in one step run in parallel. Workers cannot spawn workers.",
			Schema: schema(`{`+
				`"brief":{"type":"string","description":"Exactly what the worker should find out or produce"},`+
				`"role":{"type":"string","description":"The model role the worker runs on; leave it out for the usual one. smart thinks harder and costs more"}`+
				`}`, "brief"),
		},
		{
			Name: toolReport,
			Description: "Post to the owner, in this task's chat unless you name another with chat. kind update (default) posts an interim note silently. " +
				"kind result ends the task with this text as the answer; kind failed ends it saying what you tried, where you stopped and what would unblock you. " +
				"kind needs_you asks one question and waits. " +
				"kind nothing ends a task Claw started on its own, not the owner, when it found nothing worth reporting: nothing is posted. " +
				"kind plan, only after Claw tells you an action was blocked, puts your plan to the owner once and waits.",
			Schema: schema(`{`+
				`"text":{"type":"string","description":"The message, in simple markdown (bold, italic, code, links, lists)"},`+
				`"kind":{"type":"string","enum":["update","result","failed","needs_you","nothing","plan"],"description":"What kind of message this is"},`+
				`"files":{"type":"array","items":{"type":"string"},"description":"Workspace paths of files to attach"},`+
				`"default":{"type":"string","description":"For needs_you: what you will go with if there is no answer"},`+
				`"deadline":{"type":"string","description":"For needs_you: how long to wait, such as 30m or 2h"},`+
				`"important":{"type":"boolean","description":"For the result of a task Claw started on its own: true if it is worth a notification"},`+
				`"urgent":{"type":"boolean","description":"For a result: true if the owner must know within the hour; the phone buzzes"},`+
				`"done":{"type":"boolean","description":"For a task Claw started on its own: true when what it was started for is fulfilled; what started it then hears that it is finished"},`+
				`"chat":{"type":"string","description":"The name of another chat to post in instead of this task's, such as Weekly report; it is opened the first time. The task's status stays here"},`+
				`"replies":{"type":"array","items":{"type":"string"},"description":"Short replies the owner may want to send to this message as they are, such as Yes and No under a question or Shorter please under a result. The owner may send one as it is, by pressing or typing it, and it reaches you like any reply they type"},`+
				`"requests":{"type":"array","items":{"type":"string"},"description":"For needs_you and plan: each separate request you ask the owner to approve, one per item, naming what it does. With several, the owner approves each on its own: Claw numbers them and offers the replies"}`+
				`}`, "text"),
		},
	}
}

// Tools returns every tool the model is given: the core tools, then one
// per box, then one per built-in. A box or built-in named like a
// core tool is left out: the core tool keeps its name.
func Tools(boxes []contract.Box, builtins []contract.Builtin) []provider.ToolDef {
	tools := CoreTools()
	taken := map[string]bool{}
	for _, tool := range tools {
		taken[tool.Name] = true
	}
	for _, box := range boxes {
		if taken[box.Name] {
			continue
		}
		taken[box.Name] = true
		tools = append(tools, provider.ToolDef{
			Name:        box.Name,
			Description: box.Description + " This is the " + box.Name + " box.",
			Schema: schema(`{`+
				`"action":{"type":"string","description":"catalog, or a tool's full name from the catalog, ability.tool"},`+
				`"arguments":{"type":"object","description":"The tool's arguments, as the catalog gives them; leave out for catalog"}`+
				`}`, "action"),
		})
	}
	for _, builtin := range builtins {
		if taken[builtin.Name()] {
			continue
		}
		taken[builtin.Name()] = true
		var actions []string
		for _, tool := range builtin.Tools() {
			actions = append(actions, tool.Name)
		}
		encoded, _ := json.Marshal(actions)
		tools = append(tools, provider.ToolDef{
			Name:        builtin.Name(),
			Description: strings.TrimRight(strings.TrimSpace(builtin.Description()), ".") + ". Actions: " + strings.Join(actions, ", ") + ".",
			Schema: schema(fmt.Sprintf(`{`+
				`"action":{"type":"string","enum":%s,"description":"What to do"},`+
				`"arguments":{"type":"object","description":"The action's arguments"}`+
				`}`, encoded), "action"),
		})
	}
	return tools
}

// schema builds an object schema from its properties and required names.
func schema(properties string, required ...string) json.RawMessage {
	encoded, _ := json.Marshal(required)
	return json.RawMessage(`{"type":"object","properties":` + properties + `,"required":` + string(encoded) + `,"additionalProperties":false}`)
}

// The argument structs of the core tools.

// toolArgs are the arguments of a box's or a built-in's tool.
type toolArgs struct {
	Action    string          `json:"action"`
	Arguments json.RawMessage `json:"arguments"`
}

type loadSkillArgs struct {
	Name string `json:"name"`
}

type shellArgs struct {
	Cmd            string `json:"cmd"`
	Box            string `json:"box"`
	Cwd            string `json:"cwd"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

type filesArgs struct {
	Action  string `json:"action"`
	Path    string `json:"path"`
	Content string `json:"content"`
	Offset  int    `json:"offset"`
	Limit   int    `json:"limit"`
}

type spawnArgs struct {
	Brief string `json:"brief"`
	Role  string `json:"role"`
}

type reportArgs struct {
	Text      string   `json:"text"`
	Kind      string   `json:"kind"`
	Files     []string `json:"files"`
	Default   string   `json:"default"`
	Deadline  string   `json:"deadline"`
	Important bool     `json:"important"`
	Urgent    bool     `json:"urgent"`
	Done      bool     `json:"done"`
	Replies   []string `json:"replies"`
	Chat      string   `json:"chat"`
	Requests  []string `json:"requests"`
}

// Kinds of report.
const (
	reportUpdate   = "update"
	reportResult   = "result"
	reportFailed   = "failed"
	reportNeedsYou = "needs_you"
	reportNothing  = "nothing"
	reportPlan     = "plan"
)

// coreAbout is a core tool's description in one sentence, for a question
// about a blocked call of it.
func coreAbout(tool string) string {
	for _, def := range CoreTools() {
		if def.Name == tool {
			return textutil.FirstSentence(def.Description, 200)
		}
	}
	return ""
}

package blockclaw

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Rule 1 of AGENTS.md: Claw names no block or ability. The binary's code, its
// prompts, policy, default configuration, core skills and the files it
// ships never name an ability that comes from outside. A block is
// known by its folder in blocks/ and by the names its abilities'
// manifests declare; none of those may appear as a word in what ships.
//
// Only the exception tables AGENTS.md names may name what they connect,
// and they connect no block. In Go code only comments and string
// literals count: an identifier such as a variable called doc names
// nothing. A word that merely contains a name ("document", "e-mail",
// "website") is not the name.
func TestClawNamesNoBlock(t *testing.T) {
	names := blockNames(t)
	if len(names) == 0 {
		t.Fatal("found no blocks in blocks/; the test would prove nothing")
	}
	pattern := regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(` + strings.Join(names, "|") + `)(?:$|[^a-z0-9_-])`)
	exceptions := map[string]bool{
		"internal/provider/kinds.go": true, // model API formats
		"internal/kernel/parts.go":   true, // chat adapters
		"internal/kernel/modules.go": true, // built-in modules
	}

	// Plain English that happens to start with a block's name: a web
	// page is content any ability may fetch, not the web block.
	ordinary := regexp.MustCompile(`(?i)\bweb (pages?|address(es)?|interface)\b`)

	var hits []string
	check := func(file string, line int, text string) {
		text = ordinary.ReplaceAllString(text, " ")
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			hits = append(hits, fmt.Sprintf("%s:%d names %q", file, line, strings.ToLower(match[1])))
		}
	}

	// The Go code that makes the binary.
	goFiles := []string{"assets.go"}
	for _, root := range []string{"cmd", "internal"} {
		filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				goFiles = append(goFiles, filepath.ToSlash(path))
			}
			return err
		})
	}
	for _, file := range goFiles {
		if exceptions[file] {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		files := token.NewFileSet()
		var scan scanner.Scanner
		scan.Init(files.AddFile(file, -1, len(source)), source, nil, scanner.ScanComments)
		for {
			at, kind, literal := scan.Scan()
			if kind == token.EOF {
				break
			}
			if kind != token.COMMENT && kind != token.STRING && kind != token.CHAR {
				continue
			}
			start := files.Position(at).Line
			for i, line := range strings.Split(literal, "\n") {
				check(file, start+i, line)
			}
		}
	}

	// Everything the binary ships: configuration, policy, prompts, core
	// skills, the shell's box and the units.
	err := fs.WalkDir(Files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		for i, line := range strings.Split(string(read(t, path)), "\n") {
			check(path, i+1, line)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, hit := range hits {
		t.Error(hit + "; Claw names no block or ability (AGENTS.md, rule 1): use Claw's own abilities as examples")
	}
}

// blockNames returns the folder names in blocks/ and the names the
// ability manifests there declare, longest first.
func blockNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("blocks")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		seen[entry.Name()] = true
		manifests, _ := filepath.Glob(filepath.Join("blocks", entry.Name(), "box", "*.yaml"))
		manifests = append(manifests, filepath.Join("blocks", entry.Name(), "ability.yaml"))
		for _, path := range manifests {
			data, err := os.ReadFile(path)
			if err != nil || filepath.Base(path) == "box.yaml" {
				continue
			}
			var manifest struct {
				Name string `yaml:"name"`
			}
			if err := yaml.Unmarshal(data, &manifest); err != nil {
				t.Errorf("%s: %v", path, err)
				continue
			}
			if manifest.Name != "" {
				seen[manifest.Name] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, regexp.QuoteMeta(name))
	}
	sort.Slice(names, func(i, j int) bool {
		return len(names[i]) > len(names[j]) || (len(names[i]) == len(names[j]) && names[i] < names[j])
	})
	return names
}

// The boundaries between packages, checked so they hold by themselves and
// not only because someone remembers them. Only what a package imports in
// its own code counts; tests may reach further.
//
//   - kernel and cmd/claw put everything together; nothing else may.
//   - The agent loop, the fast model's helpers, the context builder and the
//     built-ins see abilities only through package contract, never
//     through their implementation (package abilities).
//   - A built-in knows no other built-in: the kernel connects them.
//   - A module reaches the kernel only through its Host (package contract):
//     it imports the contract and the few small packages under it, nothing
//     else (an allowlist, so a new part of the kernel is out of bounds too).
//   - The outside world (Incus, the chat adapters) is reached only from the
//     parts that put things together, and from setup, which prepares the
//     host's Incus itself and so runs incus directly.
func TestPackageBoundaries(t *testing.T) {
	// The test always runs under the go command, so go list is there; a
	// failure is a broken package, which must not pass for a clean bill.
	out, err := exec.Command("go", "list", "-f", `{{.ImportPath}} {{join .Imports " "}}`, "./...").Output()
	if err != nil {
		var stderr []byte
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = exit.Stderr
		}
		t.Fatalf("go list failed, so the boundaries cannot be checked: %v\n%s", err, stderr)
	}
	imports := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		pkg := short(fields[0])
		for _, imported := range fields[1:] {
			if strings.HasPrefix(imported, "blockclaw") {
				imports[pkg] = append(imports[pkg], short(imported))
			}
		}
	}

	roots := map[string]bool{"kernel": true, "cmd/claw": true}
	isBuiltin := func(pkg string) bool {
		return strings.HasPrefix(pkg, "base/") && !strings.HasPrefix(pkg, "base/internal/")
	}
	rules := []struct {
		name string
		// forbidden reports whether pkg may not import imported.
		forbidden func(pkg, imported string) bool
	}{
		{"only cmd/claw imports the kernel", func(pkg, imported string) bool {
			return imported == "kernel" && pkg != "cmd/claw"
		}},
		{"abilities are reached through package contract", func(pkg, imported string) bool {
			return imported == "abilities" && !roots[pkg] && pkg != "setup"
		}},
		{"a built-in is wired in by the kernel only", func(pkg, imported string) bool {
			return isBuiltin(imported) && pkg != "kernel"
		}},
		{"Incus and chat adapters are reached only from where things are put together", func(pkg, imported string) bool {
			return (imported == "vm" || strings.HasPrefix(imported, "channels/")) && !roots[pkg] && pkg != "setup"
		}},
		{"the contract depends on nothing above it", func(pkg, imported string) bool {
			return pkg == "contract" && imported != "guard" && imported != "provider" && imported != "store"
		}},
		{"a module reaches the kernel only through its Host", func(pkg, imported string) bool {
			// What a module may use, and nothing else: the contract and
			// the small packages under it, and its own helpers. The system
			// ability, built from the kernel's own state, also sees
			// which secrets are loaded.
			allowed := map[string]bool{"contract": true, "guard": true, "provider": true, "store": true,
				"textutil": true, "paths": true, "settings": true}
			if pkg == "base/system" {
				allowed["secrets"] = true
			}
			return isBuiltin(pkg) && !allowed[imported] && !strings.HasPrefix(imported, "base/internal/")
		}},
		{"the loop and the fast model's helpers know no particular ability", func(pkg, imported string) bool {
			return (pkg == "loop" || pkg == "assist" || pkg == "ctx") && (isBuiltin(imported) || imported == "abilities" || imported == "setup")
		}},
	}
	for pkg, imported := range imports {
		for _, dependency := range imported {
			for _, rule := range rules {
				if rule.forbidden(pkg, dependency) {
					t.Errorf("%s imports %s: %s", pkg, dependency, rule.name)
				}
			}
		}
	}
}

// short drops the module's prefixes from a package path.
func short(path string) string {
	path = strings.TrimPrefix(path, "blockclaw/internal/")
	return strings.TrimPrefix(path, "blockclaw/")
}

// The kernel constructs the modules and never calls one: it names a module
// package only in its table (modules.go), and there only to take its
// Module. Everything else it does with a module goes through the optional
// interfaces of package contract. The system ability is the exception:
// it is part of the kernel, built from the kernel's own state.
func TestTheKernelOnlyConstructsModules(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("internal", "kernel", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no kernel files: %v", err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		modules := map[string]bool{} // local names of imported module packages
		for _, spec := range parsed.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			pkg := short(path)
			if !strings.HasPrefix(pkg, "base/") || pkg == "base/system" {
				continue
			}
			if filepath.Base(file) != "modules.go" {
				t.Errorf("%s imports the module %s; only the module table in modules.go may", file, pkg)
			}
			name := filepath.Base(pkg)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			modules[name] = true
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && modules[pkg.Name] && selector.Sel.Name != "Module" {
				t.Errorf("%s uses %s.%s; the kernel may only take a module's Module", file, pkg.Name, selector.Sel.Name)
			}
			return true
		})
	}
}

// The core assumes no module: what a task's context, the quick pass and
// the loop write for the model names a built-in module only where the
// module itself supplies the text (such as memory's own heading over what
// it recalls). A module's tool may still stand as an example of
// Claw's own abilities (rule 1): "reminders.add", "(reminders)".
func TestTheCoreNamesNoModuleInWhatItWritesForTheModel(t *testing.T) {
	modules, err := filepath.Glob(filepath.Join("internal", "base", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, dir := range modules {
		if name := filepath.Base(dir); name != "internal" && name != "system" {
			names = append(names, name)
		}
	}
	named := regexp.MustCompile(`(?i)\b(` + strings.Join(names, "|") + `)\b`)
	example := func(text string, at []int) bool {
		before, after := strings.ToLower(text[:at[0]]), text[at[1]:]
		return regexp.MustCompile(`^\.[a-z_]`).MatchString(after) || strings.HasSuffix(before, "(")
	}
	for _, pkg := range []string{"ctx", "assist", "loop", "kernel"} {
		files, err := filepath.Glob(filepath.Join("internal", pkg, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			fileSet := token.NewFileSet()
			parsed, err := parser.ParseFile(fileSet, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				if _, isImport := node.(*ast.ImportSpec); isImport {
					return false
				}
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					return true
				}
				for _, at := range named.FindAllStringIndex(text, -1) {
					if !example(text, at) {
						t.Errorf("%s: %q names a module; let the module supply its own words", fileSet.Position(literal.Pos()), text)
					}
				}
				return true
			})
		}
	}
}

// The base prompts name no built-in module's tools: each module supplies
// its own guidance through the contract (contract.Guide), which is there
// only while the module is on. A prompt naming memory.save would send the
// model after a tool that a switched-off module no longer has.
func TestTheBasePromptsNameNoModulesTools(t *testing.T) {
	modules, err := filepath.Glob(filepath.Join("internal", "base", "*"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, dir := range modules {
		if name := filepath.Base(dir); name != "internal" {
			names = append(names, name)
		}
	}
	tool := regexp.MustCompile(`\b(` + strings.Join(names, "|") + `)\.[a-z_*]`)
	for _, prompt := range []string{"system.md", "quick.md"} {
		data, err := os.ReadFile(filepath.Join("etc", "prompts", prompt))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, at := range tool.FindAllStringIndex(line, -1) {
				t.Errorf("etc/prompts/%s:%d names %s…: let the module say it in its guide", prompt, i+1, line[at[0]:at[1]])
			}
		}
	}
}

// The reply logic is the chat layer's: which message a reply answers, the
// offers kept under messages, when one closes and how a reply is worded.
// The kernel's packages see only the context lines and the message a
// reply answers, as the chat layer hands them over.
func TestTheKernelHoldsNoReplyLogic(t *testing.T) {
	offers := map[string]bool{"Offer": true, "OfferAt": true, "OpenOffers": true, "PutOffer": true,
		"CloseOffer": true, "TakeReverse": true, "UndoReply": true, "TaskReply": true}
	for _, pkg := range []string{"kernel", "loop", "guard", "assist"} {
		files, err := filepath.Glob(filepath.Join("internal", pkg, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files in %s: %v", pkg, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			fileSet := token.NewFileSet()
			parsed, err := parser.ParseFile(fileSet, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok && offers[selector.Sel.Name] {
					t.Errorf("%s uses %s; offers and replies are the chat layer's", fileSet.Position(selector.Pos()), selector.Sel.Name)
				}
				return true
			})
		}
	}
}

// A channel's own ways are its adapter's: which gesture means what (a
// thumbs-up is a yes) and how a command is written ("/name@bot"). The
// kernel, the loop and the chat layer neither name a gesture nor read or
// write text for a command: the adapter hands over the command's name,
// and writes a name for the owner (chat.CommandWriter).
func TestTheCoreKnowsNoChannelsGesturesOrCommandSyntax(t *testing.T) {
	gesture := regexp.MustCompile(`👍|👎|react\b`)
	command := regexp.MustCompile("(^|[\\s`(])/(%s|[a-z_]+)([\\s`:.,)]|$)")
	for _, pkg := range []string{"kernel", "loop", "chat"} {
		files, err := filepath.Glob(filepath.Join("internal", pkg, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files in %s: %v", pkg, err)
		}
		for _, file := range files {
			// The fake channel is an adapter of the tests'.
			if strings.HasSuffix(file, "_test.go") || file == filepath.Join("internal", "chat", "fake.go") {
				continue
			}
			fileSet := token.NewFileSet()
			parsed, err := parser.ParseFile(fileSet, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.BasicLit:
					if node.Kind == token.STRING && gesture.MatchString(node.Value) {
						t.Errorf("%s: %s names a channel's gesture; the channel adds its own", fileSet.Position(node.Pos()), node.Value)
					}
					if text, err := strconv.Unquote(node.Value); err == nil && node.Kind == token.STRING && command.MatchString(text) {
						t.Errorf("%s: %s writes a command in a channel's syntax; the adapter writes it (chat.CommandWriter)", fileSet.Position(node.Pos()), node.Value)
					}
				case *ast.Ident:
					if node.Name == "ParseCommand" {
						t.Errorf("%s: commands are recognised by the adapter, which hands over their name", fileSet.Position(node.Pos()))
					}
				}
				return true
			})
		}
	}
}

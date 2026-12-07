---
name: doc-guide
description: Questions about the doc block - the PDF, conversion and OCR tools, installing it, its limits (no internet, OCR languages), why it fails, updating or removing it; and how to create or edit Word, Excel and PowerPoint files with its docbuilder tool
---

# Doc: the block's guide

Use this when the owner asks about the document tools themselves: what they can do, how to install them, which languages text recognition reads, why a tool fails, or how to update or remove them. Answer from this guide, not from memory. Use it also before you make or change a Word, Excel or PowerPoint file: section "Word, Excel and PowerPoint files".

## Contents

- What it is
- What it adds
- How the tools are called
- Word, Excel and PowerPoint files
- Where it runs
- Setting it up
- What it changes in Claw
- Safety and limits
- When it fails
- Updating
- Removing it
- How to answer

## What it is

The `doc` block inspects, edits, fills, merges and converts documents with command-line programs:

- `pdfcraft-cli` 0.22.0, the PDF work (pinned by version and SHA-256 in `blocks/doc/box/recipe.sh`);
- pandoc, to convert between formats (Word, OpenDocument, HTML, markdown and more);
- poppler's `pdftotext`, `pdftoppm` and `pdfinfo`;
- qpdf;
- ocrmypdf, text recognition with Tesseract, for English; another language is a step the owner adds (Updating);
- ONLYOFFICE Document Builder 8.2.0, `docbuilder`, which creates, edits and converts Word, Excel and PowerPoint files from a short script (pinned by version and SHA-256 too). It stays at 8.2.0 because later releases stamp "Unregistered Version" on every document unless a commercial licence is bought.

pandoc, poppler, qpdf, ocrmypdf and Tesseract are Debian's packages, as they are on the day of the build.

## What it adds

One ability, `doc`, with eight tools, one per program:

| Tool | Program | Class |
|---|---|---|
| `pdfcraft_cli` | `pdfcraft-cli` | local |
| `pandoc` | `pandoc` | local |
| `pdftotext` | `pdftotext` | local |
| `pdftoppm` | `pdftoppm` | local |
| `pdfinfo` | `pdfinfo` | read |
| `qpdf` | `qpdf` | local |
| `ocrmypdf` | `ocrmypdf` | local |
| `docbuilder` | ONLYOFFICE Document Builder | local |

Each tool's description holds the program's own `--help` text, so the `doc` box's catalog says what it does; for `docbuilder` it is the text of the block's small wrapper around Document Builder. Claw's own `library-add` skill finds these tools when it converts a document to markdown.

## How the tools are called

It is not an MCP server: each tool runs its program once, with no shell.

- `args`: the command-line arguments, one per element. No quoting, no pipes, no `>`.
- `stdin`: text fed to the program's standard input.
- `cwd`: the working folder, inside the workspace. By default it is the task's work folder in the box, `/home/claw/.claw/state/doc/tasks/<task id>/`, which keeps its files from one call to the next.

The programs read the workspace, except other boxes' state, and write only in the box's own folders: a relative output path such as `-o out.pdf` lands in the work folder, and `/home/claw/.claw/share/doc/` is for a file another box should read. `files` with action `send` attaches a result from where it is. To keep it with the task, write it into `/home/claw/.claw/share/doc/` (or copy it there with `shell` in box `doc`), then copy it from there into the task's `out/` with `shell` in the `home` box, which cannot see the doc box's state. The work folder is deleted 14 days after its last change. A program that exits with an error returns its output and its exit status. A call may take up to 5 minutes.

## Word, Excel and PowerPoint files

To make or change a `.docx`, `.xlsx` or `.pptx` (also `.odt`, `.ods`, `.odp`, `.rtf`, `.txt`, `.pdf` on save), write a builder script and run it with the `docbuilder` tool. A script is a short JavaScript program: it creates or opens one file, changes it through the `Api` object, saves it and closes it. Pandoc is still the better tool for turning markdown into a plain document.

How to run it:

- Put the script in `stdin`, with no `args`. Or write it to a file in the task's work folder (`shell` in box `doc`) and give its name: `args: ["make-report.docbuilder"]`.
- A relative path in `builder.OpenFile` or `builder.SaveFile` is in the work folder; open a file from elsewhere in the workspace by its absolute path. Save only into the work folder or `/home/claw/.claw/share/doc/`; the rest is read-only.
- `--argument={"name":"value"}` in `args`, before the script, passes values the script reads as `Argument["name"]`.
- It prints nothing. Afterwards, check that the file exists (`shell` in box `doc`: `ls -l`), then send it with `files`.

A new Word file with a heading and a paragraph:

```js
builder.CreateFile("docx");
var doc = Api.GetDocument();
var heading = doc.GetElement(0);
heading.SetStyle(doc.GetStyle("Heading 1"));
heading.AddText("Quarterly report");
var paragraph = Api.CreateParagraph();
paragraph.AddText("Sales rose in every region.");
doc.Push(paragraph);
builder.SaveFile("docx", "report.docx");
builder.CloseFile();
```

An Excel file the owner sent (attachments are in `/home/claw/.claw/tasks/<task id>/in/`), changed and saved as a new one in the work folder; the original stays as it is:

```js
builder.OpenFile("/home/claw/.claw/tasks/42/in/prices.xlsx");
var sheet = Api.GetActiveSheet();
sheet.GetRange("B2").SetValue(12);
builder.SaveFile("xlsx", "prices-new.xlsx");
builder.CloseFile();
```

What goes wrong:

| What you see | Why | What to do |
|---|---|---|
| `exit status 0`, no output, and no file | A line of the script failed: a misspelt method, a file that does not open, a save to a read-only folder. Document Builder stops at that line silently | Check the method names (`/opt/claw/skills/owner/doc-guide/docbuilder.md`), the input path, and that the output goes to the work folder |
| `SyntaxError` and `exit status 1` | The script is not valid JavaScript | Fix the line |
| `error: cannot read run file` | The script file named in `args` does not exist | Give the path from the work folder, or put the script in `stdin` |
| "docbuilder: no script" | Neither a script file nor `stdin` | Put the script in `stdin` |

For more (tables, bold text, find and replace, formulas, several sheets, slides, conversion), read `/opt/claw/skills/owner/doc-guide/docbuilder.md` before you write the script.

## Where it runs

In the box `doc`, an Incus container:

| | |
|---|---|
| Image | `images:debian/13` |
| Internet | no: it sits on Claw's offline bridge |
| Resources | no limits of its own: Incus's defaults |
| First build | about three minutes |

It reads the workspace, `/home/claw/.claw`, except other boxes' state, and writes only `state/doc`, its work folder (settings and output, kept across rebuilds), and `share/doc`, for files it hands on.

## Setting it up

```sh
sudo claw install doc
```

That is all: no secrets, no account. The kernel builds the box by itself.

```sh
sudo claw status            # shows the box being built, then ready
sudo claw abilities list    # lists the doc ability
```

Then send a PDF in chat and ask for something done with it.

## What it changes in Claw

- **Skills.** Only this guide, in `/etc/claw/skills`.
- **Jobs.** None.
- Nothing else: no messages of its own, no secrets.

## Safety and limits

- **No internet.** The container reaches neither the internet nor the owner's LAN, and its DNS asks no one upstream. A program cannot fetch what a document links to, such as a remote image, and nothing can be sent out.
- **Changes stay in its own folders, and each is checked.** Its tools are `local` (`pdfinfo` only reads): they write files in `state/doc` or `share/doc`; the rest of the workspace is read-only to them. Like every action but a plain read, each call is checked against the owner's words before it runs. Results leave through chat.
- **No shell.** Arguments are passed as they are, so one argument cannot become another command.
- **OCR languages.** English (`eng`) only, as shipped. Another language is a step of the owner's on their host (Updating), never a change to the repository.
- **Isolation.** It cannot reach other instances, and sees only its own folder in `state`.

## When it fails

| Symptom | Likely cause | What to do |
|---|---|---|
| "the doc box is still being built" | First start or a rebuild | Wait; `/status` in chat shows it |
| The ability shows as degraded | The container keeps failing | Nothing at first: the supervisor retries by itself, with growing pauses. If it stays broken: `sudo claw abilities rebuild doc` |
| A result ending in `exit status N` | The program refused its arguments or the file | Read its message; the program's `--help` is in the tool's description |
| A call times out | Work longer than 5 minutes, often OCR of a long scan | Split the document, then work on the parts |
| OCR returns gibberish | A language the box does not have | Add the language as a step (Updating) |
| "instance no longer matches its box definition" | The instance was changed outside Claw (its type or network); an edit of `box.yaml` is rebuilt by itself | `sudo claw abilities rebuild doc` |

Where to look:

```sh
sudo claw abilities info doc
journalctl -u claw
```

## Updating

**pdfcraft-cli** is pinned in the block: a new release changes `PDFCRAFT_VERSION` and `PDFCRAFT_SHA256` in `blocks/doc/box/recipe.sh`, for everyone who installs it. Then:

```sh
sudo claw install doc
```

The changed recipe changes the box's fingerprint, so Claw builds the container again by itself within seconds, its state kept. `sudo claw abilities list` shows it building.

What the owner adds for themselves stays on their host, never in the repository.

**Another program as a tool:** a cli manifest of its own (the claw-guide skill's `templates/cli-manifest.yaml`) and a file of steps that install the program, added to this box:

```sh
sudo claw abilities add mcp ./my-tools.yaml --box doc --steps ./my-tools-steps.sh
```

**An OCR language:** a step in the box's runtime folder, which every build runs after the recipe. For German (`deu`; Debian's package names are `tesseract-ocr-<code>`):

```sh
sudo -u claw install -d -m 700 /var/lib/claw/boxes/doc/recipe.d
printf 'apt-get update\napt-get install --yes --no-install-recommends tesseract-ocr-deu\n' \
  | sudo -u claw tee /var/lib/claw/boxes/doc/recipe.d/ocr-deu.sh >/dev/null
```

The step changes the box's fingerprint, so the kernel builds the container again by itself; `sudo claw status` shows it. Deleting the file takes the language away at the next build. `blocks/install doc` leaves the step alone.

A rebuild also takes the Debian packages as they are that day.

## Removing it

Only the owner removes it, on the host, as root; `claw abilities remove` refuses what a block installed.

```sh
sudo claw uninstall doc --dry-run    # what it would remove and keep
sudo claw uninstall doc              # everything blocks/install placed; its data stays
sudo claw uninstall doc --purge      # also its settings, output and shared files: /home/claw/.claw/state/doc and share/doc
```

Claw deletes its container by itself within seconds. Documents elsewhere in the workspace stay.

## How to answer

1. Pick the section that answers the question.
2. Answer briefly, in the owner's language. When something must be done on the host, give the exact commands from this guide, in order, and say what each line does.
3. Never run a host command yourself.
4. If this guide does not answer the question, or says something that is not so, tell the owner plainly and file it with `issues.report_issue` (kind `skill-gap`).

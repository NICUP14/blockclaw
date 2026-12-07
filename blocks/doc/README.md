# doc

Document work with command-line programs offered as tools: `pdfcraft-cli` (PDF work), pandoc (conversions), poppler's `pdftotext`, `pdftoppm` and `pdfinfo`, qpdf, ocrmypdf (text recognition, English), and ONLYOFFICE Document Builder, `docbuilder`, which creates and edits Word, Excel and PowerPoint files from a short script.

## What it installs

| Part | Where |
|---|---|
| The box `doc`, an offline container, and its ability `doc`, eight tools | `/etc/claw/boxes/doc`, from `box/` |
| The skill `doc-guide`, its help | `/etc/claw/skills/doc-guide` |

`pdfcraft-cli` and Document Builder are pinned by version and SHA-256 in `box/recipe.sh`; the rest are Debian's packages as they are on the day of the build. Document Builder stays at 8.2.0, the last release that does not stamp "Unregistered Version" on every document it saves. Its tool is `box/src/docbuilder`, a short wrapper that reads the script from standard input and answers `--help`. It adds about 280 MB to the container.

## Install

```sh
sudo claw install doc
sudo claw status        # "- doc: being built since …" until "- doc: ready"
```

The first build takes about three minutes.

## Set it up

Nothing to set up. Another OCR language, or another program as a tool, is a step you add on your host: the guide, `skills/doc-guide/SKILL.md`, section "Updating", has the commands.

## Update

Change `PDFCRAFT_VERSION` and `PDFCRAFT_SHA256`, or `DOCBUILDER_VERSION` and `DOCBUILDER_SHA256`, in `box/recipe.sh`, then `sudo claw install doc`. Before you move Document Builder past 8.2.0, make a document with the new version and check that it has no "Unregistered Version" watermark: from 8.3 on, releases without a commercial licence add one. Claw builds the container again by itself, its state kept.

## Remove

```sh
sudo claw uninstall doc --dry-run    # what it would remove and keep
sudo claw uninstall doc              # everything blocks/install placed; its data stays
sudo claw uninstall doc --purge      # also its settings, output and shared files: /home/claw/.claw/state/doc and share/doc
```

Claw deletes its container by itself within seconds. Documents elsewhere in the workspace stay.

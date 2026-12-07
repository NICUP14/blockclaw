---
name: library-add
description: Add a document the owner wants kept (contract, manual, standard, report) to the reference library, converting it to markdown first
---

# Adding a document to the library

Anything but markdown is converted first.

## Steps

1. **Look first** with the `library` tool's action `list`. If the document is already there, say so. When the owner sent a newer version, add it and say which older one is still there, by name; remove it only when they ask. When a document in the library holds the name yours needs, ask the owner whether to remove it.
2. **Find the document.** Files the owner sent are in the task's `in/` folder; others are where the tool that fetched them put them, in the workspace: often in that tool's box folder, `state/<box>/` (each box's catalog says where its abilities write).
3. **Convert it to markdown** with whatever converts that kind of file here. The converter writes into its own box's folder (a relative output name lands in the task's work folder there), which is fine. The catalog of a box for documents says which of its tools convert what, and the shell has the rest. If nothing can convert it, tell the owner what is missing instead of adding a poor copy.
   - PDF with a text layer: extract the text keeping the heading structure. Prefer a structured or markdown export; fall back to plain text extraction with layout kept.
   - Scanned PDF or image: run text recognition first, then convert.
   - Word, OpenDocument, HTML: convert to GitHub-flavoured markdown.
   - Text and markdown files need no conversion.
4. **Check the conversion** before adding it: open the first lines and a part from the middle. Headings should be real markdown headings (`#`, `##`). If the document's chapters came out as plain lines, fix the headings (a short script over the file is fine) rather than adding one enormous section.
5. **Add it:** the `library` tool, action `add`, arguments `{"path": "<the original>", "markdown": "<the converted file>"}`.
6. **Confirm** with action `outline` that the sections look like the document's structure, and tell the owner the document's name in the library and how many sections it has.

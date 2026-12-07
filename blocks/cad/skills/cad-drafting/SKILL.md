---
name: cad-drafting
description: Produce or change a technical drawing with the cad ability, checking a rendered preview before exporting the drawing file and a PDF
---

# CAD drafting

Use this whenever the owner asks for a drawing, a change to one, or an export.

## Steps

1. **Understand the drawing.** Note the units, the scale, the sheet size and what must be on it. If the owner sent a sketch or a file, it is in the task's `in/` folder: look at it first. Missing dimensions that you cannot derive are worth one `needs_you` question with a proposed default; do not ask about anything you can reasonably assume, and say what you assumed in the result.
2. **Find the tools.** The `cad` box's catalog (tool `cad`, action `catalog`) lists what the cad ability offers. Use its own tools for drawing, layers, dimensions and export; do not write DXF by hand.
3. **Draw in small steps.** Set up layers and units, then geometry, then dimensions and text. After each group of changes, save.
4. **Preview and inspect.** Render a preview image with the ability and look at it. Check, in this order: is everything inside the sheet; are the proportions right; do dimensions read correctly and not overlap; is text legible at the plotted scale; is anything missing from what was asked.
5. **Adjust and preview again.** Fix what you saw and render another preview. Do at least one such round even when the first preview looks right: the second look catches what the first missed.
6. **Export.** Save the drawing file and a PDF of the sheet in the cad box's own folder, `/home/claw/.claw/state/cad/tasks/<task id>/`, with names that say what they are: the cad box writes only its state and `/home/claw/.claw/share/cad`. A file the owner sent is read where it is; save changes to a copy there too.
7. **Reply** with what you drew, the assumptions you made, and both files attached (`files` with action `send` takes them from where they are). To keep them with the task or hand them to another box, first copy them into `share/cad` with `shell` in the `cad` box; then, to keep them, copy them from `/home/claw/.claw/share/cad/` into the task's `out/` with `shell` in the `home` box, which cannot see the cad box's state. The work folder is deleted 14 days after its last change.

## What goes wrong

- A drawing that is geometrically right can still be unreadable on paper. Judge the preview as the sheet the owner will hold.
- Long exports can exceed the default tool timeout. If an export returns a job id, poll its status rather than calling export again.
- If the application stops answering, do not retry in a loop: the supervisor restarts it. Wait a moment, check that your last save is there, and continue from it.

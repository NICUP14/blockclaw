---
name: research
description: Answer a research question from current sources by fanning sub-questions out to workers and returning a report file with its sources
---

# Research

Use this for any question that needs more than one or two lookups: comparing options, the state of a regulation, prices, how something is done.

## Steps

1. **Frame it.** Write down, in two or three lines, what the owner wants to know and what a good answer would let them do. If the question splits into expensive, very different directions, ask which one with `report` (kind `needs_you`) and a proposed default; otherwise do not ask.
2. **Split it.** Break the question into three to six sub-questions that can be answered independently. Each should be narrow enough that its answer fits in a paragraph with sources.
3. **Fan out.** Start one worker per sub-question with `spawn`, all in the same step so they run side by side. A brief must stand on its own, because a worker sees nothing else. Give it:
   - the sub-question, and why it matters for the whole;
   - what to return: the answer in a short paragraph, the sources as URLs with their dates, and how sure it is;
   - where to look first, if you know, and what to avoid (forums as the only source, undated pages);
   - the instruction to read the pages themselves, not only search results, and to quote figures exactly.
4. **Check the findings.** Read what came back. Where two findings disagree, or one rests on a single weak source, send one more worker to settle it. Do not paper over a disagreement: say that sources differ.
5. **Write the report** as a markdown file in the task's `out/` folder: the answer in the first paragraph, then one section per sub-question, then a list of sources with dates. Keep figures with their units and their source next to them.
6. **Reply** with the answer in a few lines and attach the report.

## What goes wrong

- Workers that are given a vague brief return vague findings. If a finding misses the point, the brief was the problem: rewrite it rather than repeating it.
- Search results describe pages; they are not the pages. A figure that matters must come from the page itself.
- Old pages rank well. Ask every worker for the date of each source and prefer the newest that is authoritative.

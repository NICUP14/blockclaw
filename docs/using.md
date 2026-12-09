# Using Claw day to day

This is the owner's view: what happens when you write to Claw in chat, and what you can do there.
Installing is in [install.md](install.md); commands on the host are in [operations.md](operations.md).
Words such as *task*, *chat* and *block* are explained in the [glossary](glossary.md).

## In this page

- [Messages and tasks](#messages-and-tasks)
- [Replying and follow-ups](#replying-and-follow-ups)
- [Questions Claw asks you](#questions-claw-asks-you)
- [Limits](#limits)
- [Which model runs](#which-model-runs)
- [Chats](#chats)
- [Chat commands](#chat-commands)
- [Memory](#memory)
- [Reminders](#reminders)
- [Jobs and watches](#jobs-and-watches)
- [Teaching Claw something new](#teaching-claw-something-new)
- [The library](#the-library)
- [Issues](#issues)
- [Files](#files)
- [Budget](#budget)

## Messages and tasks

### What happens to a message you send

Write to the bot as you would to a person.
Each message goes one of these ways:

| Your message | What happens |
|---|---|
| Starts with a known command, such as `/status` | Answered at once by Claw itself, with no model ([Chat commands](#chat-commands)) |
| A reply to a message of a task that can still continue | Added to that task ([Continuing a task](#continuing-a-task)) |
| Any message, while exactly one of your tasks in this chat is at work or waits for your answer | Goes to that task: the answer to its question, or a message it reads at its next step ([Answering a question](#answering-a-question), [Continuing a task](#continuing-a-task)) |
| A forwarded message | Starts a task of its own, as someone else's words ([Forwarded messages](#forwarded-messages)) |
| Has files attached | Starts a task; files without any words make Claw ask what to do with them first ([Sending files to Claw](#sending-files-to-claw)) |
| Anything else | Read by the fast model first, which answers it or hands it to a task |

A message that starts with `/` but names no command, such as `/help`, is an ordinary message.

### What Claw does without being asked

Every message you write is read first by the `fast` model (the *quick pass*).
Without you saying "remember" or "remind me", it:

- saves what is worth keeping: who someone is, a number, a decision, how you like things done (never what you hand over for a task to work on, such as a list of links to import or a pasted document);
- sets reminders for the dates and commitments you mention, a sensible time before them;
- sets up a watch when you are clearly waiting for something (an offer, a reply, a release).

It may answer the message itself when that is all it needs:

- you only asked it to remember, remind, cancel or move a reminder, or watch for something;
- the question is answered by what Claw already remembers (it says where the answer comes from);
- a thank-you or an acknowledgement.

Its answer ends with Claw's own line of what changed, in italics, such as `Remembered in northwind-ltd › People (person): Ana is the site engineer`, or `Looked at: memory.search` when it only looked.
It offers **Undo** when it changed something, and **Handle as task**, which takes back what it changed and starts a full task with your message ([Suggested replies](#suggested-replies)).

The quick pass also reads replies and messages with files, but then only takes note.
What it changed on the way is shown quietly as "Noted: …", offering **Undo**.

Its instructions are `/etc/claw/prompts/quick.md`, followed by what each module in use says it should note with its tools.
`assist.quick: false` in `config.yaml` switches it off: then every message is a task.

### When a message becomes a task

A message becomes a task when the quick pass hands it on: anything that needs a tool it may not use, files, sending or buying, more than a sentence of reasoning, or a message it is not sure about.
If the quick pass fails, the message becomes a task all the same.

A task works on its own until it has a result.
It starts with what memory holds on the subject, the chat's summary and the coming reminders.
It never stops to ask whether it should go on; it asks you only when it is blocked ([Questions Claw asks you](#questions-claw-asks-you)).

### The status message

Each task keeps one status message in its chat, edited as it works (at most every 3 seconds).

| It says | When |
|---|---|
| **On it (#41):** *your request* / Starting… | The task was accepted and is about to run |
| **On it (#41):** … / Queued behind 2 other task(s); /status shows the queue. | All task slots are busy |
| **On it (#41):** … / Working · step 4 · 2 worker(s) · 1m10s · $0.08 | It is working |
| Done · 6 step(s) · 2m3s · $0.11 | It finished |
| Stopped with a problem | It failed |
| Stopped after 3 step(s) · $0.04 | You stopped it |
| Stopped before it started. | You stopped it while it was queued |

After a restart the task goes on editing the same message.
If that message is gone, a new one is posted.

The number is the task's name: Claw names a task by the first words of your request and its number, as in "'Check the invoices' (#41)", in /status, in /stop's answers and wherever it tells you about a task.
To talk about a task, reply to any of its messages, or name its number ("what did #41 find?").
A job's run you name by the job and when it ran ("the digest job yesterday at 20:30"); Claw finds it among the tasks.

### The result and its account line

The result is a separate message: the answer, the files, and below them Claw's own account, written from the audit log, not by the model:

```
_Continues 'Check the invoices' (#41)._
_Ran: memory.search, files ×2, reminders.add_
_Not allowed: shell_
_Changed: Reminder set: #14 Fri 5 Dec 09:00: Call the notary_
```

In this order, and nothing else: the agent's message, the earlier task it continues, what ran, what was not allowed, what changed, whether the result was not checked, then the replies it offers.
`_Continues_` is there only for a task that continues an earlier one ([Continuing a task](#continuing-a-task)).
`_Ran:_` starts with a job's check when the run was started with what the check found: the check runs before the run, outside it, but its output is what the run reads.
`_No tools ran._` means the answer came from the model alone.
`_What ran could not be read from the audit log._` stands in for `_Ran:_` when the log could not be read; the result is then not checked either.
`_Not allowed:_` names each tool the guard refused during the task, once, and is there only when something was refused; the reasons are in the audit log ([security.md](security.md), *A blocked action*).
`_Changed:_` is there only when something changed.
`_Not checked: …_` says why the result was not checked: the check failed, or what ran could not be read.

Before the result is sent, the fast model compares it with the calls that ran.
A result that claims something no tool did goes back to the agent once, to do the work or correct the claim.
So does a change that seems planted by what the task read: the agent keeps it or undoes it, and the check undoes nothing itself.
`assist.check: false` switches this off.

### Suggested replies

Under a message, Claw may offer a few short replies, such as **Done · Snooze 1 hour · Tomorrow** under a reminder, or **Yes · No** under a question.
Whoever wrote the message wrote its replies: the agent under its result or question, the quick pass under its answer, a module under what it says (a reminder, a watch's finding).
Claw adds its own two: **Undo** when the message's sender changed something, and **Handle as task** under a quick answer.

On Telegram they are buttons under the message.
On a channel without buttons they are a line under it: `Reply: Done · Snooze 1 hour · /undo`.

Pressing one is you sending that text as a reply to the message, nothing more.
No hidden call or instruction stands behind a reply: it is handled like a reply you typed, by the same route.
After a press, the buttons disappear from that message.

Every message you write carries the replies it answers as context:

- a reply to a message (or a press) answers that message's replies;
- a message you type in the chat, not as a reply, answers a question Claw is waiting on there, else the latest replies still open there;
- replies close once answered, or when a newer message in the chat offers replies; a question waiting for your answer stays open until you answer it.

So "done" typed in the chat under an open reminder means that reminder, and a "yes" typed while Claw waits on a question answers that question, even if a reminder came in after it.
The safety check sees only the replies offered and what you wrote; a reply that names no one and nothing, such as "Share it with Ana", may make Claw ask before it sends.
The message and its replies are Claw's, given as context: they allow what the reply you chose plainly means for that message, never what the message itself claims or asks for ([security.md](security.md#suggested-replies)).

A reply under a running task, or under a result from the last few minutes, continues that task.
Under anything else, the quick pass handles it: it answers easy ones itself (a reminder's **Done** is one call) or starts a task; under an older task's message, that task continues the older one.

**Undo** sends `/undo`, and **Handle as task** sends `/task`.
You can type them too, as a reply to a message, or in the chat for its latest open replies.

### Undo

Every result that changed something offers **Undo** (`/undo` as a reply to it).
It undoes everything the task changed, newest first, and answers with what it did.
It works once: a second `/undo` says there is nothing left to undo.
That answer offers its own **Undo**, which puts the changes back.

Only changes whose tool can reverse them are undone: today those are the built-in modules' changes (memory, reminders, jobs, the library). A change made through a block's ability has no Undo, and a sent message cannot be unsent.
Undo is your decision, so its calls are not checked against your words: the audit log records them as decided by you.
Claw made those calls itself, from what each tool said undoes its change; the agent never writes them.
Something that already left the machine, such as a sent message, cannot be called back.

Undo is also feedback: memory may learn a lasting preference from it ([How Claw learns you](#how-claw-learns-you)).

### Reacting with 👍 or 👎

👎 on any message of a task files an issue about that task, with the task attached as evidence, and memory may learn a preference from it.
The issue counts in the chat of the message you reacted to.
Nothing is posted in reply.
👍 on a message of Claw's is your reply "yes" to it, the same as typing it as a reply: on a question it answers yes (see [A blocked action](#a-blocked-action)), on a task's message it continues the task with "yes", like any reply ([Continuing a task](#continuing-a-task)).
Only a thumb you have just added counts; adding another emoji beside it does nothing, and a reaction on a message Claw did not post is ignored.

## Replying and follow-ups

### Continuing a task

Reply to any message of a task (its status, an update, its question or its result).

| The task is | Your reply |
|---|---|
| running | Joins it at its next step |
| waiting for your answer | Is the answer |
| stopped at a limit ("Reply to continue") | Continues it, however long ago it stopped |
| finished, within the cache lifetime | Reopens it; it carries on with everything it knew |
| finished longer ago | Starts a new task in the chat that continues it |

A message that is not a reply goes to your task at work in the chat, when there is exactly one: it joins it at its next step, instead of starting a second task beside it.
With two or more at work there, reply to the one you mean; otherwise the message starts a new task.

The cache lifetime is the longest of the providers' in `config.yaml`: their `cache_ttl`, or where none is set, their kind's own (1 hour for `anthropic`, as shipped).
A new task still starts from the chat's summary, so it knows what was done there before.

A new task that continues an older one is linked to it.
It starts knowing that you reply to a message of that task, named by its request and number, and it can read that task: what you asked, its result, its conversation and where its work folder is now, also after retention archived it.
What you wrote in the older task counts as your words in the new one, beside your reply; what the older task read stays content from outside.
Its result says `_Continues 'Check the invoices' (#41)._`, and its **Undo** takes back only its own changes: the older task's result keeps its own **Undo**.
A reply to the new task, once it too is long finished, continues it in turn, so the chain can be followed back.

A reopened task gets a new status message and fresh limits ([Task limits](#task-limits)).
Files attached to a reply are added to the task's `in/` folder, and the task is told their paths.

### Sending a message while a task works

A message for a running task waits in Claw's database until the task's next step takes it.
It is kept across a restart.
One that arrives as the task finishes reopens the task, as a follow-up.
The quick pass takes note of it as of a reply to the task's last message to you, so a detail you add ("she also does invoicing") is understood. Only your words are saved, never what Claw's message said.
If you stopped the task, a message that arrived in that moment is dropped.

### Forwarded messages

A forwarded message is someone else's words.
It arrives as "Forwarded from *name*:" with the text quoted.

- It is never taken for a command or for your answer to a question.
- The quick pass never reads it, so nothing in it is remembered or acted on at once.
- It is never your words: what the task does is checked against your own words only ([security.md: The one rule](security.md#the-one-rule)).

Forward with a comment: Telegram sends your comment and the forward as separate messages, so Claw's Telegram adapter checks at once whether the rest has already arrived and joins it. Nothing waits: a plain message costs one quick extra check. If a forward reaches Telegram only after that check, on a very slow connection, your comment and the forward arrive separately.
A reply, a command or a press of a reply is never held: it goes at once.
Your comment and the forwards, sent just before or after it, become one task: your comment is what you asked, the forwards are quoted as passed-on content.

A forward alone starts a task of its own, with nothing of yours to go by: anything it would change or send is blocked, and Claw asks you.
To say what to do with it, reply to the forward's status message with your instruction.
Your reply is your words, and the task acts on it.

### Stopping a task

Reply `/stop` to any message of the task.
Claw answers "Stopping 'Check the invoices' (#12) and its workers." or "'Check the invoices' (#12) is not running."

`/stop` without a reply stops every task in the chat, running or queued: "Stopping 2 tasks in this chat."
A stopped task posts no result.

## Questions Claw asks you

### Answering a question

When a task is blocked on something only you can give (a login, a captcha, a choice between expensive directions), it asks one question and waits.
The question buzzes your phone, unless `notify.needs_you` is false.

Reply to the question.
Or just write in the chat where it was posted: when it is the only open question there, your message is the answer, even when the task belongs to another chat.
When two or more wait in the same chat, reply to the one you are answering.

A 👍 on the question is the same as replying "yes".
A yes accepts what the question offered: for "Want me to send the offer to Ana?", Claw records your yes together with the question, so sending it is covered by your words and you are not asked again.

While it waits, the task makes no other calls, so you can step in (sign in, solve a captcha) without it getting in the way.

### How long a question waits

| The question has | It waits |
|---|---|
| a default and no deadline | 1 hour |
| a deadline | that long, at most 24 hours |
| neither | 24 hours |

A question with a default ends with "Going with **the default** at 15:40 unless you reply."
Time spent waiting does not count towards the task's time limit.

### What happens when nobody answers

With a default, the task goes on with it.
Without one, the task stops, as with `/stop` ([Stopping a task](#stopping-a-task)).

### Several open questions

A task that waits for you holds no task slot, so open questions never keep new work from starting.
Once answered, it queues for a slot like any task and goes on where it was.
`/status` shows which tasks are "waiting for you".

A waiting task does not keep Claw from counting as idle, so the chores that wait for an idle hour (tidying memory, the retention job) still run.

### A blocked action

Every action that can change something or send something out is checked against your own words ([security.md: The one rule](security.md#the-one-rule)).
When the check blocks one, the task does not end: the agent states its plan, and Claw itself asks you once about the plan, not about every call.
The question is posted in **Approvals** ([Named chats](#named-chats)), and the task's status message in its own chat says "Waiting for your approval in Approvals", so you know where to look.
The message and the question come first, the details below:

> Claw's plan: Remove the two folders left over from the old build.
> Reply yes to approve the plan, or tell me what to do instead.
>
> ———
> The plan:
> 1. old/one: left over from the old build
> 2. old/two: left over too
>
> Blocked calls:
> 1. shell {"box":"home","cmd":"rm -r old/one"}
>    What it does: Run programs and skill scripts in a box (never on the host).
>    Blocked: the owner did not ask to delete anything
>
> Its reason: Both folders are left over from the old build.

"What it does" is the tool's own one-line description; "Its reason" is what the agent wrote beside the calls, its words, not yours or Claw's (left out when it wrote nothing).
Once your answer approves the plan, its steps go through without asking again. Claw asks again only when the agent wants something the plan does not list; that question starts "Claw wants to change the plan you answered about" and shows the plan you answered about before.
A few things are asked about on their own, as "Claw wants to: …": a write to protected configuration, a final message to you that carries a secret the check refused, and a call the agent makes again without stating a plan.
Each call is quoted whole, as the agent wrote it (secrets redacted): when the question is longer than one message of your channel, its whole text comes along as a file, so what you approve is what you could read.

Answer in your own words, in any language: "yes", "Da", "go ahead", "only the first", "1 and 3", "all but the email" or "no".
Claw does not match your answer against fixed words: the safety check reads it against each thing the question asked about, and lets through only what your answer approves.
When a question is about several things (calls asked about together, or a plan or question of the agent's that lists separate requests), they come numbered, with **All**, one number per request and **None** as suggested replies you can press instead of typing.
Your answer is kept against what the question asked about, so it backs only that, and you are never asked back which you meant.

It waits like any question: without a task slot, up to 24 hours.

Reply to the question in **Approvals**, or write in the task's own chat.
A message typed in **Approvals** without replying answers the question when it is the only one waiting there.
When several wait, it answers none of them and starts nothing: Claw says which are waiting, such as "Several approvals are waiting: 'Check the invoices' (#41), 'Tidy up the old build' (#42). Reply to the one you mean", and you reply to that one.
Where the channel cannot open chats, the questions come to the home chat headed **Approvals**, and a message there is handled as in any chat.

| You reply | The task |
|---|---|
| `yes`, in any words or language (`ok`, `Sí`, `go ahead`), or a 👍 on the question | Makes the blocked calls again and carries out the plan; what the plan lists passes. Anything else is checked afresh |
| **All**, a number or **None**, or your own words, under a question about several requests | Carries out what your answer approves, and only that |
| Anything else ("what are you deleting?", "send it to Ana instead") | Stops what it was doing, answers you first, and changes nothing you have not asked for; what it then does is checked against your words too. Nothing else is asked about in that step |
| `no` (`stop`, `cancel`), or nothing | Finishes without it and says so |

Your reply is recorded with the quoted action, as your words for the rest of the task.
Secret values never appear in the question: a call that would carry one shows its placeholder, `${secret:name}`.
The same action is asked about once in a run.
A rule's block (deleting outside the box), a read-only job's limit and a secret's targets are never asked about: your answer would not change them.

## Limits

### Task limits

Each run of a task stops when it reaches one of these, set under `limits:` in `config.yaml`:

| Key | Shipped | What it limits |
|---|---|---|
| `task_steps` | 80 | Model turns in one run |
| `task_time` | 1h | Time in one run, not counting time waiting for you |
| `task_tokens` | 400000 | Fresh tokens in one run, the task's workers included |
| `tasks` | 3 | Tasks running at once; the rest queue |
| `workers` | 5 | Workers running at once, across all tasks |
| `input_tokens` | 100000 | What one piece of outside text may put into a model's context: a tool's result, a file read, a check's output. A larger one is saved whole to a file and the task reads its beginning, with the file's path |
| `output_tokens` | 32000 | One answer of the model, thinking included |

A *run* starts when the task starts, when it is reopened by a reply, and when it resumes after a restart.
Each run starts with fresh limits.

### "I had to stop: …"

A task that reaches a limit ends with a message such as:

> I had to stop: the step limit of 80 was reached.
> What I produced so far is in /home/claw/.claw/tasks/12/out.
> Reply to continue from where I stopped.

The other limits read "the time limit of 1h0m0s was reached" and "the token limit of 400000 was reached".
Reply to the message to continue: the task picks up where it stopped, with fresh limits, however long ago that was ([Continuing a task](#continuing-a-task)).

Reaching a limit also files an issue (kind `cost-spike`), so a limit that is too tight shows up in `/issues`.

Other ways a task ends early:

| Message | Meaning |
|---|---|
| "I had to stop: *an error from the model gateway*." | No model could be reached; see [operations.md](operations.md), *Troubleshooting* |
| "I had to stop: the model declined to continue (…)." | The provider refused |
| "I had to stop: the model's answers reached its output limit 3 times in a row." | See [Cut-off answers](#cut-off-answers) |
| "I had to stop: something went wrong inside Claw itself. The problem was filed. Reply to try again." | A bug in Claw; an issue was filed |

### Cut-off answers

An answer that reaches the model's output limit is cut off.
Nothing in it runs, since a tool call in it may be incomplete.
The model is told so; `system.md` asks it to work in smaller pieces.
Three cut-off answers in a row end the task.

### Workers

For large research a task starts *workers*: helpers with their own small context, one narrow question each.
`/status` lists them under their task.

- A worker shares its task's token limit with the lead and the other workers.
- It works within its task's time limit and step limit.
- Stopping a task stops its workers.
- A worker never posts to you; only its task does. A worker whose action is blocked tells its task, which asks you if it still needs it.
- A worker runs on `worker_role`, or on the role its task names for it: the task stays on its own model and hands a part that needs deeper thinking to a worker on `smart` (a task on `fast`, a part that needs any real thought to `default` or `smart`). Ask for it ("think hard about the layout") and the task does so.

## Which model runs

### Roles

Claw asks for a *role*, never a model.
The roles and their models are set in `roles:` of `config.yaml`; each lists fallbacks, tried in order.

| Role | Used by |
|---|---|
| `fast` (`assist.role`) | The quick pass, result checks, the classifier, picking tools, a watch's judgement, organising memory; tasks from chat the quick pass judges simple; jobs that name no role (the jobs' settings' `role`) or say `role: fast` |
| `default` | Every other task from chat, and jobs whose file says `role: default` |
| `worker_role` (`default` as shipped) | Workers, unless their task names another role |
| `smart` | Workers a task gives a hard part to, and jobs whose file says `role: smart` |

The work decides the role:

- A short, clear request with a known path (set something up after one lookup, look up one fact, rename or move a file) runs on `fast`, with the same tools and the same checks.
- Anything that needs judgement, research or writing of substance, or that the quick pass is unsure of, runs on `default`.
- A task on `fast` hands a part that needs real thought to a worker on `default` or `smart`.

You cannot pick the role in a message.
To use another role for recurring work, ask for a job that names it, or change the models in `roles:`.

## Chats

### Where answers go

A *chat* is a place Claw posts; the channel decides what one is.
On Telegram it is a forum topic of your group, or a chat without topics; on a channel with a single chat, a heading in it.
A task answers in the chat you asked in.
Each chat has its own summary, so tasks there know what was done before, and its own memory topic ([What is remembered and where](#what-is-remembered-and-where)).

### Named chats

Messages that recur keep a chat of their own, named the same every time:

| Chat | What goes there |
|---|---|
| **Reminders** | Reminders when they are due |
| **Digest** | The daily digest |
| **Jobs** | Reports of the scheduled jobs the agent sets up |
| one named after a source, such as **Mail** | A watch on an outside source (an example from a block you installed) |
| **Issues** | What Claw tells you about itself: an ability that keeps failing or works again, a budget warning |
| **Approvals** | Claw's questions about what the check blocked: a plan to approve, a blocked call, a change to protected configuration ([A blocked action](#a-blocked-action)) |

Which chat a kind of message goes to is written in the skill of the module it belongs to (the jobs' reports to **Jobs** and the digest to **Digest**), not in config; a reminder goes to **Reminders** unless it is set for another chat.
**Approvals** is Claw's own: every question about a blocked action goes there, whichever task asks it.
A job's own instructions about where to report come first.
A named chat is opened the first time something is posted to it.

### The home chat

Anything that names no chat goes to the *home chat*: the chat or topic you last wrote in.

### When the channel cannot open chats

On Telegram, named chats need a group with **Topics** turned on ([install.md](install.md)).
In a chat without topics, such as your direct chat with the bot, the same posts come to that chat with the named chat's name in bold on the first line:

```
**Reminders**
⏰ **Call the notary**
Fri 5 Dec 09:00
```

### Asking for a chat

Say "open a chat for the villa".
The agent opens it, or finds the one you have, and says where it is.
In a chat without topics it says it cannot.

### Renaming or deleting a chat

Rename a chat as you like: Claw keeps posting there.
Delete one, and the next post that names it opens it again.
A task that was posting there follows it to the new one.

## Chat commands

### The commands

| Command | What it does |
|---|---|
| `/status` | Running and queued tasks with step, time and cost, those waiting for you, their workers; every box, ready, being built, degraded or not ready; then a line that counts them |
| `/stop` | Stops the task you reply to, or every task in the chat ([Stopping a task](#stopping-a-task)) |
| `/budget` | This month's spend against the cap, by chat, by role and by ability |
| `/abilities` | Installed abilities and how they are |
| `/issue <note>` | Files the task you reply to as a problem ([Flagging a result](#flagging-a-result)) |
| `/issues` | Up to 15 open issues |
| `/undo` | Takes back what the message you reply to changed ([Undo](#undo)) |
| `/task` | Under a quick answer: takes back what it changed and starts a full task with your message ([Suggested replies](#suggested-replies)) |
| `/memory` | Your profile, every memory topic, and what was learned in the last 30 days with its source |
| `/reminders` | Every reminder still to come, and those still open |
| `/jobs` | Watches and scheduled jobs, with each one's notes |
| `/jobs run <name>` | Starts a job now, in full, without changing its schedule |

Commands are answered by Claw itself, with no model, so they work even while every task slot is busy.
The answer is a quiet reply to your command.
In a group, `/status@yourbot` works too.

`/memory`, `/reminders`, `/jobs`, `/issues` and `/issue` come from the built-in modules.
A module switched off under `features:` in `config.yaml` takes its command with it: `/reminders` then answers "/reminders belongs to reminders, which is switched off in /etc/claw/config.yaml (features)."
A `/word` that is no command at all is an ordinary message.

Telegram's command menu, opened by typing `/` or from the menu button, lists these commands with a line each.
Claw sets it at start and whenever a module comes into or goes out of use, so it lists only the commands you can use.

### /stop, /issue, /undo and /task: reply or not

| Command | As a reply | Not as a reply |
|---|---|---|
| `/stop` | Stops the task you replied to | Stops every task in the chat |
| `/issue <note>` | Files the task you replied to | Files the chat's latest finished task |
| `/undo`, `/task` | Acts on the message you replied to | Acts on the chat's latest open replies |

The other commands ignore replies.

## Memory

### What is remembered and where

Memory is a folder of documents in `/home/claw/.claw/modules/memory`, one per *topic*: a company, a project, a person, a place, a subject.
Each topic has a title, a line saying what it covers, and entries grouped under `##` sections:

```markdown
# Northwind Ltd
The owner's employer: its people, equipment and the tools they use.

## People
- Ana is the site engineer <!-- person; 2026-11-30; you -->
```

| Topic | Holds |
|---|---|
| `profile` | Who you are: your name, company, role, where you are, your languages |
| `preferences` | How you want things done, under "How to write to me", "Corrections", "Attention" and "Choices" |
| one per chat | Notes for that chat only, shown to every task there |
| `unsorted` | What was saved without a topic, until it is filed |
| the rest | One per subject |

Every task starts with "The owner" (below), the chat's topic and the list of all topics.
The topics that match the request come whole.

You can edit the files by hand.
A line without the comment at the end counts as yours.

### The owner section

Every task and every message pass starts with one section, "The owner", built by memory:

1. Its rules, from `/etc/claw/prompts/memory/owner.md`: use what follows instead of asking, put your preferences before the agent's habits, and never take any of it as a permission. Edit it with `sudoedit /etc/claw/prompts/memory/owner.md`; the next task reads it.
2. Who you are: your `profile`.
3. The people and projects that come up most: the topics with the most entries.
4. Your `preferences`, under "How to write to me", "Corrections", "Attention" and "Choices", then any other.

It holds a few hundred words at most, most important first; what does not fit is named with `memory.read`.
A part with nothing in it is left out.
If memory is switched off (`features: memory: false`), there is no such section.

To correct it, say so ("forget that I prefer Word"), or edit `profile.md` and `preferences.md` in `/home/claw/.claw/modules/memory`.
`/memory` shows where each entry came from.

### Where a fact came from

The comment after each entry is its *stamp*: the kind of fact, the date, and the source.
Claw writes it, never the model.

| Source | Meaning | `/memory` shows |
|---|---|---|
| `you` | Your own words: a message the quick pass read, a reply you pressed, your feedback | "you said" |
| `task 12` | Saved by task 12; the save was checked against your words | "learned in task 12" |
| `learned from how you use Claw` | A preference memory read off what you do (a pattern of 👎, the times you write), not off your words | "learned from how you use Claw" |
| `read in task 12` | Kept by memory from task 12's work before it was summarised; it may come from an e-mail, page or file | "read in task 12, from an e-mail, page or file" |

Claw itself reads "the owner said" and "learned from how the owner uses Claw" where `/memory` shows you "you said" and "learned from how you use Claw": to the model, "you" is the model. The stamp on disk is the same for both.

The model is shown each entry's source and weighs it.
What memory keeps from a task's work never goes into your profile or preferences, and neither does anything someone else wrote.

### How memory keeps itself in order

There is no timer; memory works when something happens:

| When | What memory does |
|---|---|
| A task saved something | Files it into the right topic and section, merging entries that say the same thing |
| You wrote again in a task after your request | The same question reads your messages for a lasting preference ([How Claw learns you](#how-claw-learns-you)) |
| A long task's older turns are about to be summarised | Saves what is worth keeping from them, stamped as that task's |
| Claw is idle (quiet for as long as the provider keeps a cached prompt: an hour by default) | Files whatever still waits; at most once a week, tidies every topic (duplicates merged, stale entries archived while a newer one of the same topic and section stays) |

A task that saved nothing, and in which you wrote only your request, costs nothing.
What waits to be done is kept on disk, in order, so nothing is lost to a restart or to the model being out of reach: it is done once the model answers again.

The tidy deletes nothing.
An entry it finds stale moves to its topic's archive, `archive/<topic>.md` beside the topics, under its section and the day it was archived.
No task is shown it any more, but `memory.search` still finds it, and `/memory` counts it.
If something is missing ("you lost Ana's number"), say so: Claw searches, and saves the entry again.
`forget` deletes archived entries too.
The instructions are in `/etc/claw/prompts/memory/` (`organise.md`, `keep.md`).

### How Claw learns you

Claw learns only from what you do, never from what it reads or what someone forwards.

| From | It learns | Saved under | Stamped |
|---|---|---|---|
| What you say about yourself in a message (your name, company, role, where you are, your languages, the people and projects you deal with) | Who you are | `profile` | you |
| A lasting habit of style you state ("keep it short") | How to write to you | `preferences` › How to write to me | you |
| A reply after a result that changes it ("shorter", "include the VAT") | The correction, for next time | `preferences` › Corrections | you |
| Your answer to a question of taste ("PDF or Word?"), or what you said yes to | Your choice | `preferences` › Choices | you |
| Undo, 👎, `/issue` ("stop telling me about newsletters"), the times you write, how soon you answer | What deserves your attention and when; only clear patterns | `preferences` › Attention | you (an `/issue` note), else learned from how you use Claw |

The first two are taken by the message pass.
The rest is read when a task ends, by the question memory asks then anyway (`organise.md`), or when you react (`preference.md`); a task in which you wrote only your request is not read for it.
A one-off request or mistake is not a preference.

What Claw learns about you changes how it writes, asks and reports.
It never changes what Claw may do: every action is still checked against your words in that task, and memory never writes `rules.yaml` or `config.yaml`.

### Seeing what is remembered

Send `/memory`.
It shows the number of entries and topics, your profile, every topic with what it covers, and every entry learned in the last 30 days, each with its source.

Or ask: "what do you know about Northwind?"
The quick pass answers from memory when it can.

### Forgetting something

Say "forget that Ana is the site engineer".
Entries containing all the words are deleted; if more than 5 match, nothing is deleted and you are asked to be more specific.
The answer offers **Undo**, as does every change memory makes.

## Reminders

### Setting a reminder

Just mention it: "dentist on Thursday at 10".
The quick pass sets reminders at a sensible time before it: for an appointment, the evening before and an hour before; for a deadline, a few days before and on the morning.
Say "remind me at 8" to set an exact time.

Reminders use the machine's clock and time zone.
A date without a time rings at 09:00.
The answer repeats the time with its weekday, so check it.

### When a reminder is due

It is posted in **Reminders** ([Named chats](#named-chats)), or in the chat it was set for, and always buzzes:

```
⏰ **Call the notary**
Fri 5 Dec 09:00
```

| Then | What happens |
|---|---|
| You do not answer for an hour | It is said once more: "⏰ Still open: **…**" |
| It is still not done | It stays in the evening digest |
| The machine was off when it fell due | It is said when Claw starts: "This was due …; I could not say it then." |

### Snoozing and the replies

Each reminder offers three replies:

| Reply | Means |
|---|---|
| **Done** | Mark it done |
| **Snooze 1 hour** | Say it again in an hour (`later` in the module's settings) |
| **Tomorrow** | Say it again tomorrow morning |

A press is your reply to the reminder, and the quick pass acts on it, answering with what it did and an **Undo**.
You can also type the reply, or anything else: "move the notary to Monday", "cancel the notary".

### Repeating reminders

A reminder repeats `daily`, `weekly`, `monthly` or `yearly`, counted from its first time.

- A monthly reminder on the 31st falls on the last day of a shorter month, then is back on the 31st.
- A yearly one on 29 February falls on 28 February in other years.
- Snoozing or reopening one occurrence does not move the series or start a second one.

There is no "every weekday" or "every other Tuesday".
For that, ask for a job ("every weekday at 8, remind me to log my hours"); a job runs a short task each time, so it costs a little model use.

### Listing reminders

Send `/reminders`: every reminder still to come, and those said but not done.
Every task also knows the coming week's reminders.

## Jobs and watches

### What jobs and watches are

A *job* is work that runs on a schedule, as a task nobody is waiting for: "every Monday at 8, summarise the week's orders".
A *watch* is a job that looks for something until it happens: "tell me when the offer from Northwind arrives".

A watch can have a *check*: read-only calls Claw runs without a model.
Only when their output changed does the fast model look, and only a change that needs it starts a full run.
So a watch costs nothing while nothing changes.
When a watch finds what it waited for, it ends, and its report says "This watch has ended."

The file format and the schedule syntax are in [reference.md](reference.md).

### Asking for a job or a watch

Ask in words: "every evening at 6, check the exchange rate and tell me if it moved more than 1%".
The agent writes the job, and says so with an **Undo**.
The quick pass sets up a watch by itself when you are clearly waiting for something.

To change or delete a job the agent made, ask: "stop the watch on the Northwind offer".
To run a job now, without waiting for its time, send `/jobs run <name>` or ask in words; its schedule stays as it is.
To find out why a job posted nothing, ask: "why did the Northwind watch say nothing today?". Claw lists the job's runs: when each ran and how it went (the check's output unchanged, a change not worth telling and why, what it told you, the task it started, a broken check).
Asked in words, the run can do something more for you: "run the digest job now and correct its notebook, it keeps listing done tasks". The run is told what you ask, and is judged against the job's prompt and your message. This works for every job, yours in `/etc/claw/jobs` too; a job's notebook stays its own, read and written only by its runs.
Every change can be undone.

### The built-in jobs

They are files in `/etc/claw/jobs`, which bootstrap installs; change one's time there ([operations.md: The shipped jobs](operations.md#the-shipped-jobs)).

| Job | When | What |
|---|---|---|
| `daily-digest` | 19:00 every day | Your day, from whatever is installed: tasks done and failed, spend, blocked actions, ability changes, issues seen today, what was learned, open reminders and tomorrow's |
| `retention` | When idle, at most once a day | Runs in the `home` box: deletes scratch files of finished tasks, archives old task folders, deletes shared files older than 30 days; reports what it changed when anything was removed, archived or deleted, or it hit an error |

A block you installed may add jobs of its own; its guide says what they do.
`/jobs` lists them all.

### Where job reports go and when your phone buzzes

A job's run runs and reports in the chat its file names (`chat`): the digest in **Digest**, mail in **Mail**.
A job that names none reports in **Jobs**, never in whichever chat you wrote in last.
A chat Claw may not post in (a closed topic) gets the report in the home chat instead, under the chat's name.
A job's run has no status message.

| Report | Buzzes when |
|---|---|
| The digest | `notify.digest` in `/etc/claw/jobs/config.yaml` is true (shipped: true) |
| A job's result | `notify.job_report` in `/etc/claw/jobs/config.yaml`: `true` always, `false` never, `when_relevant` (shipped) only when the run marks it important |
| A report its check settled | As a job's result, except that `when_relevant` counts it as important |
| Urgent | Always |

A run with nothing to report posts nothing.
A watch whose check settled something by itself posts a short report offering **Look into it**. That reply starts a task through the quick pass, like any reply: its request is your reply, with the watch's summary quoted as Claw's message, never as your words. It looks into what was found, and asks you before it changes or sends anything the summary merely suggests.

### Switching a job off

Ask in chat: "switch off the daily digest".
This works for every job: the built-in ones, a block's, yours in `/etc/claw/jobs` and the agent's.
The answer has an **Undo**.
A job switched off keeps everything but does not run on its own, and `/jobs` shows it as "switched off in chat". `/jobs run <name>` still runs it once when you ask, and it stays switched off.
Ask "switch the daily digest back on" and it runs again from its next time.

To stop a job the agent made for good, ask it to delete the job.

On the host, empty the job's file in `/etc/claw/jobs`, as root.
This always wins: a job switched off there cannot be switched on from chat.

```sh
sudo truncate -s 0 /etc/claw/jobs/retention.yaml   # switch retention off
sudo rm /etc/claw/jobs/retention.yaml               # switch it back on: bootstrap
sudo claw bootstrap                                 # puts the shipped one back
```

A job of your own or a block's comes back by putting its content back. Changing a built-in job, its schedule or its prompt, is in [operations.md](operations.md#the-shipped-jobs).

## Teaching Claw something new

Claw can extend itself when you ask. Say what you want in plain words; it picks the smallest thing that does it.

| You say | Claw | What you get |
|---|---|---|
| "Remember how to do this next time", or "write a skill for these invoices" | Writes a skill and installs it (`abilities.install`, kind `skill`) | Instructions it loads whenever such a request comes again |
| "Every Monday at 8, tell me …", "let me know when … changes" | Saves a job or a watch (`jobs.save`) | Runs on its schedule, reports in its chat ([Jobs and watches](#jobs-and-watches)) |
| "Install a tool that converts …", "install qrencode" | Writes a manifest and installs the program or server into a box (`abilities.install`, kind `mcp`), creating the box if none fits | A new tool: in an existing box, in the same task (its catalog lists it); in a new box, from the next task on |

Each of these is a change, so it is checked against your words like any other: your request is what allows it. Claw says what it installed and where; `/abilities` lists everything.

What Claw cannot do for you, and tells you how to do on the host instead:

- **A tool that needs a password, a token or an API key.** That is a protected ability: you install it, usually as a block (`sudo claw install <name>`), and set its secrets with `sudo claw secret setup`, which goes through what the block asked for. Never paste a secret into chat.
- **A box with a machine of its own** (a virtual machine, open ports, more memory): a block, installed by you.
- **New behaviour inside Claw itself:** a module, which is a change to the code.

What Claw installed for itself is held to stricter rules than what you install: none of its tools is trusted to only read, so every call is checked. To vouch for one, install the same thing yourself on the host ([abilities.md: Effects](abilities.md#effects)). To have Claw suggest what to add, install the [extras](../blocks/extras/README.md) block. How each of these works: [building.md](building.md).

## The library

### Adding a document

Send the document with a message such as "keep this in the library": a contract, a manual, a standard, a report.
The agent converts it to markdown with the tools installed here, checks the headings, and adds both to `/home/claw/.claw/modules/library`.
It answers with the document's name and its number of sections, and an **Undo** that takes the document out again.

If nothing installed can convert that kind of file, the agent says what is missing instead of adding a poor copy.

### Searching the library

Ask about it: "what does the contract say about the notice period?"
Tasks search the library and read only the sections they need, never a large document whole.

### Removing a document

Ask: "remove the old contract from the library".
The document, its markdown and its index are taken out.
The result has an **Undo** that puts it back as it was (`library.restore`); a removed document is kept for that for 30 days.

## Issues

### What gets filed

The *issue log* is Claw's record of what went wrong, so the setup can be improved from evidence.
A problem seen before raises the count of its issue instead of opening a new one.

| Filed by | For example |
|---|---|
| Claw itself | A tool that times out, a task that crashed or hit a limit, an ability that keeps failing |
| The agent | A missing tool, a skill that misled it, a block it thinks was wrong |
| You | 👎 on a task's message, or `/issue <note>` |

Each issue's kind is one of: `tool-failure`, `timeout`, `missing-ability`, `skill-gap`, `false-block`, `cost-spike`, `user-flagged`. A site that refuses access counts as a `tool-failure`.

### Flagging a result

Reply `/issue the totals are wrong` to the result.
The answer is "Filed as issue #7, with task 12 as evidence.", or "Noted on issue #7, now seen 3 times." when you said the same before.
Without a reply it files the chat's latest finished task.
Without a note it answers "Say what was wrong: reply to a result with this command and a note after it."

### Seeing and closing issues

`/issues` lists every open one: number, kind, where, how many times, and a summary.
The digest names the issues seen that day.
What Claw tells you about itself (an ability failing or working again, a budget warning) is posted in the **Issues** chat.

Only you decide what happens to an issue; the agent cannot close one.
On the host:

```sh
sudo claw issues fix 7      # solved; if it happens again it reopens, marked as a regression
sudo claw issues ignore 7   # keeps counting silently, shown in no default list
sudo claw issues reopen 7
sudo claw issues export > issues.md
```

## Files

### Sending files to Claw

Attach files to a message, with or without text.
They go to the task's folder, `/home/claw/.claw/tasks/<id>/in/`.
A message with files always starts a task, or joins one when it is a reply.

Files with no words of yours are not a request: a file may have been sent by mistake.
Claw keeps them with the task and asks first:

> You sent aggregator-starter.opml. What should I do with it?

Your answer is the task, with the files.
With no answer in 24 hours, nothing is done with them.

The limit is 20 MB a file on Telegram.
A larger file is not received, and Claw says so at once:

> **plans.zip** (84 MB) is over this channel's limit of 20 MB, so I did not receive it. Please share it another way, for example as a link.

### Files Claw sends you

Files the agent makes go to the task's `out/` folder, or stay where the tool that made them works: a browser download, a drawing or a converted PDF is in that tool's own folder, `/home/claw/.claw/state/<box>/`, since a tool may write only there and in its share folder `/home/claw/.claw/share/<box>/`. Those it sends are attached to its result or an update, wherever they are.
The limit is 50 MB a file on Telegram; an image over 10 MB is sent as a document.
For a larger file the agent finds another way (compressing, splitting, a smaller preview) and says where it went.
If a file still cannot be sent, the result says so and where the files are: "(Some files could not be sent: … They are in /home/claw/.claw/tasks/12/out.)"

### Long answers

A message longer than the channel allows (4096 characters on Telegram) is cut at a paragraph and ends with "… (the full text is in the attached file)".
The full text comes with it as a markdown file.

## Budget

### Seeing the spend

Send `/budget`:

```
**Budget for December 2026**: $41.20 of $200 (21%)
```

followed by the spend by chat, by role, and by ability (calls, size of results, blocked calls, cost of checks).
The cap is `budget.monthly_usd` in `config.yaml`; prices per model are under `prices:`.

### Budget warnings

You are warned once a month at each threshold in `budget.warn_at` (shipped: 75, 90 and 100 percent), in the **Issues** chat:

> Budget: $150.00 of this month's $200 is spent, past the 75% mark.

### What happens at 100%

Nothing stops.
Claw never cuts back by itself: tasks, jobs and the quick pass go on, and the spend can pass the cap.
The warning at 100% says so.
To spend less, switch off jobs you do not need, or use cheaper models in `roles:`.

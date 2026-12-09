# Architecture

How Claw works inside, as the code stands today. It is for anyone changing Claw, and for Claw's own agent when it explains itself.

What each setting means is in [operations.md](operations.md); field formats, the built-in tools, the prompt files and the fixed limits are in [reference.md](reference.md); how it all looks from chat is in [using.md](using.md).

## In this page

- [Two zones](#two-zones)
- [From a message to a result](#from-a-message-to-a-result)
  - [1. Chat in](#1-chat-in)
  - [2. The quick pass](#2-the-quick-pass)
  - [3. A task is created](#3-a-task-is-created)
  - [4. Steps](#4-steps)
  - [5. Tools and the guard](#5-tools-and-the-guard)
  - [6. The result check](#6-the-result-check)
  - [7. Delivery](#7-delivery)
  - [8. Chats](#8-chats)
- [The context layout and caching](#the-context-layout-and-caching)
- [What the kernel holds, and what it leaves to others](#what-the-kernel-holds-and-what-it-leaves-to-others)
- [Repository layout](#repository-layout)
- [Packages](#packages)
- [The module contract](#the-module-contract)
- [The fast model's helpers](#the-fast-models-helpers)
- [Concurrency](#concurrency)
- [What happens when things fail](#what-happens-when-things-fail)
- [Boundaries the tests enforce](#boundaries-the-tests-enforce)

## Two zones

- **The host** runs the kernel: one Go binary, as the unprivileged user `claw`. Only the kernel calls models, holds credentials and decides what is allowed.
- **The boxes** are sandboxed Incus instances. Tools run there, never on the host, where only the kernel and the model gateway run. A broken instance is built again from its recipe. One box, `protected`, holds the servers that receive a secret at their start; no code of the agent's runs there.

They meet in four places:

- the workspace `/home/claw/.claw`, mounted at the same path everywhere: read-only, except each box's own `state/<box>` (its whole work folder) and `share/<box>` (what it hands on), and except the `home` box, which writes the whole workspace;
- the skill folders, mounted read-only at `/opt/claw/skills`;
- MCP connections from the kernel into the instances;
- commands the kernel runs in an instance with `incus exec`.

The security side of this split is in [security.md: Zones](security.md#zones).

## What the kernel holds, and what it leaves to others

The kernel is kept lean, safe and general-purpose ([AGENTS.md](../AGENTS.md), rule 2):

| Belongs to | What | Not in the kernel |
|---|---|---|
| A chat adapter (`internal/channels/<name>`) | Its channel's habits: buttons, reactions, how a command is written, rendering, edit rates, how forwards arrive. It hands the kernel plain events: a message, its reply-to, its command and argument, its forwarded parts | Any channel's syntax or ids |
| The chat layer (`internal/chat`) | Suggested replies: what was offered under which message, which offer is open, turning a press into a message, the context lines | Offers, matching, reply wording |
| A built-in module (`internal/base/<name>`) | Its own knowledge, through the module contract: its skills, its guidance for the quick pass, the tools the quick pass may use, its labels. Fixed text from its code and its skills in root's `/etc/claw/skills`, added only while it is on, never data it holds | A module's features in the core's prompts, tools or tables |
| A model provider (`internal/provider`) | Its defaults, such as the cache time | Provider specifics elsewhere |

## From a message to a result

### 1. Chat in

1. **The adapter** (`internal/channels/telegram`) long-polls the chat service. A sender not on the owner allowlist (the adapter's own `owner_ids`) is dropped and logged, never what they wrote. Everything else becomes a neutral `chat.Event`. The adapter decides, by its channel's syntax, whether a message is a command, and hands over its name and argument (`Event.Command`, `Event.Argument`; Telegram: `/name`, dropping `@bot`). It turns its gestures into plain events: a 👍 is the message "yes" replying to the message reacted to, a 👎 is `EventFeedback`. Telegram sends a forward and the owner's comment on it as separate messages, so the adapter gathers them (`internal/channels/telegram/gather.go`): a message that could be part of one, a forward or the owner's words that reply to nothing and are no command, is held only while the adapter asks Telegram, without waiting, for updates already there (a `getUpdates` with no timeout): what it finds in the same chat or topic joins it, and it asks again while that brings more. There is no timer: a plain message costs one extra call, not a wait. A forward that reaches Telegram only after that check arrives on its own, as a forward without a word. Owner's words and forwards together go as one event, the words as `Text` and the forwards as `Event.Forwarded`; held messages without a forward go one by one, as do forwards without a word. A press, a reply, a command or a reaction never waits: it lets what is held go first. An update counts as handled only once the kernel has taken its event in, so nothing held is lost to a restart.
2. **The hub** (`internal/chat/hub.go`) maps the event's chat to a stored one (`store.Chat`) and calls the kernel's `Handle`. An event whose adapter could not tell the chat (Telegram names only the chat of a reaction) is placed in the chat the message it is about was posted in (`store.Core.ChatOfMessage`), and dropped when Claw posted no such message. A press of a suggested reply (`EventAction`) never reaches the kernel as such: the hub turns it into the message it stands for, the reply's text as a reply to the pressed message (`Hub.pressed`), with the command of a reply that stands for one (`store.Reply.Command`: Undo is `undo`), and refuses one offered in another chat. All the reply logic is the hub's: to every message with the owner's own words or files (not a forward alone) it attaches what it answers (`Hub.answer`): the context lines (`chat.Incoming.Context`, `Suggested replies: A · B`) and Claw's message (`chat.Incoming.Answering`). The offer answered is the one under the message it replies to, else the one its chat waits on: a question whose task still waits, ahead of anything posted after it, else the newest open offer. The hub closes the offer once answered (a command, as the adapter named it, leaves it open), and when a newer message in the chat offers replies (a question closes every open offer; anything else, the open ones that are not questions). For `undo` and `task` it hands over the offer's reverse calls, and for `task` its `Request` and the owner's words alone (`Words`), once (`store.Core.TakeReverse`).
3. **The handler** (`internal/kernel/handler.go`) records activity (for the idle watch) and sorts the event. It never waits for a model.

The rows are checked in this order:

| The event is | What happens |
|---|---|
| Any message from the owner with context lines | Sorted by the rows below like any other. `ownerWords` (`actions.go`) writes the context lines, redacted, then `The owner wrote: <their words>`; those are the owner's words of the task it continues or starts and of the quick pass, and all the classifier sees of it. Claw's message it answers (`Answering.Text`, redacted) is quoted before it in a new task's goal (`loop.Submission.ReplyingTo`), in a follow-up to a task that did not write that message (`loop.FollowUp.ReplyingTo`), and in the quick pass's input (`MessageInput.ReplyingTo`); never in the owner's words. A yes or no to a question is read from the owner's words alone (`loop.FollowUp.Words`)
| Feedback on a task's message (`EventFeedback`) | The `Feedback` event, kind `disliked`, counted in the chat of the message |
| A command the adapter named, that Claw has | Answered at once from one table (`commands.go`): the kernel's own and the chat commands of the modules in use; see [Commands](#commands). A command of a module switched off is answered so; any other name is an ordinary message. `undo` runs the reverse calls the hub handed over (`Answering.Reverse`) as the owner's decision (`guard.Origin.OwnerDecided`, recorded `decided_by owner`, no classifier; a rule's block and a secret's checks still apply), and is `Feedback` of kind undo; `task` takes the quick answer's changes back the same way and submits `Answering.Request`, Claw's copy of the owner's words |
| Forwarded parts (`Event.Forwarded`) | One task. With the owner's words, those are the request and the forwards are quoted in the goal as passed-on content (`loop.Submission.PassedOn`), never the owner's words; alone, the forwards are the task's content, with no owner's words (`handlePassedOn`). Never a command, never the quick pass (the owner's words on them only taken note of), never an answer to a waiting task |
| A reply to a task's message | Continues that task, if it is running or waiting, if it stopped at a limit (however long ago), or if it finished within the prompt cache's lifetime; the quick pass only takes note, in the background. A reply to a task finished longer ago goes on as any other message below, with that task: a task started for it continues it (`loop.Submission.Continues`, stored as `tasks.continues`), in the chat of the reply. Its start names the earlier task as the owner knows it and says it can read that task (`ctx.Opening.Continues`; the system module's skill says how); the earlier task's lines of the owner's words come before its own in what its actions are checked against (`Engine.intent`), never what that task read; its account says `_Continues 'Check the invoices' (#41)._`; its Undo covers its own changes only. A late reply to it links to it in turn |
| Any message while exactly one of the owner's tasks is at work in this chat (running, or waiting for the owner), or asked its question here | Goes to that task (`taskToContinue`): the answer to its question, or a message it sees at its next step. The quick pass only takes note, in the background; when the message replies to nothing, it is given the task's last message to the owner (`Engine.LastToOwner`) as the message it answers (`MessageInput.ReplyingTo`), never as the owner's words. A job's task counts only while it waits on a question. One task per chat at a time: a follow-up never starts a second task beside the first. A question records the chat it is asked in (`AskedIn`) before it is posted, so an answer sent the instant it appears finds it; if that cannot be recorded, the question is not posted and the task is told so |
| A message that replies to nothing in **Approvals** while two or more tasks wait on a question asked there | Answers none of them and starts nothing (`taskToContinue` returns them; `Hub.IsNamed` tells Approvals without opening it): Claw replies there, without a model, "Several approvals are waiting: 'Check the invoices' (#41), … Reply to the one you mean", and the message is dropped. Where the home chat stands in for Approvals, the rows above apply as in any chat |
| Any other message | The quick pass in the background; a message with files goes to a task, the quick pass only taking note. Files without a word of the owner's are not the owner's words: the task asks "You sent x.opml. What should I do with it?" before any model works (`files_only.go`), keeps the files in its `in/`, and the answer becomes its goal |

The kernel handles every event at once: whatever waiting a channel needs is its adapter's.

When `assist.quick` is off, every message that is not a command goes straight to a task.

### 2. The quick pass

`internal/kernel/quick.go` runs the pass beside the handler, never in front of it, so `/stop` and `/status` are never held up.

The pass (`internal/assist/message.go`) gives the `assist.role` model the message, what the modules say every task should know (`ctx.Builder.Known`), and what each module recalls for it (memory's bounded by its `shown` settings), each module's under its own heading and all numbered. Its instructions are `quick.md`, then what each module in use says the pass should note with its tools and may answer itself (`contract.Guide.Quick`), then what is installed (each box and module in use with the description its tool carries in every task, so a note names a thing as the tasks know it), then the tools it may call: those on the allowlist, which is the owner's `assist.tools` when set, else the tools the modules in use name (`contract.Guide.QuickTools`). All four are cached together. A message that already belongs to a task (`can_answer` false) is only noted: the pass saves lasting facts in the owner's own words and never carries out what Claw's message proposes; a "yes" to a task's question is the task's to act on. It may call them for up to `assist.max_steps` turns. Then it either:

- **answers** the message itself: the kernel posts the reply with a line of what the pass did and the replies the pass suggested (`replies` in its `done` call), offering Undo if it changed anything (`chat.Post.Reverse`) and "Handle as task" (`chat.Post.Request`, with the owner's words alone in `chat.Post.Words`, which takes the changes back and starts a task); or
- **hands it to a task**, with the recalled items it picked and the role the task runs on: `fast` for a short, clear request with a known path that needs a few tool calls (`role` in its `done` call), `default` otherwise. The task has the same tools and checks on either role. If the pass changed anything on the way, the kernel posts a quiet "Noted: …" offering Undo.

If the pass fails, the message goes to a task. What it changed before failing is still noted.

### 3. A task is created

`loop.Engine.Submit` (`internal/loop/engine.go`):

- stores the task, and **the owner's words** (its `intent` in the code): what every action that changes or sends something is checked against. The task, its owner's words and what it keeps for its start (the owner's words alone, the recalled items, the mark of files sent without a word) are written in one transaction (`store.Core.CreateTaskWith`): the engine's start picks up every queued task it finds, and never finds one without its owner's words;
- for a passed-on message: records no owner's words, and quotes the text as content, not instructions;
- sets the role: the one the submission names if it is configured, `default` otherwise. The work decides it: the quick pass names `fast` for a simple request, a job names its own;
- for a module's task: records the module and label, the owner's words the module gives (the owner's words when they asked for the work; never the goal), read-only, and the level of its result (`contract.Level`: quiet, normal or urgent, which the module decides from its own settings);
- keeps the recalled items the quick pass picked, with their modules' headings;
- moves attachments into `tasks/<id>/in/`;
- queues the task and, for a chat task, posts its status message, headed with its number: "On it (#41): …".

Owner-facing text names a task the same way whatever started it (`Engine.TaskName`): the first line of, in order: the owner's own words it started with (`loop.Submission.Words`, never the context lines before them; for a task started with Handle as task, the words the quick answer's offer kept beside its request, `store.Offer.Words`), its label (what a module's task is a run of; the label alone), its first line of the owner's words, its goal; quoted, with its number, "'Check the invoices' (#41)". `/status`, `/stop`'s answers, the `_Continues_` line and module messages about a task (`contract.TaskInfo.Name`) use it; `make debug` shows the bare numbers.

A later message to the same task (`ContinueWith`) is added to its owner's words and kept in the task's inbox in `core.db` first, so neither a restart nor the task ending loses it. A running task adds it to what its next checks see.

### 4. Steps

When a slot is free (`limits.tasks`), the task runs (`internal/loop/run.go`):

1. **Load.** The context is read back from `core.db`, or opened fresh by the context builder ([layout](#the-context-layout-and-caching)).
2. **Limits.** Steps (`limits.task_steps`), time (`limits.task_time`, not counting time waiting for the owner) and tokens (`limits.task_tokens`, workers included).
3. **Ask.** `provider.Roles` calls the first model of the task's role that answers, and books the cost to the budget.
4. **Run the tools** the answer asks for, in order. Only when every call of the turn is `spawn` do they run side by side. Their results go to the model whole, unless one read from outside is larger than the input guard (`limits.input_tokens`) or the step's results would not fit what is left of the context (`fit`): then it is saved whole to the task's `results` folder and the model gets its beginning with the file's path (`contract.Spill`). A block's message (`contract.Result.Refusal`) is the kernel's own and only the room bounds it.
5. **Store.** The model's turn and the tool results are stored together. Messages the owner sent meanwhile go after the results. This is the step a restart resumes after.
6. **Compact** if the turns passed `context.recent_turns_tokens`: the task's own model summarises them, asked in the words of `prompts/task-compact.md` (without the file the task stops), the modules get a copy ([events](modules.md#events)), and a new context starts from the same opening plus the summary. For a long task the agent keeps a plan in `plan.md` in the task's folder (`system.md` asks for it): the summary names it and the new context is told to read it first, so the plan, not the summary, carries the steps and what is done.

Special answers:

| The answer | What happens |
|---|---|
| No tool calls | It is the result: on to the [check](#6-the-result-check) |
| Cut off at the output limit | Nothing in it runs; the model is told so, and `system.md` asks it to work in smaller pieces. The fourth in a row ends the task |
| A refusal | The task fails |
| `report` with kind `result`, `failed` or `nothing` | The step ends the task. The ending is stored with the step, so a restart delivers the same result |
| `report` with kind `needs_you` | The task posts a question and waits: up to its deadline, at most 24 hours; without one, an hour when it gave a default, else 24 hours. It gives up its slot while it waits (`park`), and queues for one again once answered (`unpark`). The wait does not count towards the time limit. No answer is not a failure: with a default, the task is told the deadline passed and its default, which `system.md` says to go with; without one, the task stops, as when the owner stops it (`Engine.Stop`). An optional offer goes as `replies` on the result instead, so nothing waits for it |

### 5. Tools and the guard

The model is given five core tools, `load_skill`, `shell`, `files`, `spawn`, `report`, and beside them one tool per box, whether or not it holds an ability (a protected ability that runs in no box is offered as a box of its own name), and one per built-in in use (the modules, `system`, `abilities`), each taking `action` and `arguments` (`internal/loop/tools.go`, `handlers.go`; `loop.Tools`). A box's tool is named after the box and described by its `box.yaml`; its action `catalog` lists what it holds, and any other action is a tool, `ability.tool`. A built-in's actions are its tools. A task keeps the tools it started with; a worker takes them as they are when it is spawned. Their fields are in [reference.md: Core tools](reference.md#core-tools); what the agent sees is in [abilities.md: What the agent sees](abilities.md#what-the-agent-sees-boxes-and-modules).

Every call, core or not, goes through **the guard** (`internal/guard`) and is written to the audit log. One rule: every action that can change something or send something out is checked against the owner's words. A call or a message to the owner carrying a secret's placeholder goes through the guard's one gate for secrets first (`guard.DecideSecrets`, in `secrets.go`): it is the lead task's only, is checked against the secrets' targets, and is then decided as below, always by the classifier short of a rule that blocks it or the owner's no; the gate records each secret's use with the verdict, and a refusal as a blocked call. `guard.Decide` gives every call exactly one decider (`guard.Decider`, on the verdict), chosen from the call and its origin alone (`Guard.decider`), in a fixed order:

1. A read-only task's call that is not read-class is refused.
2. A `files` write to a box's protected configuration (`Action.Protected`, set only by `protected.go`) is the owner's, always asked. Once they answered a question about exactly that write (an approval that covers it alone, `Cover.Call`; `answeredAbout`), the classifier reads their answer and decides (`Action.OwnersAnswer`).
3. The first matching rule in `rules.yaml` decides: allow passes, block refuses, ask leaves the call to the owner (asked at once; it passes on their Undo, or, once they answered a question about exactly that call, on the classifier reading that answer, `Action.OwnersAnswer`), classify sends it to the classifier. A call carrying a secret is never let through by a rule's allow, nor by the owner's Undo alone: the classifier judges it, unless a rule blocks it.
4. A plain read (`guard.PlainRead`: effect `read`, no web address argument, no secret) passes.
5. A call the owner decided on themselves (`Origin.OwnerDecided`: an Undo) passes in place of the classifier, also where a classify rule matched, unless it carries a secret.
6. Everything else goes to the classifier: every `local` and `external` call, every shell command, every call with a `url`, `href`, `link` or `*_url` argument (`addresses.go`).

So there are four outcomes: no one decides (`DeciderNone`: it runs); the owner (`DeciderOwner`: their block is `Verdict.OwnerOnly`, asked at once, alone); the classifier (`DeciderClassifier`: its block is `Verdict.Askable`, one retry, then the plan or the owner); a refusal no answer lifts (`DeciderRefuse`: a secret's checks, a read-only task, a rule's block, and the classifier failing closed: none configured, no answer, a call too long for it). Checks of a call's shape stay before the guard and are no decision: an unknown tool, arguments that do not fit, a call outside a task that is not on the allowlist or reaches the outside world (`abilities/owner.go`).

The details are in [security.md: The one rule](security.md#the-one-rule).

**The classifier hears the agent, and may send it a note.** Besides the owner's words and the call, it is shown the text the model wrote beside its calls in that turn only (a worker's own turn's; `guard.WithWords`, set in `runTools`), whole and marked as the agent's words, which explain a call and never permit it, and what the task did, from the audit log (`Guard.taskSoFar`): every tool its calls were allowed to, with counts (`store.Audit.ToolCounts`), and its calls still blocked, with their arguments (one made again unchanged and allowed is left out, unless the audit log cut its arguments). It is told the date and time of the call (`now`, from `Classifier.Now` or the clock), so "tomorrow" and dates in the call can be checked. A call that carries secrets is also shown every allowed call of the task to the same ability (`guard.Action.Recent`). The call's arguments are shown whole too; the earlier calls as the audit log keeps them (2000 bytes each). **The question is safe JSON.** `Classifier.Judge` writes it itself: the owner's words under a field named with a random marker made for each question (`owner_` and eight hex digits, `crypto/rand`), which the line before the JSON names (`provider.Question.Lead`): `messages` (`id`, `text`, and `answers`, the question of Claw's a message answered, from `Origin.Answers`) and `approvals` (`id`, `asked`, `reply`, from `Origin.Approvals`). Everything the agent wrote or read is a string in it, never structure: the agent's words, each blocked and recent call's arguments, and the action's arguments, so a field planted in a call is only text. A question larger than the input guard (`limits.input_tokens`, in bytes as the token estimate counts them (`provider.TextBytes`: four bytes a token, less a block's fixed share)) or the room of the classifier's models (`config.InputRoom`) is not put to the model: `Judge` answers it with a block marked `TooLong`, not askable, whose reason tells the agent to make the call smaller, for example by attaching a file rather than pasting its text. **An allow cites the owner.** The answer gives its one line of reason first, then the verdict (the order of `answerSchema`'s `required`), so the verdict follows from the reasoning. Its `cites` names one entry of the owner's (`message 2`, `approval 1`) and its `quote` must be words of that entry (what the owner wrote, `guard.OwnersPart`, of a message or an approval's `reply`: never the suggested replies before `The owner wrote:` nor an approval's `asked`, which are Claw's), whitespace and quotation marks aside, and the entry must cover the call (`guard.Cover`, through `Approval.CoversCall` for an approval): a message any call; an approval of one call only a call quoted the same (`Action.Quoted`, set by the guard from `Guard.Quote`); a plan's approval only calls of the tools blocked under it or named in its text (`Approval.CoversCall`); an answer to Claw's own question any call. Anything else is a block, askable, whose reason says no words of the owner's ask for it, so the owner is asked. An allow's reason records the quote for the audit log (`the owner wrote "…": …`, or `the owner approved "…": …`). Rules and plain reads are unaffected. Its answer may carry a `note`, a doubt about the agent's words or the call, with `note_quote`, the words it doubts: a note whose quote is not in the agent's words or the call's arguments as shown is dropped. The note changes nothing about the verdict; the task's model judges it. The guard's result keeps it aside (`contract.Result.Note`, set by `contract.Allowed` and `contract.BlockResult`), and only the loop shows it, for the task's own calls (`runTool`, `Result.WithNote`): after the result of an allowed call ("A quick check noticed: …"; `system.md` says how to weigh it), below the reason of a blocked one. A call a module or the kernel makes itself (`Host.Call`, an Undo) gets the tool's result unchanged.

**A block does not end the task.** When the classifier blocks, or a rule leaves the call to the owner (`Verdict.Askable`), the result carries `contract.Result.Blocked`: the call quoted by `Guard.Quote` (redacted, placeholders as written, whole), the reason, the tool's name and its one-line description (`Blocked.About`, from the index or the core tool). Blocked calls are settled once every call of the step has run (`blocked.go`, `settleBlocked`). What the model reads in each case is a fact, written by the code beside the decision: the block's own message ("Blocked: <call> was not allowed. <reason>"), with nothing appended; what the owner answered and what was not done, in one set of texts for every question about blocks (`question.said`, `ask.go`): "The owner answered: <their words> / Nothing has run yet: a call asked about, made again, is judged against their answer.", "The owner did not answer. …", "The owner passed something on, which is not an approval. …". How to go on is said once, in `system.md`, and each rule it states for these flows is also enforced here. **First, one retry.** The classifier is a quick check and can be wrong, so `system.md` lets the model try once more: if the check missed something, it may fix the call, or make it again and say beside it what the check missed, such as where the owner's words ask for it; otherwise it states its plan as below. The call made again is judged like any call, a fixed one as a new call. Once a retry was offered (`agent.retried`), the next block goes on as below until the owner is asked: the same call blocked again is not run but asked about on its own, any other waits for the plan. A waiting block whose call the guard then allows, quoted the same (`contract.Result.AllowedAs`), waits no more (`agent.passed`), so a later plan's question does not list it; nor does a block offered the retry when, in the very next step, the guard allows a call of the same tool: that is the retry, with the call fixed (`agent.offered`). A changed call allowed later cannot be told from another call of the same tool, so its block waits on. **The owner approves a plan, not each call.** A block the lead has not planned for waits (`agent.waiting`) for the model's plan, which `system.md` says to state with `report` kind `plan`: one sentence saying what it wants to do, then each step that is left, every item by name, and why. That call (`askPlan`) posts one question in the named chat **Approvals** (`loop.ApprovalsChat`, opened the first time like any named chat; where the home chat stands in, headed by its name) for the plan and every waiting call, message first and details below a rule: "Claw's plan: <first sentence> / Reply yes to approve the plan, or tell me what to do instead. / ——— / The plan: <steps> / Blocked calls: 1. <quoted call> What it does: … Blocked: … / Its reason: …", where "Its reason" is the text the model wrote beside the calls, whole and marked as the agent's own. It waits like `needs_you` (`waitForOwner`, up to 24 hours, without a slot); before it posts, the task's status message in its own chat says "Waiting for your approval in Approvals" (`showAwaitingApproval`), and every question about a block (`putToOwner`: the plan, `askAboutAll`, a protected write) goes to Approvals, while a task's other questions go where they always did. The owner's answer, whatever it says, is recorded against the plan (its item is "The plan: <the plan>", covering the tools of the blocked calls, `blockedTools`, and those the plan names), against each blocked call ("The call: <the quoted action>", covering that call alone) and each request: the model is told "The owner answered: <their words> / Nothing has run yet …", makes the blocked calls again, and the classifier, reading the answer, lets through the actions that carry out what it approves, item by item as listed; anything else stays blocked. The plan answered about is kept for the next question (`agent.plan`). An action outside the plan is blocked and waits for a changed plan; that question starts "Claw wants to change the plan you answered about" and shows the plan answered about before. A call of the same step blocked meanwhile gets the answer without a new question ("Not asked again: the owner already answered about this in this step: …"). No answer or a forward is told to the model as what happened, and that nothing asked about was done. The blocked calls were marked as asked before the question went out (`agent.asked`), so the same call made again and blocked again is refused at once ("Blocked again: <call>. The owner was already asked about exactly this."). A call made again while it waits for a plan, a call a rule leaves to the owner, a message to the owner that carries a secret, and a protected write are asked about on their own (`askAboutAll`): "Claw wants to: <quoted call> / Reply yes … / ——— / What it does: … Blocked: … Its reason: …" ("Claw wants to do N things, listed below" for several, each numbered `Request <n>: <the call>` so the answer can name it), the answer recorded against each call. **One way to ask.** Every question of a task (a plan, blocked calls, a protected write, a final message that carries a secret, `needs_you`, files sent without a word) goes through `ownerAnswers` (`ask.go`): it posts the question, waits (`waitForOwner`) and, when the owner answered, records the answer against each item the question asked about (`recordAnswer`). The kernel never reads an answer for a yes or a no. The approvals take the answer's place as one of the owner's messages (`store.Core.Approve`), so it backs only what an item covers, checked in code (`guard.Cover`); every approval takes one form (`approvalOf`): the item (`The call: …`, `The plan: …`, `Request <n>: …`, or `Everything the question asks` for a `needs_you` question), then `(asked in: <the question>)`, with the reply beside them; what it may cover is the item's (`guard.Cover`), and what it does cover is the classifier's to read from the reply, which alone it may quote (`classifier.md`). The caller keeps where it asks, how long it waits, the status line, what must fit, and what follows. **An answer is read, never matched.** A question about several (calls asked about together, or a `plan` or `needs_you` whose `requests` name more than one) lists them numbered and suggests `All`, one number per request and `None` (`pickReplies`): replies the owner may send instead of typing, judged like any words. "Da", "only the first" or "1 and 3" mean what they say: the classifier reads them against each item. An answer is never asked back. An answer leaves the task's inbox as it is delivered. The same quoted action is asked about once per run. A worker never asks the owner: each of its blocks reads "A worker cannot ask the owner." after the block's message, and `system.md` says to report it in the finding, where the lead may make the call itself. Blocks by a rule, a read-only job or a secret's targets, and a call too long for the safety check, are not asked about, and their message says so ("The owner is not asked about this block."). A `files` write to a box's protected configuration (`protected.go`) is asked about the same way, always: the guard leaves it to the owner, without the rules; once they answered, the guard decides it again, the classifier reading their answer about exactly that write and nothing else of theirs (`Action.OwnersAnswer`), and an allow writes it at once through `abilities.WriteProtected`. The owner's answer covers what they could read: a question longer than one message of their channel is sent with its whole text attached as a file (`Hub.Send`), the quoted calls whole; a plan is cut so that the whole question fits one (`fitPlan`), and a protected write whose question would not fit is refused, the room taken from the channel's own limit in Approvals (`Caps.MaxText`, through `Hub.Room`; `approvalRoom`), less the question's other text and the heading where the home chat stands in.

A box's or a built-in's tool goes to **the ability service** (`internal/abilities`, `Service.Use`):

- `catalog` is a read, guarded and audited as `<box>.catalog` and left out of a result's account. The loop notes what the catalog said (`CatalogVersion`, which leaves out health); when it changes, the next tool results carry one line: "The <box> box changed.", once per read (`catalogNotes`). See [abilities.md: A box's catalog](abilities.md#a-boxs-catalog).
- A tool that is not in the box comes back with the box's current catalog; an action a built-in does not have, with its actions.
- Any other action goes to `Call` under its full name, `ability.tool`: it validates the arguments against the tool's schema (a mistake comes back with the schema), passes the guard, routes to an MCP server, a command-line tool or a built-in, applies the deadline, and trims the result. A result too long for the context is saved to a file in the task's folder, and the model is told where ([reference.md: Fixed limits](reference.md#fixed-limits)). A tool whose schema cannot be read (a pattern Go does not support, a `$ref` to nothing) is reported as a problem when its ability is indexed, and stays usable: its calls are checked only for their argument names. The required ones must be there and, when the schema says `additionalProperties: false`, no others may be (`checkNames`).

A call that changed something and returned the calls that undo it (`contract.Result.Reverse`) is recorded as a change of the task.

`spawn` starts a **worker** (`worker.go`): the same loop in a small context of its own (the brief and the date, no chat), on `worker_role` or the configured role `spawn` names (never `fast`), within its task's time and token limits, which it shares with the lead. The lead stays on its own role and can hand a hard part to a worker on `smart`; a lead on `fast` (told so in its task line) hands what needs real thought to a worker on `default` or `smart`. Workers share one pool of `limits.workers` slots across all tasks. Only the brief, state and finding are stored. A worker carries the owner's words of its lead, never its brief.

### 6. The result check

Before a result leaves, the fast model compares it with the calls that actually ran, every one, taken from the audit log (`review` in `internal/loop/account.go`, `internal/assist/result.go`); it reads the result and the request whole. It runs when `assist.check` is on, for the lead task's successful results.

- A result that claims what no call did, or that names what it changed only by an internal number or not at all, goes back to the agent with a note, once per run of the task. The note is a doubt, and the agent judges it: it knows what it was given and did, so when the finding is wrong it gives the same result again. The owner never saw the first answer, so the next one is not written as a correction. That answer is delivered without a second check.
- Every change the task made is shown to the check once, however often the result was checked. The check flags a change that seems to carry planted instructions, with its reason, and undoes nothing. While the result may still go back, the agent gets a note of facts, one line per flagged change ("The result check flags: <change>, because <why>. Undo: <calls>."), and decides, as `system.md` says: it keeps the change or undoes it with an ordinary tool call, which the guard checks like any call. When the result may not go back, it is delivered with the flagged changes in its "Changed" line and under its Undo, as any change; the flag is logged, never shown to the owner.
- `result-check.md` holds only the general rule. Each module in use adds how its changes show and when one is planted (`contract.Guide.ResultCheck`), after it in the cached system text (`Assistant.ResultGuide`).
- If the check fails, or the task's calls cannot be read from the audit log, the result is delivered unchecked and says so in one line (`Not checked: …`); the account then says what ran could not be read, never that no tools ran.

A result that carries a secret's placeholder is checked like a tool call, through the same gate (`internal/loop/secrets.go`, `guard.DecideSecrets`): only the lead, only with the target `owner`, and the classifier must agree. When the classifier refuses, the owner is asked as above; refused again, or by a target, the task ends as failed and says why.

### 7. Delivery

`finish` (`internal/loop/finish.go`):

1. Redacts secret values from the text.
2. Writes the paragraph for the chat's summary, asked of a longer task's model in the words of `prompts/chat-log.md`.
3. Tells every listening module how the task ended (`TaskEnded`). A line a module returns, such as "This watch has ended.", joins the result.
4. Posts the result, unless a module's task ended with "nothing to report". A module's task buzzes at its level, not by the notify block: quiet never, normal when the agent marked the result `important`, urgent always; a result the agent marked `urgent` always buzzes. Under the agent's text come, in this order, the kernel's account (`account`): the task it continues, if any, the tools that ran (from the audit log), the tools the guard refused (`_Not allowed:_`, names only, each once), what changed; then the replies the agent wrote in its `report` (`replies`), and Undo for every change still standing (`chat.Post.Reverse`).
5. Appends the summary line to the chat, marks the task finished, and closes the status message with its totals.

The result is delivered before the task is marked finished. If the kernel dies in between, the result may arrive twice, but it is never lost. A message that reached the task as it ended becomes a follow-up, which reopens it.

### 8. Chats

- **A chat** is a place Claw posts; the channel decides what one is (a Telegram topic, or a heading in a channel's single chat). It is stored as `store.Chat`, in the table `spaces`, its old name. It carries a rolling summary: one paragraph per finished task. A task of up to two steps, or one that did not succeed, is summed up from its goal and result; a longer one by its own model, which still has the task in its cache.
- **Named chats** have a name, such as **Reminders** (`internal/chat/named.go`). The hub finds or opens one the first time it is named, then keeps it by that name, so renaming it in chat keeps it. A deleted one is opened again once. A channel that cannot open chats, or a chat Claw may not post in (`ErrChatClosed`: a closed topic, a right it lacks), gets the post in the home chat, headed by the name; the chat is kept for later posts. Which kind of message goes where is written in the skill of the module it belongs to (`contract.Guide.Skills`, such as reminders' "Reminders"), never in the kernel's code or its base prompt.
- **The home chat** is where the owner last wrote. Posts that name no chat go there.
- **Compaction of summaries.** When Claw is idle, `Engine.CompactChats` (`internal/loop/maintain.go`) rewrites every summary over 2,400 characters that changed since its last rewrite, whose chat has been quiet longer than the prompt cache lives and has no task queued or running. A rewrite that is not shorter is dropped.

How chats look to the owner is in [using.md: Chats](using.md#chats).

## The context layout and caching

The context builder (`internal/ctx`) lays out every request in the same order, so its start is byte-identical across tasks and read from the provider's cache:

| Part | Content | Changes when |
|---|---|---|
| Fixed prefix | The tools (core, one per box, one per built-in); `system.md`; in a main task, the skills of each built-in in use (`contract.Guide.Skills`, in the module table's order, then `system`'s, then the other built-ins'), each followed by its actions as its tools define them; the overview: the skills in no box and in no module, and the secrets list | A box is created or removed, a contract's description changes, a module is switched on or off, a skill or secret is added or removed. A running task never sees the change: it keeps its prefix |
| Chat block | The chat's summary, and what the modules say every task of the chat should know (`Background`: memory's "The owner" section, its rules from `owner.md` first, then the chat's pinned notes and the index of topics) | A task in the chat finishes |
| Volatile block | The date, the task's number and folders, what the modules recall for the goal (`Recaller`: what each brings up within its own settings, under the module's own heading, such as memory's "From memory"; the core adds no heading and names no module), and what the modules say is coming up (`Contextual`: reminders) | Every task; written once, at its start |
| Turns | The task's own conversation | Only ever grows |

Cache markers sit at the end of the prefix, at the end of the chat block, and at the end of the turns. A worker's context has no chat block and nothing recalled, and its prefix, taken when it is spawned, has no module skills.

Two rules follow from how providers bind a model's reasoning to its conversation:

- **History is append-only.** Nothing already sent is edited. Compaction starts a new context; it never edits the old one.
- **A task keeps the prefix it started with.** What changes while it runs is appended, as the line about a changed box. A task resumed after a restart takes the prefix as it is then; if it changed, the stored reasoning blocks are dropped once and the task goes on. The same happens when the provider rejects stored reasoning.

The fast model's helpers have their own short requests. Each puts its instructions file, and any slowly changing context, in a cached system block.

## Repository layout

The folders, what kind of thing goes where (a prompt, a rule, a setting, a description), what an update replaces and who installs what: [layout.md](layout.md).

## Packages

| Package | Its job |
|---|---|
| `cmd/claw` | The command line: `run`, `status`, `doctor`, `bootstrap`, `abilities`, `secret`, `version`; any other command is a module's. Commands for the running kernel go over the control socket |
| root (`assets.go`) | The shipped files embedded in the binary: `etc/`, `boxes/`, `tools/deploy/` (`Files`), and the documentation (`Docs`) |
| `kernel` | Builds every part from `config.yaml`, wires them, and routes events. Decides nothing itself |
| `loop` | The agent loop: queue, tasks, steps, workers, core tools, results |
| `ctx` | The context builder |
| `provider` | Model roles, fallback, pricing, the API formats, `Ask` |
| `assist` | Two fast-model helpers: the pass over each message and the result check |
| `abilities` | Abilities: manifests, boxes and their catalogs, calling, installing, supervising |
| `contract` | What an ability and a module are, with no implementation |
| `guard` | Effect classes, rules, the classifier, the audit trail |
| `secrets` | Credentials: loading, sealing, targets, filling in, redaction |
| `chat` | The neutral chat layer: the hub, status messages, named chats, markdown |
| `channels/telegram` | The Telegram adapter, the only code that knows a Telegram id |
| `store` | SQLite: `core.db`, `audit.db`, and rebuilding indexes |
| `vm` | Incus, for the kernel |
| `base/*` | The built-in modules: `memory`, `library`, `issues`, `reminders`, `jobs`; and `system`, built by the kernel |
| `setup` | `bootstrap` and `doctor` |
| `receipt` | What an installer placed, so it can be taken away again: blocks' receipts and bootstrap's own, read, trusted, written and replayed one way |
| `config` | `config.yaml`: defaults, validation with line numbers; the kernel's settings |
| `settings` | Settings files, the kernel's and each module's: read over their defaults, again when they change, checked |
| `paths` | Every path the kernel touches |
| `budget` | Spend per model call, monthly warnings |
| `textutil` | Search words, FTS5 queries, cutting text short |
| `evals` | The fast model's helpers tested against the real model (`make test-model`) |

### `kernel`

| File | What it does |
|---|---|
| `kernel.go` | `New` builds the parts in stages: settings, stores, models, guard, abilities, modules, engine. `Run` starts them and waits for each on shutdown |
| `parts.go` | The databases, model providers, chat adapters (the chat adapter table), Incus, and the `system` ability |
| `modules.go` | The module table (the only place a module is named), opening modules, `implementing[T]` |
| `host.go` | `moduleHost`: each module's `contract.Host` |
| `events.go` | Routes problems, notices, what every task should know, health, and the four events to the modules |
| `idle.go` | The idle watch: checks every minute; idle once there has been no task or message for as long as the providers keep a cached prompt (`cacheLifetime`) |
| `quick.go` | Runs the quick pass beside the handler and posts what it returns |
| `handler.go` | Sorts each chat event ([Chat in](#1-chat-in)) |
| `commands.go` | Chat and command-line commands: the kernel's own, and routing the rest to modules |
| `actions.go` | Suggested replies: the context a reply carries (`ownerWords`), and the kernel's own replies, `undo` and `task` |
| `control.go` | The control socket for the command line |
| `supervise.go` | Keeps each module's `Run` thread alive while the module is in use |
| `watchdog.go` | Feeds the systemd watchdog while the engine answers |
| `health.go` | What the running kernel reports to `claw doctor` and `system` |
| `instances.go` | Adapts `vm.Manager` to what `abilities` needs |

#### Commands

The kernel answers `stop`, `status`, `budget`, `abilities`, `undo` and `task` in chat, and `status` and `health` on the control socket. `abilities.*` on the socket goes to the ability system (package `abilities`). Every other command goes to the module that declares it (`contract.Commander`), such as the issue log's `issue`, the owner's note on a result, which that module files and hands on to the others as feedback (`Host.Feedback`). The kernel knows a command only by its name: the adapter reads the channel's syntax, and writes a name where Claw tells the owner what to send (`chat.CommandWriter`, through `Hub.CommandText`; Telegram: `/name`), as in the hints of `undo` and `task`, the queued status line, and the text of the Undo and Handle as task replies on a channel without buttons. Chat commands are routed from one table, the kernel's and the in-use modules' (`chatCommands`); the adapter only says that a message is a command, never which exist. Each module's entry in the module table (`contract.Module.Commands`) lists its command names, so one given while the module is switched off is answered "/jobs belongs to jobs, which is switched off in /etc/claw/config.yaml (features)." (the command as the channel writes it) without a model, in chat and on the socket. Two commands of the same name, a module command not listed in its entry, or one starting with `abilities.`, stop the kernel at start. The kernel hands the chat layer the chat commands with their help lines at start and whenever the modules in use change (`showCommands`); the hub gives them to each channel with a menu (`chat.CommandMenu`; Telegram: `setMyCommands`, for the default scope, leaving out a name Telegram does not allow, failures logged). The list is in [using.md: Chat commands](using.md#chat-commands).

#### The control socket

`/run/claw/control.sock`, mode 660: HTTP over a Unix socket, one `POST /v1/control` per command.

- Only root and the kernel's own user may give commands; the peer's uid is checked as a second lock.
- A command may run for up to 90 minutes (installs and rebuilds are slow).
- A local file or folder for `abilities add` arrives as a gzipped tar, because the kernel runs as another user and cannot read the caller's files.
- `claw <command> …` for any command the command line does not know itself is a module's: the command line sends the words, with `--name value` read out as named arguments (`ControlRequest.Words`, `Args`), and the kernel runs `<command>.<word>` when a module has it, else `<command>` with the words as its argument (`controlModule`). Neither names a module.
- `claw abilities add` and the agent's `abilities.install` reach the same function.
- At shutdown the socket takes no new commands and waits up to 15 seconds for running ones.

#### The watchdog

When systemd sets `WATCHDOG_USEC`, the kernel pings twice per interval, but only after `Engine.Snapshot` answers within five seconds. A deadlock in the engine stops the pings, and systemd restarts the service. Tasks then resume from their last stored step.

### `loop`

| File | What it does |
|---|---|
| `engine.go` | The queue, task slots, `Submit`, `Continue`, `Stop`, the inbox, resuming after a restart. A task waiting for the owner gives up its slot (`park`) and queues again once answered (`unpark`) |
| `run.go` | One task's loop: load, steps, cut-off answers, compaction, crashes |
| `handlers.go`, `tools.go` | The core tools, and one tool per box and per built-in |
| `worker.go` | `spawn` and the worker loop, on `worker_role` or the role `spawn` names |
| `account.go` | The account under a result, changes and Undo, the result check |
| `blocked.go` | Asking the owner about the agent's plan when actions are blocked, once, or about blocked calls on their own; their reply as the owner's words; what the model is told of each, as facts; the one retry and the refusal of a call asked about before |
| `names.go` | How a task is named to the owner (`TaskName`) |
| `files_only.go` | Asking what to do with files sent without a word |
| `protected.go` | A `files` write to a box's protected configuration: always asked of the owner, never the rules; the classifier reads their answer about exactly it |
| `secrets.go` | Secrets in a message to the owner, through the guard's gate |
| `finish.go` | Delivery, the chat summary, the status message's last line |
| `maintain.go` | Compacting chat summaries when idle |
| `status.go` | The task list of `/status` and `claw status` |

The loop knows nothing about any kind of request. How to approach one lives in skills.

`files` works in the workspace. It also reads and lists, as plain reads, what only root writes (`Options.OwnerFolders`): the owner's skills (by their host path or `/opt/claw/skills/owner`), each module's folder in `/etc/claw`, and `config.yaml`, `rules.yaml` and `litellm.yaml`. It never writes a module's workspace folder (`Options.ModuleFolders`); those change only through the module's tools. In the boxes' states it writes only their protected configuration, with the owner's yes.

### `ctx`

`Prefix(worker)` reads the tools (`Builder.Tools`), `system.md`, the modules' skills (`Builder.Guidance`, left out for a worker) and the overview (`Builder.Overview`). `Open` builds a context's first message. `Resume` builds the first message after a compaction. `Known` is what the quick pass gets of the modules' background and fresh context.

### `provider`

- `types.go`: the neutral message model.
- `roles.go`: `Roles` resolves a role to its list of models, tries them in order, and prices the answer. A cancelled context or stale reasoning is returned at once; every other failure or a refusal moves to the next model.
- `kinds.go`: the API formats, by `kind` in `config.yaml` (the provider kinds table). Today there is one, the Anthropic Messages API (`anthropic.go`), spoken to the model gateway (LiteLLM, `127.0.0.1:4000`). The gateway holds the provider keys and reaches the providers; models are added in its configuration, not in Claw. The adapter ignores credential and base-URL environment variables.
- `ask.go`: `Ask`, one narrow question with a JSON answer ([helpers](#the-fast-models-helpers)).
- `fake.go`: the scripted provider for tests.

### `assist`

The pass over each message (`message.go`) and the result check (`result.go`). Both read their instructions on every call, see only what they need, book their cost under their own purpose, and are done without when they fail.

### `abilities`

| Files | What they do |
|---|---|
| `manifest.go`, `box.go`, `skills.go` | The file formats; a box's contract (`description`, `skills`): root's, with root's drop-ins `box.d/<block>.yaml` (their skills joined, their descriptions as lines after the box's) and the runtime folder's skills added. `LoadSkill`, which tells the agent when a skill is one it installed |
| `discovery.go` | What is installed |
| `catalog.go` | The boxes offered as tools, a box's catalog, `Use`, `Overview`, `CatalogVersion` |
| `index.go`, `listing.go` | The SQLite index of tools, resources and skills (`catalog.db`) |
| `service.go` | The service, the built-ins, `Refresh` (which reports what changed) |
| `call.go`, `owner.go` | `Call`; calls outside a task (the owner allowlist); `InUse`. A tool of an ability the agent installed is never `read` (`guard.Rules.Unvouched`) |
| `sessions.go`, `cli.go` | MCP sessions (stdio through `incus exec`, with a protected server's secrets fed to its start script on standard input; HTTP into an instance or to a remote server); command-line abilities |
| `supervisor.go` | `Run`: noticing changes every 3 seconds, building boxes, probing, the escalation ladder, degradation |
| `build.go`, `instances.go`, `base.sh` | Building a box from its recipe; `Shell` (in the box asked for, in the task's work folder `state/<box>/tasks/<id>`, which `sessions.go` makes and prunes after two weeks untouched); what `abilities` needs from Incus. A `box.yaml` outside `/etc/claw/boxes` gets neither `workspace: read-write`, `expose` nor `secrets: allowed`; `Shell` refuses a box that allows secrets, and its runtime folder is ignored. The built mark holds a fingerprint of the base script, recipe, steps and `box.yaml`; an instance whose mark differs is rebuilt. A new instance carries the mark of being built in its Incus configuration until just before the built mark is written (`Instances.Finished`), so one Incus finished alone after Claw stopped is recreated. An instance whose box is gone is deleted |
| `protect.go`, `protect.sh` | Protected configuration: the `claw-protect` helper the base script installs, the list read from root inside the instance (kept until the next build), and the owner's approved write through root there |
| `install.go`, `install_mcp.go`, `plugin.go`, `archive.go`, `manage.go`, `manager.go` | Installing, removing, updating; the built-in `abilities` tool |
| `schema.go`, `render.go` | Argument validation; how a tool is written for a model |
| `secrets.go` | Filling a secret into a tool call's arguments, once the guard's gate allows it |

Supervision from the owner's side is in [abilities.md: Supervision](abilities.md#supervision).

### `contract`

What an ability is, apart from how it is implemented: a tool, a result (with the calls that undo it, and `Blocked` for a call the classifier refused), a call written down, a problem worth an issue (`problem.go`), and making a result readable, a web page as text and images downscaled, and handing over one too big for the input guard (`trim.go`: `Trimmer`, `Spill`). `abilities` implements it; `loop`, `assist`, `ctx` and every module depend on it alone.

`module.go` holds [the module contract](#the-module-contract).

### `guard`

| File | What it does |
|---|---|
| `effect.go` | The three effect classes |
| `rules.go` | `rules.yaml`, reloaded within two seconds of an edit; a bad edit keeps the last good policy |
| `classifier.go` | The separate model call for actions the rules leave open |
| `guard.go` | `Decide` and the one decider of each call (`Decider`), `PlainRead`, `Quote`, and `Record` (the audit log) |
| `origin.go` | Who an action is for, and the owner's words it is checked against (`intent` in the code), carried in the context |
| `addresses.go` | Which arguments carry a web address, by name |
| `redact.go` | Removing credential fields (`redact_fields`) from tool results |
| `secrets.go` | The one gate for a secret's use (`DecideSecrets`: the lead only, its targets, the classifier, and the record of each use); what the classifier sees of a secret; the audit row of every fill |

### `secrets`

Loads the secrets systemd decrypts, seals them to this machine with their kind and targets, with `systemd-creds --with-key=auto`: the TPM and the host key, or the host key alone (`seal.go`, `targets.go`), fills placeholders where a target allows (`fill.go`), redacts values and their common encodings (`redact.go`), and knows where each secret is used today, for a hint to set a missing one (`uses.go`). It also keeps the setup requests, one file per secret asked for, whose owner says who asked, and reads a block's `secrets.yaml` (`requests.go`). See [security.md: Secrets](security.md#secrets).

### `chat` and `channels/telegram`

| File | What it does |
|---|---|
| `chat.go` | The neutral vocabulary and the adapter contract (`Channel`; optional `Editor`, `ChatOpener`, `CommandMenu`; `ErrChatGone`) |
| `hub.go` | Routing events in and posts out, the notify policy, long text sent as a file |
| `channels.go` | Restarting a channel whose `Run` stops |
| `status.go` | The one status message per task, edited as it works |
| `named.go` | The home chat and named chats |
| `fake.go` | `chat.Fake`, for tests |

A channel must support separate chats. `chat.Caps` says what its `Send` carries: whether suggested replies show as buttons, and its limits. What it can do beyond sending is an optional interface: `Editor` (editing a sent message, at the rate the channel allows, `EditInterval`; without it a task's status sends only milestones), `ChatOpener` (opening chats), `CommandMenu` (a menu of commands). A silent post on a channel that cannot send one simply notifies. A channel without `Caps.Replies` gets the replies as a line under the text, `Reply: Done · Snooze 1 hour · /undo`, to type. The hub stores each message's replies as an offer (`store.Offer`) when it sends it, and a question as one even without replies; an adapter sees only `chat.Out.Replies`, each an opaque id (the offer's id and the reply's index) and a label, and hands the id back in an `EventAction`. The Telegram adapter removes a message's buttons after a press. The Telegram adapter is the only adapter today, and the only code that knows a Telegram id; a chat is `<chat_id>` or `<chat_id>:<thread_id>`. Its own files beside the API: `markdown.go` renders the small markdown subset as Telegram's HTML, `gather.go` joins a forward and its comment, `menu.go` sets the command menu. Its settings are its own keys under `channels.telegram` (`owner_ids`), read and checked by `telegram.ParseSettings`; the kernel hands them over as they are (`config.Channel.Settings`), and doctor checks them through the adapter (`kernel.CheckChatChannel`).

### `store`

`Core` (`core.db`) holds what the kernel needs to resume: tasks, their messages, the owner's words (`task_intent`) and inbox, workers, chats (the table `spaces`), offers (the replies suggested under a message), message refs, usage, the ability registry (the table `capabilities`, its old name) and a key-value table. `Audit` (`audit.db`) is append-only; triggers refuse updates and deletes. `OpenOrRebuild` opens a database that is only an index (`catalog.db`, memory's and library's) and rebuilds it when it is broken. Migrations are append-only.

### `vm`

The only code the kernel runs `incus` through. Instances are `claw-<box>`. It creates them with their mounts (the workspace read-only unless the spec asks otherwise, the box's own state and share folder writable, the other states hidden), adds a proxy device for each exposed port, puts them on the online or offline network with port isolation, runs commands as the kernel's uid (in the box's state unless told otherwise), switches internet on for builds, and checks file ownership across the shared folders. An instance made by an older version gets the current mounts at its next start. Where Incus cannot run virtual machines (no KVM), a box of `type: vm` gets a container with an id range of its own and no nesting instead (`machines.go`); its ports go through proxy devices, and `Relay` leaves them alone. `setup` also runs `incus` directly, as root, to prepare and check the project.

### `base`: the modules

`memory`, `library`, `issues`, `reminders` and `jobs` are modules ([modules.md](modules.md)). `system` is not: the kernel builds it (`parts.go`), because it shows the kernel's own state; it is still switched under `features`. `base/internal` holds helpers only modules use: `atomicfile`, `toolcall`, and `hosttest` (a fake `Host` for module tests).

### `setup`, `config`, `settings`, `paths`, `budget`, `textutil`

- `setup`: `bootstrap` (the system's family and systemd, packages, the user, folders, AppArmor, Incus, units, the shipped files and the guide's documents; on a packaged host, the checkout's old binary and units removed) and `doctor` (the same checks, changing nothing, and what secrets are sealed to and what the boxes run as). Every step looks first, so a second run changes nothing.
- `config`: `config.yaml`. Every key is optional; unknown keys and bad values are errors with their line. Also the kernel's settings (`KernelSettings`, `/etc/claw/kernel/config.yaml`), which the loop, the guard, the result check and the abilities read through a func they are given.
- `settings`: a settings file, the kernel's or a module's: a struct with its defaults in code, the file over them, read again when it changes; a file with a mistake is not used, and doctor says why.
- `paths`: every path, and the check that a path stays inside a folder (`Inside`, `InWorkspace`). Each root can be moved by an environment variable ([development.md](development.md#running-without-installing)).
- `budget`: records each model call's cost and warns once per threshold per month (`warn_at`, 75, 90 and 100% as shipped). It never cuts anything back; the warning at 100% says so.
- `textutil`: words for the keyword indexes, safe FTS5 queries, cutting text to a line or a size.

## The module contract

A module is a built-in feature compiled into the binary but run like a loaded library: the kernel opens it with its own `contract.Host` and gets back its tools, then finds what else it does by the interfaces it implements, never by its name. What it teaches the rest of Claw (its skills, its guidance for the quick pass, the tools the quick pass may call) it declares in its `contract.Module` (`Guide`): fixed text, and the names of its skills, which ship in `etc/skills`. The kernel adds them only while it is in use. How a module is built (its `Host`, the optional interfaces, the events, what each keeps) and the standard every module follows are in [modules.md](modules.md).

## The fast model's helpers

Narrow questions around tasks go to the `assist.role` model (default `fast`). Each reads its instructions from `/etc/claw/prompts` on every call, so an edit counts at once: Claw's own at its top, a module's in `/etc/claw/prompts/<module>/` ([modules.md: Prompts](modules.md#prompts)). Each books its cost under its own purpose, shown by `/budget`. Each has a fallback.

| Helper | Code | Called from | Prompt | Purpose | When it fails |
|---|---|---|---|---|---|
| The quick pass | `assist/message.go` | `kernel/quick.go`, for each message ([step 2](#2-the-quick-pass)); it also picks the role of the task it hands over | `quick.md` | `quick` | The message goes to a task on `default` |
| The classifier | `guard/classifier.go` | `guard.Decide`: every action that is not a plain read and that no rule settles, every use of a secret | `classifier.md` | `classifier` | The action is blocked, and not asked about |
| The result check | `assist/result.go` | `loop/account.go` (`review`), before a result is delivered | `result-check.md`, then each module's `Guide.ResultCheck` | `check` | The result is delivered unchecked, and says so |
| Chat compaction | `loop/maintain.go` | `kernel.idle` | `compact.md` | `summary` | The summary stays as it was |
| The watch judgement | `base/jobs/run.go`, via `Host.Ask` | A watch whose check's output changed | `jobs/watch.md` | `watch` | A full run of the job. Its reason is kept with the run's record (`runs.go`) |
| Organising memory | `base/memory/organise.go`, via `Host.Ask` | Memory's thread, after `TaskEnded` or `Idle`. After a task in which the owner wrote again, the same question also reads their messages for preferences (`base/memory/owner.go`) | `memory/organise.md` | `organise` | The topics stay waiting for the next event; nothing is learnt. When the model could not be reached, the whole chore waits, first in line, for the next event |
| Keeping from turns | `base/memory/keep.go`, via `Host.Ask` | Memory's thread, after `BeforeCompaction` | `memory/keep.md` | `keep` | Logged. When the model could not be reached, the chore waits, first in line, for the next event; otherwise nothing is kept |
| Learning a preference | `base/memory/keep.go`, via `Host.Ask` | Memory's thread, after `Feedback` | `memory/preference.md` | `learn` | Logged. When the model could not be reached, the chore waits, first in line, for the next event; otherwise nothing is learnt |

Most go through `provider.Ask`: instructions file, input as JSON, an answer held to a JSON schema. Two call the model directly: the quick pass, because it makes tool calls over several turns, and chat compaction, which answers in plain text.

Not helpers: compacting a task's turns and writing its chat paragraph use the task's own model. What each helper may see and cause is in [security.md](security.md#the-fast-models-helpers).

## Concurrency

Goroutines that run for the kernel's life:

- the control socket's server;
- the ability service (`abilities.Service.Run`): noticing changes every 3 seconds, background builds and indexing, probes every `supervisor.probe_every`;
- the engine's dispatcher, and one goroutine per running task;
- one thread per module `Runner` in use;
- the chat hub, with one goroutine per channel, restarted when it stops;
- the idle watch (every minute) and the watchdog.

Short-lived ones: the quick pass and the compaction listeners (`inBackground`), workers spawned side by side, and supervision rounds a failed call starts.

They share the store and a few mutex-protected maps. The engine's mutex is never held across a model call, a tool call or a database write that could block. That is why `/status` and `/stop` answer while tasks are busy.

Limits: `limits.tasks` tasks run at once, the rest queue, oldest first. `limits.workers` workers run at once across all tasks.

At shutdown: the control socket stops taking commands and waits up to 15 seconds for those running; then every part, every module thread and the side work are waited for before the databases close. Tasks cut off by the shutdown stay as they are and resume at the next start.

## What happens when things fail

From the owner's view, the recovery of abilities is in [abilities.md: Supervision](abilities.md#supervision).

| Failure | Handling |
|---|---|
| A tool call hangs | Every call has a deadline: the manifest's `timeout`, else `supervisor.tool_timeout`; `shell` up to an hour on request; a built-in tool that builds a box, the hour it declares (`contract.Tool.Timeout`). The model gets a timeout error |
| An MCP server dies | Its session is dropped when the process exits; the next call starts a new one. A failed call starts a supervision round at once |
| An ability keeps failing | The supervisor climbs its ladder: retry, restart the server, restart the instance, build it again. After `supervisor.failures` failed rounds in `supervisor.window` it is degraded: calls are refused at once and an issue is filed. It is still probed every round and the ladder is climbed again after 1, 5 and 15 minutes, then hourly. A passing probe clears it |
| A box's build fails | Calls to it are refused with the reason; the build is tried again every round |
| A chat channel stops | The hub starts it again after 2 seconds, doubling up to 15 minutes; after 3 failures in a row an issue is filed. Ten minutes of running forgets the failures |
| A module's thread fails or panics | Filed as an issue and started again after 5 seconds, doubling up to 10 minutes |
| A module cannot be opened | The kernel does not start: the data is the owner's, and running without it would hide that |
| An index database is broken | It is deleted and rebuilt from its source (`store.OpenOrRebuild`) |
| `rules.yaml` is edited into something invalid | Logged; the last good policy stays in force |
| A task runs away | Step, time and token limits end it, its workers included, with "Reply to continue". `/stop` cancels it and its workers |
| The model's answer is cut off | Nothing in it runs; the model is told. The fourth in a row ends the task |
| A model fails or refuses | The next model in the role's list is tried. When all fail, the task fails |
| The provider rejects stored reasoning | The reasoning is dropped once and the call repeated |
| The classifier fails | The action is blocked |
| Another helper fails | Its fallback ([helpers](#the-fast-models-helpers)) |
| A result cannot be delivered (a file too large) | It is sent without the files, saying where they are |
| A `NoticeSink` cannot deliver | The next one is tried; then the home chat |
| Code panics in a tool call | That call fails, an issue is filed, the task goes on |
| Code panics elsewhere in a task | That task fails with a message and an issue; the rest go on |
| The engine deadlocks | The watchdog pings stop; systemd restarts the service |
| The kernel dies | systemd restarts it. Unfinished tasks resume from their last stored step; a stored result is delivered as it was; workers that had finished are not run again; messages sent to a task are kept |

## Boundaries the tests enforce

`architecture_test.go`, in the repository root:

| Test | Fails when |
|---|---|
| `TestClawNamesNoBlock` | A comment or string in the binary's Go code, or any file in `etc/`, `boxes/` or `tools/deploy/`, names a block (a folder in `blocks/` or a name its manifests declare). The exception tables are exempt: `provider/kinds.go` (provider kinds), `kernel/parts.go` (chat adapters), `kernel/modules.go` (modules) |
| `TestPackageBoundaries` | See below |
| `TestTheCoreNamesNoModuleInWhatItWritesForTheModel` | A string in `ctx`, `assist`, `loop` or `kernel` names a module (`memory`), except as a tool's example (`reminders.add`) or in parentheses: what the core writes for the model leaves a module's words to the module |
| `TestTheBasePromptsNameNoModulesTools` | `etc/prompts/system.md` or `quick.md` names a built-in module's tool (`memory.save`): a module's skills are its own (`contract.Guide`) |
| `TestTheKernelOnlyConstructsModules` | A kernel file other than `modules.go` imports a module, or `modules.go` uses anything of a module but its `Module` |
| `TestTheKernelHoldsNoReplyLogic` | `kernel`, `loop`, `guard` or `assist` uses the chat layer's offers (`Offer`, `TakeReverse`, …): suggested replies are the chat layer's |
| `TestTheCoreKnowsNoChannelsGesturesOrCommandSyntax` | `kernel`, `loop` or `chat` names a gesture (👍, a reaction) or writes a command's syntax (`/name`): those are the adapter's |

`TestPackageBoundaries` checks each package's imports (tests may reach further):

- only `cmd/claw` imports `kernel`;
- only `kernel`, `cmd/claw` and `setup` import `abilities`, `vm` or a chat adapter;
- only `kernel` imports a module;
- `contract` imports nothing of Claw's but `guard`, `provider` and `store`;
- a module imports only `contract`, `guard`, `provider`, `store`, `textutil`, `paths`, `settings` and `base/internal/*` (`base/system` also `secrets`);
- `loop`, `assist` and `ctx` import no module, no `abilities` and no `setup`.

The shipped files have their own tests in `assets_test.go` and `blocks/blocks_test.go` ([development.md](development.md#how-the-tests-are-organised)).

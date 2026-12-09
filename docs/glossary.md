# Glossary

The words BlockClaw's documents use, in plain terms, grouped by subject.

## In this page

- [Work: tasks, runs and workers](#work-tasks-runs-and-workers)
- [Chats](#chats)
- [Permission](#permission)
- [The parts of Claw](#the-parts-of-claw)
- [Skills, jobs and watches](#skills-jobs-and-watches)
- [Secrets](#secrets)
- [Files and folders](#files-and-folders)

## Work: tasks, runs and workers

**Task.** One piece of work: a message of yours that needs more than a quick answer, or a job's run. It has its own folder (`/home/claw/.claw/tasks/<id>`), one status message, limits on tokens, steps and time, and ends with a result. `/status` lists them.

**Run.** One execution of a scheduled job or watch: a task the jobs module starts, run like one from chat. A watch's check is not a run; only a change that needs a model starts one.

**Worker.** A helper a task starts with its `spawn` tool: a narrow brief, its own small context and token limit. It returns a short finding with sources. Workers never start workers.

**Lead.** The task that started workers. It merges their findings into the result. Only the lead may use a secret.

**Role.** What a task asks for instead of a model: `fast`, `default` or `smart`. `config.yaml` maps each role to models, tried in order.

## Chats

**Chat.** A place Claw posts, where work lives. The channel decides what one is: on Telegram a topic in a group with topics, or a chat without topics; on a channel with a single chat, a heading in it. It keeps its own summary, notes and files.

**Home chat.** The chat you last wrote in. A post that names no chat goes there.

**Named chat.** A chat for a kind of message that recurs: **Reminders**, **Digest**, **Jobs**, **Issues**, **Approvals** (Claw's questions about what the guard blocked), or one named after a watched source. Claw opens it the first time it posts there, and opens it again if you delete it. Where the channel cannot open chats (a Telegram chat without topics), such posts come to the home chat with the chat's name in bold on the first line.

## Permission

**The owner's words.** What you wrote for a task, stored when you sent it, and your replies to it, approvals included. Only your own words count: a forwarded message, a page the agent read or a skill the agent wrote never do. A job's prompt counts for its own runs: your job's, or one the classifier let Claw save on your words. Every check is against them. The code calls them *intent*.

**Check.** What every action that can change something or send something out goes through, in every task: the rules in `rules.yaml`, then the classifier, which judges it against your words. Every shell command and every call with a web address is checked too. Only plain reads are not. An allow must quote your words that back it, and Claw checks the quote is your own words, in a message or in an answer to Claw, and that what it quotes covers the call. When the classifier blocks, the agent may try once more, then states its plan, and Claw asks you about that plan in the **Approvals** chat; answer in your own words, and what your answer approves covers the steps the plan lists.

**Effect class.** What a tool does to the world: `read`, `local` (inside the workspace or an instance) or `external` (send, post, buy, change an account). A tool that declares none counts as `external`. `local` and `external` actions are checked; a `read` is checked only when it carries a web address.

**Protected.** The owner's: the agent cannot change it. The `protected` box, a protected ability, your jobs, your configuration. **Read-only** means the agent cannot act in it.

## The parts of Claw

**Module.** A part built into the kernel that keeps its own data and adds tools, commands and behaviour (it can hook into the kernel: hear when a task ends, run in the background). Unlike an ability it runs in the kernel, not in a box, so it is compiled in and reviewed with the kernel ([docs/building.md](building.md#module-or-ability)): `memory`, `reminders`, `jobs`, `library`, `issues`. Each is one tool for the agent, and names its skills (shipped in `etc/skills`), which every main task starts with while the module is on. `system`, the kernel's own state, is switched like one. Each can be switched off under `features` in `config.yaml`.

**Ability.** Something Claw can do, gained beside the kernel: a tool server (an MCP server, or programs run as tools) and its manifest (a block ships a protected one as `ability.yaml`), which says where it runs and what each tool may do. A block can give Claw new abilities, and Claw can gain one itself (`abilities.install`), from a manifest, a package, or a plugin that bundles servers and skills. A **protected ability** is root's: its manifest is in `/etc/claw/abilities`, it may name secrets, and its server runs in a box that allows them. Any other ability runs in a box and never holds a secret. The `claw` binary names none.

**Block.** A package from the repository: a folder in `blocks/` that ships parts together (abilities, a box or a step in one of Claw's boxes, skills, jobs, its documentation), installed with `sudo claw install <name>`. Installing the mail block gives Claw the mail ability; a block may also ship no ability at all, only skills and jobs.

**Box.** One Incus instance and everything installed in it, built from a recipe: `default` for the shell, `home` for changing the workspace itself, `protected` for the servers that hold a secret, and one for each block that brings its own. It reads the workspace, except other boxes' state, and writes only its own state (`state/<box>`, its work folder) and its share folder (`share/<box>`). Its `box.yaml` says what it is for and names its skills; the agent sees it as one tool, whose catalog lists its skills and tools.

**Instance.** An Incus container or virtual machine: a box's sandbox. It is disposable, and rebuilt from its recipe when it breaks.

## Skills, jobs and watches

**Skill.** A folder with a `SKILL.md`: instructions, optionally with scripts and reference files. The agent loads one when a task needs it. Yours are in `/etc/claw/skills`; those the agent installs, in `/var/lib/claw/skills`.

**Job.** A scheduled task, written as a YAML file: a name, a `schedule` and a `prompt`. Yours (the built-in ones, and the files in `/etc/claw/jobs`) the agent cannot change; it can change the ones it set up, though never a job's check or prompt from a run of that job. Its runs are judged against its prompt. `/jobs` lists them.

**Watch.** A job that looks for something until it happens (`until:`), usually with a `check:` the jobs module runs without a model.

## Secrets

**Secret.** A value, or a login (user name and password), sealed to this machine (its TPM, or its host key where it has none) with `sudo claw secret set <name>`. The agent never sees one: it writes a placeholder, `${secret:name}`, and Claw fills the value in only where a target allows. Never paste one into chat.

**Target.** Where a secret may be filled in: `gateway`, `channel:<name>`, `start:<ability>`, `owner` (a message to you, such as a link), or `tool:<ability.tool>`, optionally `at:<place>`. `claw secret help` lists them.

## Files and folders

**Workspace.** `/home/claw/.claw`, the agent's files: tasks, inbox, archive, the modules' folders, and each box's state and share folder. Instances see it at the same path.

**Owner folder.** A folder only root writes that the agent may read, never write: `/etc/claw/skills`, and each module's folder in `/etc/claw`, such as `/etc/claw/jobs`. `config.yaml`, `rules.yaml` and `litellm.yaml` are read the same way.

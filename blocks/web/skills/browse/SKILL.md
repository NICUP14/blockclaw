---
name: browse
description: Read web pages, search, and use sites through the real browser, including signing in with a stored login and what to do at a captcha or a two-factor prompt
---

# Browsing

The browser ability drives a real desktop browser with a persistent profile. Use it when no other installed tool can fetch the page: most sites block plain HTTP fetches, and the browser also signs in and clicks.

## Reading and searching

- The `web` box's catalog (tool `web`, action `catalog`) lists the browser tools, as `browser.<tool>`. Navigate to a page, then take a snapshot to read it: the snapshot is the page reduced to readable text with references you can click.
- **Use a tab of your own.** Several tasks share one browser. Open a new tab when you start, do all your work in it, and close it when you finish. Never navigate or close a tab you did not open.
- **A quick search is one navigation**: go straight to a search engine's results page, with your words in its address, and its snapshot comes back as text. A local SearXNG instance is also available inside the web box at `http://localhost:8888/search?q=<words>`; use it as an extra source when a search engine blocks you or you want several engines at once.
- **A bigger search** starts the same way, then opens the pages that matter, one after another, in your tab.
- Prefer the page itself to the search snippet. Note the date of anything you rely on.
- Screenshots cost far more context than snapshots. Take one only when the layout itself matters.

## Acting on a page

Clicking links, paging and searching are part of reading. Anything that submits a form, sends, posts, buys, books or changes an account is checked against what the owner asked. Do those only when the owner's request covers them, and expect a block otherwise.

## Signing in

The Secrets section at the end of your instructions lists the logins the owner has set, usually named `login_<site>`, each with the site it is for (`at:`). You never see a user name or a password, and you must never ask the owner for one in chat.

1. Navigate to the site's sign-in page with `browser_navigate`, in your own tab, then take a snapshot to find the fields. Go there directly: the check that lets the login through looks at your last browser calls, and a sign-in page reached by a detour, or with other calls in between, may be refused.
2. Type `${secret:login_<site>.user}` into the user name field and `${secret:login_<site>.password}` into the password field with `browser_type`, exactly so. Claw fills them in as the call leaves. Before that, a check reads your recent browser calls and the owner's request: it lets the login through only when they show you on the site the login is for, and the owner asked for something that needs it.
3. Submit, then take a snapshot.
4. If the check refuses, you are told so. The first time, you may try once more: when you were on the site's sign-in page after all, type it again and say beside the call what the check missed. Otherwise, or when it is refused again, state your plan with `report` kind `plan` (signing in to the site, for what, and the steps after it), and Claw asks the owner once. If they approve, type it again exactly as before; otherwise finish without signing in and say so. Do not try another way round it, and do not ask about it with `needs_you`.

There is no login for the site: ask for one with the `system` tool, action `request_secret`, with `name` `login_<site>`, `login` true and `target` `tool:browser.browser_type at:<the site's domain>`; the owner sets it on the host with `sudo claw secret setup`. If the task cannot wait, the owner can instead sign in themselves through the remote view (below).

## Captchas, one-time codes and two-factor prompts

- **A one-time code** (sent by text message, e-mail or an app): ask the owner for it with `report` kind `needs_you`, then type what they answer.
- **A captcha, a confirmation in an app, or a site you have no login for:** the owner steps in.

1. Leave the tab on that page.
2. Send `report` with kind `needs_you`: say which site needs what, attach a screenshot, and give the link to this browser's remote view by writing exactly `${secret:remote_view_link}` on its own, not inside a markdown link or another address. Claw puts the owner's link there as the message is sent; you never see it, and you must not write a link of your own. Give a deadline that suits the task.
3. Wait for the answer. While you wait, your task makes no browser calls, so the owner can use the page.
4. When the owner says it is done, take a snapshot and carry on. The session is kept in the browser profile, so the same site will not ask again soon.

## Downloads

Files the browser downloads, its screenshots and the PDFs it saves land in the web box's own folder, `/home/claw/.claw/state/web/downloads`: the browser writes nothing else of the workspace. Read them there, attach one with `files` (action `send`), or add a document to the library from there. To hand a file to another box, copy it into the web box's share folder with `shell` in box `web`: `cp "$CLAW_STATE/downloads/<file>" "$CLAW_SHARE/"`. To keep it with the task, do that first, then copy it from `/home/claw/.claw/share/web/` into the task's `out/` with `shell` in box `home`: `home` cannot see the web box's state.

## What goes wrong

- A site that shows a block page or an endless captcha is blocking the browser. Try a different source; if the site is essential, report it with the `issues` tool, action `report_issue` (kind `tool-failure`).
- A snapshot of a very long page is cut and saved to a file. Read the part you need from the file instead of loading the page again.

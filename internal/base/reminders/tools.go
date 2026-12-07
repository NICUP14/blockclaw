package reminders

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"blockclaw/internal/base/internal/toolcall"
	"blockclaw/internal/contract"
	"blockclaw/internal/guard"
	"blockclaw/internal/textutil"
)

// idProperty names a reminder by its number or by its text, so the owner's
// words ("the dentist one") work as well as the number list shows.
const idProperty = `"id":{"type":"integer","minimum":1,"description":"The reminder's number, as list shows it"},` +
	`"text":{"type":"string","description":"Or its text, or words of it, as list shows it"}`

func object(properties string, required ...string) json.RawMessage {
	names, _ := json.Marshal(required)
	return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(names) + `,"additionalProperties":false}`)
}

// Name implements contract.Builtin.
func (r *Reminders) Name() string { return Name }

// Description implements contract.Builtin.
func (r *Reminders) Description() string {
	return "The owner's reminders: set one for a time, list what is coming, mark one done, snooze or cancel it. They are said in chat when due."
}

// Tools implements contract.Builtin.
func (r *Reminders) Tools() []contract.Tool {
	return []contract.Tool{
		{Name: "add", Effect: guard.Local,
			Description: "Set a reminder. The answer repeats its time with its weekday. " +
				"Setting the same reminder for the same time twice does nothing.",
			Schema: object(`"text":{"type":"string","description":"What to remind of, as a short line the owner will read at that moment"},`+
				`"why":{"type":"string","description":"Why the owner needs it, said with it: what it leads up to or is for, such as \"the dentist is at 11:00\" or \"the invoice is due on Friday\""},`+
				`"at":{"type":"string","description":"When, in local time: 2026-12-04 09:00, or a date alone for the morning of that day"},`+
				`"repeat":{"type":"string","enum":["daily","weekly","monthly","yearly"],"description":"Repeat it from then on"},`+
				`"chat":{"type":"string","description":"The name of the chat to say it in; it is opened the first time. Defaults to Reminders"}`, "text", "why", "at")},
		{Name: "list", Effect: guard.Read,
			Description: "List the reminders due in the coming days, and those already said but not marked done.",
			Schema:      object(`"days":{"type":"integer","minimum":1,"maximum":366,"description":"How many days ahead to look; defaults to the days every task is shown"}`)},
		{Name: "done", Effect: guard.Local, Description: "Mark a reminder done.", Schema: object(idProperty)},
		{Name: "snooze", Effect: guard.Local,
			Description: "Move a reminder to later: by a number of minutes, or to a given time.",
			Schema: object(idProperty + `,"minutes":{"type":"integer","minimum":1,"description":"How many minutes from now"},` +
				`"until":{"type":"string","description":"Or a local time, such as 2026-12-05 09:00"}`)},
		{Name: "cancel", Effect: guard.Local, Description: "Cancel a reminder that is no longer wanted.", Schema: object(idProperty)},
		{Name: "reopen", Effect: guard.Local, Description: "Bring back a reminder that was marked done or cancelled.", Schema: object(idProperty)},
	}
}

// Call implements contract.Builtin.
func (r *Reminders) Call(ctx context.Context, tool string, args json.RawMessage) (contract.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result contract.Result
	var err error
	switch tool {
	case "add":
		result, err = r.add(ctx, args)
	case "list":
		result, err = toolcall.Result(r.list(args))
	case "done":
		result, err = r.setState(args, stateDone, "Marked done")
	case "cancel":
		result, err = r.setState(args, stateCancelled, "Cancelled")
	case "reopen":
		result, err = r.reopen(args)
	case "snooze":
		result, err = r.snooze(args)
	default:
		return contract.ErrorResult(fmt.Sprintf("reminders has no tool %q: its tools are add, list, done, snooze, cancel and reopen", tool)), nil
	}
	return result, err
}

// changed is a successful change together with the calls that undo it.
func changed(text string, reverse ...contract.Call) contract.Result {
	result := contract.TextResult(text)
	result.Reverse = reverse
	return result
}

// call writes down a call to one of this module's own tools.
func call(tool string, args map[string]any) contract.Call {
	encoded, _ := json.Marshal(args)
	return contract.Call{Tool: Name + "." + tool, Args: encoded}
}

// problem reports a mistake the model can correct.
func problem(format string, args ...any) (contract.Result, error) {
	return contract.ErrorResult(fmt.Sprintf(format, args...)), nil
}

// defaultChat is the chat a reminder is said in when add names none.
const defaultChat = "Reminders"

func (r *Reminders) add(ctx context.Context, raw json.RawMessage) (contract.Result, error) {
	var args struct {
		Text   string `json:"text"`
		Why    string `json:"why"`
		At     string `json:"at"`
		Repeat string `json:"repeat"`
		Chat   string `json:"chat"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return problem("%v", err)
	}
	text := textutil.Flatten(args.Text)
	if !textutil.HasWords(text) {
		return problem("text holds no words: say what to remind of")
	}
	why := textutil.Flatten(args.Why)
	if !textutil.HasWords(why) {
		return problem("why holds no words: say why the owner needs this reminder, such as the appointment or deadline it leads up to")
	}
	if most := r.limits().TextChars; utf8.RuneCountInString(text) > most || utf8.RuneCountInString(why) > most {
		return problem("text or why is longer than %d characters: each is one short line", most)
	}
	at, err := r.parseTime(args.At)
	if err != nil {
		return problem("%v", err)
	}
	now := r.now()
	if at.Before(now.Add(-time.Minute)) {
		return problem("%s is in the past (it is now %s); give a time to come", r.format(at), r.format(now))
	}
	if _, known := repeats[args.Repeat]; args.Repeat != "" && !known {
		return problem("repeat %q must be daily, weekly, monthly or yearly", args.Repeat)
	}
	chat := strings.TrimSpace(args.Chat)
	if chat == "" {
		chat = defaultChat
	}

	existing, err := r.query("state IN (?, ?) AND at = ?", statePending, stateSent, at.Unix())
	if err != nil {
		return contract.Result{}, err
	}
	for _, item := range existing {
		if sameText(item.Text, text) {
			return contract.TextResult(fmt.Sprintf("Already set: %s", r.describe(item))), nil
		}
	}

	inserted, err := r.db.Exec("INSERT INTO reminders (text, why, at, anchor, repeat, space, state, created) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		text, why, at.Unix(), at.Unix(), args.Repeat, chat, statePending, now.Unix())
	if err != nil {
		return contract.Result{}, err
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		return contract.Result{}, err
	}
	item, err := r.get(id)
	if err != nil {
		return contract.Result{}, err
	}
	return changed("Reminder set: "+r.describe(item), call("cancel", map[string]any{"id": id})), nil
}

func (r *Reminders) list(raw json.RawMessage) (string, error) {
	var args struct {
		Days int `json:"days"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return "", err
	}
	days := args.Days
	if days <= 0 {
		days = r.limits().Ahead.Tasks
	}
	items, err := r.open(r.now().AddDate(0, 0, days))
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return fmt.Sprintf("No reminders in the next %d days.", days), nil
	}
	lines := make([]string, len(items))
	for i, item := range items {
		lines[i] = "- " + r.describe(item)
	}
	return strings.Join(lines, "\n"), nil
}

// target finds the reminder a call names, by its number or by its text,
// among the reminders in the given states.
func (r *Reminders) target(raw json.RawMessage, states ...string) (reminder, *contract.Result, error) {
	var args struct {
		ID   int64  `json:"id"`
		Text string `json:"text"`
	}
	refuse := func(format string, a ...any) (reminder, *contract.Result, error) {
		result := contract.ErrorResult(fmt.Sprintf(format, a...))
		return reminder{}, &result, nil
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return refuse("%v", err)
	}
	if args.ID > 0 {
		item, err := r.get(args.ID)
		if err == errNoSuchReminder {
			return refuse("there is no reminder #%d; list shows the current ones", args.ID)
		}
		return item, nil, err
	}
	words := textutil.Fold(textutil.Flatten(args.Text))
	if !textutil.HasWords(words) {
		return refuse("name the reminder: its number or its text, as list shows it")
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(states)), ", ")
	candidates := make([]any, len(states))
	for i, state := range states {
		candidates[i] = state
	}
	items, err := r.query("state IN ("+marks+")", candidates...)
	if err != nil {
		return reminder{}, nil, err
	}
	var found []reminder
	for _, item := range items {
		folded := textutil.Fold(textutil.Flatten(item.Text))
		if folded == words {
			return item, nil, nil
		}
		if strings.Contains(folded, words) {
			found = append(found, item)
		}
	}
	switch len(found) {
	case 0:
		return refuse("no reminder says %q; list shows the current ones", args.Text)
	case 1:
		return found[0], nil, nil
	}
	lines := make([]string, len(found))
	for i, item := range found {
		lines[i] = "- " + r.describe(item)
	}
	return refuse("%d reminders say %q; name one by its number:\n%s", len(found), args.Text, strings.Join(lines, "\n"))
}

func (r *Reminders) setState(raw json.RawMessage, state, verb string) (contract.Result, error) {
	item, refused, err := r.target(raw, statePending, stateSent)
	if refused != nil || err != nil {
		return orEmpty(refused), err
	}
	if item.State == state {
		return contract.TextResult(fmt.Sprintf("#%d is already %s.", item.ID, state)), nil
	}
	if _, err := r.db.Exec("UPDATE reminders SET state = ? WHERE id = ?", state, item.ID); err != nil {
		return contract.Result{}, err
	}
	// Described as it is now; Undo puts back the state it had.
	now := item
	now.State = state
	return changed(fmt.Sprintf("%s: %s", verb, r.describe(now)), r.restoreCall(item)), nil
}

func (r *Reminders) reopen(raw json.RawMessage) (contract.Result, error) {
	item, refused, err := r.target(raw, stateDone, stateCancelled)
	if refused != nil || err != nil {
		return orEmpty(refused), err
	}
	if item.State == statePending || item.State == stateSent {
		return contract.TextResult(fmt.Sprintf("#%d is still open.", item.ID)), nil
	}
	// A reopened reminder whose time has passed is said again at once.
	if _, err := r.db.Exec("UPDATE reminders SET state = ?, sent_at = 0, nudged = 0 WHERE id = ?", statePending, item.ID); err != nil {
		return contract.Result{}, err
	}
	reverse := "done"
	if item.State == stateCancelled {
		reverse = "cancel"
	}
	return changed("Reopened: "+r.describe(item), call(reverse, map[string]any{"id": item.ID})), nil
}

func (r *Reminders) snooze(raw json.RawMessage) (contract.Result, error) {
	var args struct {
		ID      int64  `json:"id"`
		Text    string `json:"text"`
		Minutes int    `json:"minutes"`
		Until   string `json:"until"`
	}
	if err := toolcall.Decode(raw, &args); err != nil {
		return problem("%v", err)
	}
	item, refused, err := r.target(raw, statePending, stateSent)
	if refused != nil || err != nil {
		return orEmpty(refused), err
	}
	now := r.now()
	var at time.Time
	switch {
	case args.Until != "":
		if at, err = r.parseTime(args.Until); err != nil {
			return problem("%v", err)
		}
	case args.Minutes > 0:
		at = now.Add(time.Duration(args.Minutes) * time.Minute)
	default:
		return problem("say how long: minutes, or until a time")
	}
	// A time that has passed is allowed: the reminder is then due at once.
	// That is also how undoing a snooze puts a reminder back.
	if _, err := r.db.Exec("UPDATE reminders SET at = ?, state = ?, sent_at = 0, nudged = 0 WHERE id = ?",
		at.Unix(), statePending, item.ID); err != nil {
		return contract.Result{}, err
	}
	before := item
	item.At, item.State = at, statePending
	verb := "Snoozed"
	if !at.After(now) {
		verb = "Due again now"
	}
	return changed(verb+": "+r.describe(item), r.restoreCall(before)), nil
}

// restoreCall is the call that puts a reminder back the way it is now.
func (r *Reminders) restoreCall(item reminder) contract.Call {
	switch item.State {
	case stateDone:
		return call("done", map[string]any{"id": item.ID})
	case stateCancelled:
		return call("cancel", map[string]any{"id": item.ID})
	}
	return call("snooze", map[string]any{"id": item.ID, "until": r.machineTime(item.At)})
}

func orEmpty(result *contract.Result) contract.Result {
	if result == nil {
		return contract.Result{}
	}
	return *result
}

// --- saying reminders -------------------------------------------------------

// announcement is one message the module wants said.
type announcement struct {
	// id is handed back to announced once it was said.
	id      string
	chat    string
	text    string
	replies []string
}

// due returns the reminders whose time has come, and those said an hour ago
// without an answer, once.
func (r *Reminders) due(now time.Time) ([]announcement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	due, err := r.query("state = ? AND at <= ?", statePending, now.Unix())
	if err != nil {
		return nil, err
	}
	limits := r.limits().Say
	unanswered, err := r.query("state = ? AND nudged = 0 AND sent_at > 0 AND sent_at <= ?", stateSent, now.Add(-limits.AgainAfter).Unix())
	if err != nil {
		return nil, err
	}

	var announcements []announcement
	for _, item := range due {
		text := fmt.Sprintf("⏰ **%s**%s\n%s", item.Text, whyLine(item), r.format(item.At))
		if now.Sub(item.At) > limits.LateAfter {
			text = fmt.Sprintf("⏰ **%s**%s\nThis was due %s; I could not say it then.", item.Text, whyLine(item), r.format(item.At))
		}
		announcements = append(announcements, r.announcement("due:", item, text))
	}
	for _, item := range unanswered {
		announcements = append(announcements, r.announcement("again:", item,
			fmt.Sprintf("⏰ Still open: **%s**%s\n%s", item.Text, whyLine(item), r.format(item.At))))
	}
	return announcements, nil
}

// whyLine is the reminder's reason on a line of its own, or nothing for a
// reminder set before reasons were asked for.
func whyLine(item reminder) string {
	if item.Why == "" {
		return ""
	}
	return "\n" + item.Why
}

// announcement is a reminder said with the replies the owner most often
// gives it. A press is the owner's reply to the reminder, which the quick
// pass acts on like one they typed.
func (r *Reminders) announcement(prefix string, item reminder, text string) announcement {
	return announcement{
		id: fmt.Sprintf("%s%d", prefix, item.ID), chat: item.Chat, text: text,
		replies: []string{"Done", laterLabel(r.limits().Later), "Tomorrow"},
	}
}

// announced records that an announcement was said, so it is not said
// again. A repeating reminder that was said is followed by its next
// occurrence, as a reminder of its own, once: said again after a snooze or
// a reopen, it already has its successor, and the series stays one.
func (r *Reminders) announced(id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var number int64
	switch {
	case strings.HasPrefix(id, "due:"):
		if _, err := fmt.Sscan(strings.TrimPrefix(id, "due:"), &number); err != nil {
			return fmt.Errorf("unknown announcement %q", id)
		}
		item, err := r.get(number)
		if err != nil {
			return err
		}
		if _, err := r.db.Exec("UPDATE reminders SET state = ?, sent_at = ? WHERE id = ? AND state = ?",
			stateSent, at.Unix(), number, statePending); err != nil {
			return err
		}
		if item.Repeat == "" || item.Followed {
			return nil
		}
		// After its own time and now: a snoozed occurrence never moves
		// the series, which is counted from its anchor.
		next := r.nextOccurrence(item.Anchor, item.Repeat, maxTime(item.At, at))
		tx, err := r.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec("INSERT INTO reminders (text, why, at, anchor, repeat, space, state, created) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			item.Text, item.Why, next.Unix(), item.Anchor.Unix(), item.Repeat, item.Chat, statePending, at.Unix()); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE reminders SET followed = 1 WHERE id = ?", number); err != nil {
			return err
		}
		return tx.Commit()
	case strings.HasPrefix(id, "again:"):
		if _, err := fmt.Sscan(strings.TrimPrefix(id, "again:"), &number); err != nil {
			return fmt.Errorf("unknown announcement %q", id)
		}
		_, err := r.db.Exec("UPDATE reminders SET nudged = 1 WHERE id = ?", number)
		return err
	}
	return fmt.Errorf("unknown announcement %q", id)
}

// Context implements contract.Contextual: every task knows the reminders of
// the coming week and the ones still open, wherever it runs.
func (r *Reminders) Context(_ context.Context, now time.Time, _ string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	items, err := r.open(now.AddDate(0, 0, r.limits().Ahead.Tasks))
	if err != nil || len(items) == 0 {
		return ""
	}
	lines := []string{fmt.Sprintf("# Reminders (now %s)", r.format(now))}
	for _, item := range items {
		lines = append(lines, "- "+r.describe(item))
	}
	return strings.Join(lines, "\n")
}

// overview is the answer to /reminders.
func (r *Reminders) overview(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	days := r.limits().Ahead.Overview
	items, err := r.open(now.AddDate(0, 0, days))
	if err != nil {
		return "The reminders could not be read: " + err.Error()
	}
	later, _ := r.query("state = ? AND at > ?", statePending, now.AddDate(0, 0, days).Unix())
	if len(items) == 0 && len(later) == 0 {
		return "No reminders are set."
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].At.Before(items[j].At) })
	var text strings.Builder
	fmt.Fprintf(&text, "**Reminders**, the next %d days:\n", days)
	for _, item := range items {
		text.WriteString("- " + r.describe(item) + "\n")
	}
	if len(later) > 0 {
		fmt.Fprintf(&text, "and %d later.\n", len(later))
	}
	return strings.TrimSpace(text.String())
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

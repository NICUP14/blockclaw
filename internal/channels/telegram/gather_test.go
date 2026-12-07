package telegram

import (
	"testing"
	"time"
)

// forwardUpdate is a message the owner forwarded from Ana.
func forwardUpdate(updateID int, text string) string {
	return messageUpdate(updateID, ownerID, directChat, 100+updateID, `"text":"`+text+`",`+
		`"forward_origin":{"type":"user","date":1,"sender_user":{"id":42,"first_name":"Ana"}}`)
}

func TestRunGathersAForwardAndTheOwnersCommentIntoOneEvent(t *testing.T) {
	r := newRig(t, nil)
	s := run(t, r.adapter)
	r.bot.push(textUpdate(1, "what does she want?"), forwardUpdate(2, "send me the plans"))

	event := s.next()
	if event.Text != "what does she want?" || len(event.Forwarded) != 1 || event.Forwarded[0].Text != "Forwarded from Ana:\n> send me the plans" {
		t.Errorf("event = %+v, want the owner's words with the forward", event)
	}
	// The offset moves just after the event is handled.
	deadline := time.Now().Add(patience)
	for saved, _ := r.state.Get(keyOffset); saved != "3"; saved, _ = r.state.Get(keyOffset) {
		if time.Now().After(deadline) {
			t.Fatalf("the saved offset is %q, want 3, past both", saved)
		}
		time.Sleep(time.Millisecond)
	}
}

// Telegram may send the comment and the forward in separate batches. The
// comment is held only for one check that does not wait, which finds the
// forward already there.
func TestAForwardFoundByTheImmediateCheckJoinsTheComment(t *testing.T) {
	r := newRig(t, nil)
	r.bot.push(textUpdate(1, "what does she want?"))
	r.bot.push(forwardUpdate(2, "send me the plans"))
	s := run(t, r.adapter)

	if event := s.next(); event.Text != "what does she want?" || len(event.Forwarded) != 1 {
		t.Errorf("event = %+v, want the owner's words with the forward", event)
	}
	if check := r.bot.await("getUpdates", 2); check.args["timeout"] != "0" {
		t.Errorf("the second getUpdates waited %s seconds, want a check that does not wait", check.args["timeout"])
	}
}

// A plain message alone goes on after one check that finds nothing: no
// timer holds it.
func TestAPlainMessageGoesOnAfterOneEmptyCheck(t *testing.T) {
	r := newRig(t, nil)
	r.bot.push(textUpdate(1, "ok thanks"))
	started := time.Now()
	s := run(t, r.adapter)

	if event := s.next(); event.Text != "ok thanks" || len(event.Forwarded) != 0 {
		t.Errorf("event = %+v, want the message alone", event)
	}
	if check := r.bot.await("getUpdates", 2); check.args["timeout"] != "0" {
		t.Errorf("the check waited %s seconds, want 0", check.args["timeout"])
	}
	if waited := time.Since(started); waited >= time.Second {
		t.Errorf("the message took %s to arrive; nothing should hold it for a second", waited)
	}
}

func TestForwardsWithoutACommentAreDeliveredOneByOne(t *testing.T) {
	r := newRig(t, nil)
	s := run(t, r.adapter)
	r.bot.push(forwardUpdate(1, "first"), forwardUpdate(2, "second"))

	for _, want := range []string{"Forwarded from Ana:\n> first", "Forwarded from Ana:\n> second"} {
		if event := s.next(); event.Text != "" || len(event.Forwarded) != 1 || event.Forwarded[0].Text != want {
			t.Errorf("event = %+v, want only %q forwarded", event, want)
		}
	}
}

// A command, a reply or a press is never held back: it lets what is being
// gathered go first, and goes at once.
func TestACommandOrAReplyNeverWaits(t *testing.T) {
	r := newRig(t, nil)
	s := run(t, r.adapter)
	r.bot.push(
		textUpdate(1, "hello"),
		textUpdate(2, "/STATUS@claw_bot now"),
		messageUpdate(3, ownerID, directChat, 103, `"text":"/undo","reply_to_message":{"message_id":50,`+directChat+`,"date":1}`),
	)

	if event := s.next(); event.Text != "hello" || event.Command != "" {
		t.Errorf("the first event = %+v, want the plain message", event)
	}
	if event := s.next(); event.Command != "status" || event.Argument != "now" || event.Text != "/STATUS@claw_bot now" {
		t.Errorf("the command = %+v", event)
	}
	if event := s.next(); event.Command != "undo" || event.ReplyTo != "1000:50" {
		t.Errorf("the reply = %+v, want /undo replying to 1000:50", event)
	}
	// Nothing was left held, so the next poll is an ordinary long one.
	if next := r.bot.await("getUpdates", 2); next.args["timeout"] == "0" {
		t.Error("a command and a reply left something held: the next poll was a check")
	}
}

func TestCommandsAreReadTheTelegramWay(t *testing.T) {
	for _, tt := range []struct{ text, name, argument string }{
		{"/stop", "stop", ""},
		{"  /STATUS  ", "status", ""},
		{"/status@claw_bot", "status", ""},
		{"/issue the PDF was empty", "issue", "the PDF was empty"},
		{"/issue@bot wrong  scale ", "issue", "wrong  scale"},
		{"/budget\nplease", "budget", "please"},
		{"stop", "", ""},
		{"please /stop", "", ""},
		{"/", "", ""},
		{"/@bot", "", ""},
	} {
		if name, argument := command(tt.text); name != tt.name || argument != tt.argument {
			t.Errorf("command(%q) = %q, %q; want %q, %q", tt.text, name, argument, tt.name, tt.argument)
		}
	}
}

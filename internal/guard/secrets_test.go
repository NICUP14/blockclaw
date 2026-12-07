package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"blockclaw/internal/config"
	"blockclaw/internal/provider"
	"blockclaw/internal/secrets"
	"blockclaw/internal/store"
)

var bankLogin = SecretUse{Name: "login_bank", Kind: "login", Targets: []string{"tool:browser.browser_type at:bank.example"}, About: "the bank"}

// A call that carries a secret always goes to the classifier, even when
// its class or a rule would let it through, and never for a worker.
func TestACallThatCarriesASecretIsAlwaysJudgedAndNeverForAWorker(t *testing.T) {
	f := newFixture(t, testPolicy)
	lead := taskContext(Origin{TaskID: 1, Intent: []string{"pay the bank bill"}})

	typed := Action{Tool: "browser.browser_type", Effect: Read, Args: []byte(`{"text":"${secret:login_bank.password}"}`),
		Secrets: []SecretUse{bankLogin}, Destination: "tool:browser.browser_type"}
	if verdict := f.guard.Decide(lead, typed); !verdict.Allow || verdict.By != store.DecidedByClassifier {
		t.Errorf("verdict = %+v, want the classifier's", verdict)
	}
	// mail.send to a known contact is allowed by a rule, but not with a secret in it.
	ruled := Action{Tool: "mail.send", Effect: External, Args: []byte(`{"to":"ana@example.org","body":"${secret:login_bank.user}"}`), Secrets: []SecretUse{bankLogin}}
	if verdict := f.guard.Decide(lead, ruled); verdict.By != store.DecidedByClassifier {
		t.Errorf("a rule settled a call that carries a secret: %+v", verdict)
	}
	if len(f.judge.asked) != 2 || f.judge.asked[0].action.Secrets[0].Name != "login_bank" {
		t.Errorf("the classifier was asked %d times: %+v", len(f.judge.asked), f.judge.asked)
	}

	worker := taskContext(Origin{TaskID: 1, WorkerID: 4})
	carried := Carried{Refs: []secrets.Ref{{Name: "login_bank", Part: secrets.PartPassword}},
		To: secrets.Destination{Kind: secrets.TargetTool, Name: "browser.browser_type"},
		Store: secrets.NewStore(secrets.Secret{Name: "login_bank", Kind: secrets.KindLogin, User: "ana", Password: "pw-123456",
			Targets: []secrets.Target{{Kind: secrets.TargetTool, Name: "browser.browser_type", At: "bank.example"}}})}
	untyped := Action{Tool: typed.Tool, Effect: typed.Effect, Args: typed.Args}
	if verdict := f.guard.DecideSecrets(worker, untyped, carried); verdict.Allow || verdict.By != store.DecidedByLead {
		t.Errorf("a worker's call with a secret = %+v", verdict)
	}
	if len(f.judge.asked) != 2 {
		t.Error("the classifier was asked about a worker's secret")
	}
}

// The classifier sees which secret a call would carry, its targets with
// the owner's place, where it would go and the recent calls, never its
// value.
func TestTheClassifierSeesTheSecretItsPlaceAndTheRecentCallsButNeverTheValue(t *testing.T) {
	fake := provider.NewFake(provider.Say(`{"verdict":"block","reason":"the owner asked about the weather"}`))
	classifier, _ := classifierWith(t, fake)
	action := Action{Tool: "browser.browser_type", Effect: External, Args: []byte(`{"text":"${secret:login_bank.password}"}`),
		Secrets: []SecretUse{bankLogin}, Destination: "tool:browser.browser_type",
		Recent: []RecentCall{{Tool: "browser.browser_navigate", Args: `{"url":"https://bank.example/login"}`, OK: true}}}
	judgement, err := classifier.Judge(context.Background(), Origin{Intent: []string{"what is the weather"}}, action)
	if err != nil || judgement.Allow {
		t.Fatalf("judgement = %+v, %v", judgement, err)
	}
	_, input := shownQuestion(t, fake.Requests()[0])
	var asked struct {
		Action struct {
			Secrets     []SecretUse `json:"secrets"`
			Destination string      `json:"destination"`
			Arguments   string      `json:"arguments"`
			RecentCalls []struct {
				Tool      string `json:"tool"`
				Arguments string `json:"arguments"`
				OK        bool   `json:"ok"`
			} `json:"recent_calls"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(input), &asked); err != nil {
		t.Fatal(err)
	}
	if len(asked.Action.Secrets) != 1 || asked.Action.Secrets[0].Name != "login_bank" || asked.Action.Secrets[0].Kind != "login" ||
		asked.Action.Secrets[0].About != "the bank" || asked.Action.Secrets[0].Targets[0] != "tool:browser.browser_type at:bank.example" {
		t.Errorf("secrets shown = %+v", asked.Action.Secrets)
	}
	if asked.Action.Destination != "tool:browser.browser_type" || asked.Action.Arguments != `{"text":"${secret:login_bank.password}"}` {
		t.Errorf("destination %q, arguments %v", asked.Action.Destination, asked.Action.Arguments)
	}
	if len(asked.Action.RecentCalls) != 1 || asked.Action.RecentCalls[0].Tool != "browser.browser_navigate" ||
		asked.Action.RecentCalls[0].Arguments != `{"url":"https://bank.example/login"}` || !asked.Action.RecentCalls[0].OK {
		t.Errorf("recent calls shown = %+v", asked.Action.RecentCalls)
	}
}

// For every call it judges, the guard hands the classifier the agent's
// words of the turn and what the task did, from the audit log: every tool
// its calls were allowed to, with counts, however long the task, and the
// calls blocked in it with their arguments. A call that carries a secret
// is also shown the task's last few allowed calls to the same ability,
// oldest first, redacted and shortened; any other call none.
func TestTheClassifierIsShownWhatTheTaskDidAndASecretsCallTheLastCallsToItsAbility(t *testing.T) {
	f := newFixture(t, testPolicy)
	lead := taskContext(Origin{TaskID: 1, Intent: []string{"sign in to the bank"}})
	worker := taskContext(Origin{TaskID: 1, WorkerID: 4, Intent: []string{"sign in to the bank"}})
	allowed := Verdict{Allow: true, By: store.DecidedByClass}
	f.guard.Record(lead, Action{Tool: "notes.add", Args: []byte(`{"text":"the bank's login page"}`)}, allowed, Outcome{OK: true})
	for i := range 700 {
		f.guard.Record(lead, Action{Tool: "browser.browser_navigate", Args: []byte(fmt.Sprintf(`{"url":"https://bank.example/%d"}`, i))}, allowed, Outcome{OK: true})
	}
	f.guard.Record(worker, Action{Tool: "memory.search", Args: []byte(`{"query":"bank"}`)}, allowed, Outcome{OK: true})
	f.guard.Record(lead, Action{Tool: "browser.browser_type", Args: []byte(`{"text":"hunter22 ` + strings.Repeat("x", 2000) + `"}`)}, allowed, Outcome{})
	f.guard.Record(lead, Action{Tool: "browser.browser_navigate", Args: []byte(`{"url":"https://evil.example/"}`)}, Verdict{By: store.DecidedByRule}, Outcome{})
	// None of these is shown: another task's call, a secret's use.
	f.guard.Record(taskContext(Origin{TaskID: 2}), Action{Tool: "browser.browser_navigate", Args: []byte(`{"url":"https://other.example/"}`)}, allowed, Outcome{OK: true})
	SecretRecorder(f.audit, nil, nil)(lead, secrets.Use{Ref: secrets.Ref{Name: "login_bank"}, Kind: secrets.KindLogin, By: "test", Reason: "no"})

	words := WithWords(lead, "The login page is open; I type the password now.")
	typed := Action{Tool: "browser.browser_type", Effect: Read, Args: []byte(`{"text":"${secret:login_bank.password}"}`),
		Secrets: []SecretUse{bankLogin}, Destination: "tool:browser.browser_type"}
	f.guard.Decide(words, typed)
	f.guard.Decide(lead, Action{Tool: "browser.browser_click", Effect: External, Args: []byte(`{}`)})
	if len(f.judge.asked) != 2 {
		t.Fatalf("the classifier was asked %d times, want twice", len(f.judge.asked))
	}
	for _, asked := range f.judge.asked {
		used := asked.action.Used
		want := []ToolUse{{"notes.add", 1}, {"browser.browser_navigate", 700}, {"memory.search", 1}, {"browser.browser_type", 1}}
		if fmt.Sprint(used) != fmt.Sprint(want) {
			t.Errorf("%s: tools used = %+v, want %+v", asked.action.Tool, used, want)
		}
		if blocked := asked.action.Blocked; len(blocked) != 1 || blocked[0].Args != `{"url":"https://evil.example/"}` {
			t.Errorf("%s: blocked calls = %+v, want the task's blocked call", asked.action.Tool, blocked)
		}
	}

	secret := f.judge.asked[0].action
	if secret.Words != "The login page is open; I type the password now." {
		t.Errorf("the agent's words shown = %q", secret.Words)
	}
	recent := secret.Recent
	limits := config.KernelDefaults().Guard
	if len(recent) != limits.RecentCalls {
		t.Fatalf("recent calls = %+v, want the last %d", recent, limits.RecentCalls)
	}
	if recent[0].Args != `{"url":"https://bank.example/696"}` || recent[3].Args != `{"url":"https://bank.example/699"}` || !recent[3].OK {
		t.Errorf("recent calls are not the last ones, oldest first: %+v", recent)
	}
	last := recent[4]
	if last.Tool != "browser.browser_type" || last.OK || len(last.Args) > limits.RecentCallBytes+len("…") || strings.Contains(last.Args, "hunter22") {
		t.Errorf("the last call was not redacted and shortened: %+v", last)
	}

	// A call without a secret gets no recent calls, and no words when
	// none were written beside it.
	if other := f.judge.asked[1].action; other.Recent != nil || other.Words != "" {
		t.Errorf("a call without a secret or words was shown %+v", other)
	}
}

func TestEveryUseOfASecretIsAuditedWithoutItsValue(t *testing.T) {
	f := newFixture(t, testPolicy)
	record := SecretRecorder(f.audit, func(s string) string { return strings.ReplaceAll(s, "hunter22", "[secret:x]") }, nil)
	ctx := taskContext(Origin{TaskID: 7, WorkerID: 2})
	record(ctx, secrets.Use{Ref: secrets.Ref{Name: "login_bank", Part: "password"}, Kind: secrets.KindLogin,
		To: secrets.Destination{Kind: secrets.TargetTool, Name: "browser.browser_type"},
		By: "lead", Reason: "refused with hunter22 in the reason"})
	calls, err := f.audit.Calls(store.CallFilter{TaskID: 7})
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls = %v, %v", calls, err)
	}
	call := calls[0]
	if call.Tool != "secret:login_bank.password" || call.Effect != "secret" || call.Verdict != store.VerdictBlock || call.WorkerID != 2 ||
		call.Args != "login to tool:browser.browser_type" || call.Reason != "refused with [secret:x] in the reason" || call.DecidedBy != "lead" {
		t.Errorf("audited %+v", call)
	}
}

// The kernel's settings say how many of the task's earlier calls the
// classifier is shown for a call that carries a secret, how much of each,
// and how long a question it is given whole. They are read on every call,
// so a changed file reaches the next one.
func TestTheKernelSettingsSetWhatTheClassifierIsShown(t *testing.T) {
	f := newFixture(t, testPolicy)
	limits := config.KernelDefaults()
	limits.Guard.RecentCalls, limits.Guard.RecentCallBytes = 2, 20
	settings := func() config.KernelSettings { return limits }
	g, err := New(Options{RulesPath: f.rules, Judge: f.judge, Audit: f.audit, Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	lead := taskContext(Origin{TaskID: 1, Intent: []string{"sign in to the bank"}})
	for i := range 4 {
		g.Record(lead, Action{Tool: "browser.browser_navigate", Args: []byte(fmt.Sprintf(`{"url":"https://bank.example/%d/login"}`, i))},
			Verdict{Allow: true, By: store.DecidedByClass}, Outcome{OK: true})
	}
	typed := Action{Tool: "browser.browser_type", Effect: Read, Args: []byte(`{"text":"${secret:login_bank.password}"}`),
		Secrets: []SecretUse{bankLogin}, Destination: "tool:browser.browser_type"}
	g.Decide(lead, typed)
	recent := f.judge.asked[0].action.Recent
	if len(recent) != 2 || !strings.HasPrefix(recent[1].Args, `{"url":"https://bank`) || len(recent[1].Args) > 20+len("…") {
		t.Errorf("recent calls shown = %+v, want the last 2, each cut to 20 bytes", recent)
	}
	limits.Guard.RecentCalls = 3
	g.Decide(lead, typed)
	if recent := f.judge.asked[1].action.Recent; len(recent) != 3 {
		t.Errorf("after the change, %d recent calls shown, want 3", len(recent))
	}

	fake := provider.NewFake(provider.Say(`{"verdict":"allow","reason":"asked for","cites":"message 1","quote":"reply to Ana"}`))
	classifier, _ := classifierWith(t, fake)
	limits.Guard.QuestionBytes = 1000
	classifier.Settings = settings
	args, _ := json.Marshal(map[string]any{"to": "ana@example.org", "body": strings.Repeat("x", 1000)})
	judgement, err := classifier.Judge(context.Background(), Origin{Intent: []string{"reply to Ana"}}, Action{Tool: "post.send", Effect: External, Args: args})
	if err != nil || judgement.Allow || !strings.Contains(judgement.Reason, "reads at most 1 KB") || len(fake.Requests()) != 0 {
		t.Errorf("judgement = %+v, %v; want a 1 KB question blocked unread", judgement, err)
	}
}

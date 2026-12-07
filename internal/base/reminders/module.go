package reminders

import (
	"context"
	"path/filepath"
	"time"

	"blockclaw/internal/contract"
	"blockclaw/internal/settings"
)

// Name is the module's name in the catalog and in config.yaml.
const Name = "reminders"

// Module plugs the reminders module into the kernel.
var Module = contract.Module{Name: Name, Open: open, Commands: []string{Name}, Guide: guide}

// open opens the reminders in the module's folder. They are the owner's own
// data, not an index: a broken file stops the module rather than being
// thrown away.
func open(host contract.Host) (contract.Builtin, error) {
	r, err := Open(filepath.Join(host.Dir(), "reminders.db"), Options{Now: host.Now})
	if err != nil {
		return nil, err
	}
	r.host = host
	r.config = settings.Open(filepath.Join(host.EtcDir(), settings.FileName), Defaults(), host.Logger())
	return r, nil
}

// Run implements contract.Runner: it says reminders as they fall due,
// looking every say.every (read afresh each time, so a change applies
// from the next look).
func (r *Reminders) Run(ctx context.Context) error {
	for {
		if err := r.sayDue(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(r.limits().Say.Every):
		}
	}
}

// sayDue says everything that is due now. What could not be posted is not
// marked as said, so it is tried again next time. An error means the
// reminders cannot be read, which the kernel files and retries.
func (r *Reminders) sayDue(ctx context.Context) error {
	now := r.now()
	due, err := r.due(now)
	if err != nil {
		return err
	}
	for _, item := range due {
		message := contract.Message{Chat: item.chat, Text: item.text, Level: contract.LevelUrgent, Replies: item.replies}
		if err := r.host.Post(ctx, message); err != nil {
			r.host.Logger().Warn("a reminder could not be said", "error", err)
			continue
		}
		if err := r.announced(item.id, now); err != nil {
			return err
		}
	}
	return nil
}

// Commands implements contract.Commander.
func (r *Reminders) Commands() []contract.Command {
	return []contract.Command{{
		Name: "reminders", Chat: true, Help: "the reminders of the coming month",
		Run: func(context.Context, contract.CommandRequest) (string, error) { return r.overview(r.now()), nil },
	}}
}

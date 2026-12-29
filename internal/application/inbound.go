package application

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// CommandChannelPaired is the command type of the audit record of a peer
// that answered a pairing challenge. No client can send it.
const CommandChannelPaired = "channels.paired"

// MaxUpdateAge is how old a message may be when a channel takes it. An
// older one was sent while nobody listened, and is not turned into a task
// days later.
func MaxUpdateAge() time.Duration { return 24 * time.Hour }

// channelRef names the channel an actor acts through, and the pairing
// generation its peer was verified under.
type channelRef struct {
	id      domain.ChannelID
	name    string
	pairing int64
}

// check refuses a command of a channel that is no longer what it was when
// its update was judged: removed, paused, or paired again. It passes for
// an actor without a channel.
func (r channelRef) check(ctx context.Context, tx ReadTx, ws domain.WorkspaceID) error {
	if r.id.IsZero() {
		return nil
	}
	stored, err := tx.Channel(ctx, ws, r.id)
	if errors.Is(err, ErrNotFound) {
		return errForbidden("the channel was removed")
	}
	if err != nil {
		return err
	}
	if stored.Channel.Record().Paused || stored.State.Pairing.Status != domain.PairingDone || stored.State.Pairing.Generation != r.pairing {
		return errForbidden("the channel is paused or was paired again")
	}
	return nil
}

// ChannelInbound is one update a channel's adapter received, as the
// runner hands it to the command layer. The runner holds the channel's
// key, so it opens the reference of an action; everything else about the
// update is judged here.
type ChannelInbound struct {
	Workspace domain.WorkspaceID
	Channel   domain.ChannelID
	Update    domain.ChannelUpdate
	// Action is the opened reference of an [domain.UpdateAction].
	Action channelrouting.Reference
	// Unopened says why the reference of an action did not open:
	// [domain.RefusalForged] or [domain.RefusalStale]. It is empty for an
	// action whose reference opened and for every other update.
	Unopened domain.UpdateRefusal
}

// Received is what a channel does after an update.
type Received struct {
	// Refusal says why the update was refused; it is empty for an
	// accepted one. A refused update is counted and never answered.
	Refusal domain.UpdateRefusal
	// Reply is the message to send to the peer, or the zero message for
	// none, and Peer whom to send it to. Pairing is the pairing
	// generation to seal the reply's actions under.
	Reply   channelrouting.Message
	Peer    domain.ChannelPeer
	Pairing int64
}

// inboundPlan is what judging an update decided.
type inboundPlan struct {
	refusal domain.UpdateRefusal
	paired  bool
	stored  StoredChannel
	// task is the task of an action, read with its occurrence.
	task domain.TaskID
}

// ReceiveChannelUpdate judges one update of a channel and does what it
// asks (docs/notifications.md). An update is refused, counted by reason
// and never answered when the channel took it before, is paused, the
// conversation is not private, the channel has no peer and the update
// does not answer its challenge, the update is not from the peer, the
// channel's direction does not take it, a message is older than the
// pairing or than [MaxUpdateAge], or an action's reference is forged,
// expired or from another pairing. An answer to an open challenge binds
// the peer. A message from the peer becomes a task of the channel's owner
// through [Service.CreateTask], personal unless the channel is bound to
// an organization, with the channel as the client in its audit and
// provenance records; an action runs the command a native notification
// runs for it. The idempotency key of each command is derived from the
// channel and the callback or update, so an update received after a crash
// replays its command instead of repeating it. The reply is decided by
// internal/channelrouting from the channel, the task and its origins read
// in one transaction. Only the channel runner calls it (internal/archtest).
func (s *Service) ReceiveChannelUpdate(ctx context.Context, in ChannelInbound) (Received, error) {
	plan, err := s.judgeUpdate(ctx, in)
	if err != nil {
		return Received{}, err
	}
	if plan.refusal != "" {
		return Received{Refusal: plan.refusal}, nil
	}
	state := plan.stored.State
	out := Received{Peer: state.Pairing.Peer, Pairing: state.Pairing.Generation}
	if plan.paired {
		out.Reply, err = s.channelReply(ctx, in, func(to channelrouting.Target, _ ReadTx) (channelrouting.Decision, error) {
			return channelrouting.Paired(to), nil
		})
		return out, err
	}
	r := plan.stored.Channel.Record()
	actor := Actor{Principal: r.Owner, channel: channelRef{id: r.ID, name: r.Name.String(), pairing: state.Pairing.Generation}}
	var answer func(to channelrouting.Target, tx ReadTx) (channelrouting.Decision, error)
	if in.Update.Kind == domain.UpdateMessage {
		answer, err = s.capture(ctx, actor, in, plan.stored.Channel)
	} else {
		answer, err = s.act(ctx, actor, in, plan)
	}
	if err != nil {
		return Received{}, err
	}
	if out.Reply, err = s.channelReply(ctx, in, answer); err != nil {
		return Received{}, err
	}
	return out, s.advanceOffset(ctx, in)
}

// judgeUpdate decides in one transaction whether the channel takes the
// update. A refusal is counted and the offset moves past the update, so
// it is not judged twice; an answer to the pairing challenge binds the
// peer. An accepted message or action leaves the offset where it is until
// its command is done.
func (s *Service) judgeUpdate(ctx context.Context, in ChannelInbound) (inboundPlan, error) {
	var (
		plan   inboundPlan
		commit Commit
	)
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		plan, commit = inboundPlan{}, Commit{}
		now := s.now()
		stored, err := tx.Channel(ctx, in.Workspace, in.Channel)
		if err != nil {
			return err
		}
		plan.stored = stored
		u := in.Update
		if u.ID <= stored.State.Offset {
			plan.refusal = domain.RefusalDuplicate
			return tx.CountChannelRefusal(ctx, in.Workspace, in.Channel, plan.refusal, now)
		}
		if u.Kind == domain.UpdatePairing && u.Private && !stored.Channel.Record().Paused {
			if pairing, ok := stored.State.Pairing.Answer(domain.ParsePairingCode(u.Code), u.Peer, now); ok {
				plan.stored.State.Pairing, plan.stored.State.Offset, plan.paired = pairing, u.ID, true
				commit, err = s.commitPaired(ctx, tx, plan.stored, now)
				return err
			}
		}
		if plan.refusal, plan.task, err = s.refusalOf(ctx, tx, in, stored, now); err != nil || plan.refusal == "" {
			return err
		}
		stored.State.Offset = u.ID
		if err := tx.SaveChannelState(ctx, in.Workspace, in.Channel, stored.State); err != nil {
			return err
		}
		return tx.CountChannelRefusal(ctx, in.Workspace, in.Channel, plan.refusal, now)
	})
	if err != nil {
		return inboundPlan{}, err
	}
	s.publish(commit)
	return plan, nil
}

// commitPaired stores the pairing a peer's answer made, with a derived
// change of the channel and an audit record that names the channel as the
// client.
func (s *Service) commitPaired(ctx context.Context, tx Tx, c StoredChannel, now time.Time) (Commit, error) {
	r := c.Channel.Record()
	if err := tx.SaveChannelState(ctx, r.WorkspaceID, r.ID, c.State); err != nil {
		return Commit{}, err
	}
	e := ChannelEntity{Channel: c.Channel, State: c.State}
	a := applied{touched: []AuditEntry{touchChannel(c.Channel, c.Channel)}, derived: []Affected{e.ref()}}
	changes := changesOf(r.WorkspaceID, a, now)
	seq, err := recordChanges(ctx, tx, r.WorkspaceID, changes)
	if err != nil {
		return Commit{}, err
	}
	who := auditActor{principal: r.Owner, kind: ClientChannel, client: domain.ChannelClient(r.ID), name: r.Name.String()}
	rec := who.record(CommandChannelPaired, OutcomeApplied, a.touched, now)
	rec.Workspace, rec.CommitSeq = r.WorkspaceID, seq
	return Commit{Workspace: r.WorkspaceID, Seq: seq, Changes: changes}, s.audit(ctx, tx, rec)
}

// refusalOf returns why the channel does not take the update, or "" and,
// for an action on an alert, the task of its occurrence. The checks run in
// a fixed order, so the first rule an update breaks names its refusal.
func (s *Service) refusalOf(
	ctx context.Context, tx ReadTx, in ChannelInbound, c StoredChannel, now time.Time,
) (domain.UpdateRefusal, domain.TaskID, error) {
	r, p, u := c.Channel.Record(), c.State.Pairing, in.Update
	if r.Paused {
		return domain.RefusalPaused, domain.TaskID{}, nil
	}
	if !u.Private {
		return domain.RefusalSpoofed, domain.TaskID{}, nil
	}
	if p.Status != domain.PairingDone {
		return domain.RefusalUnpaired, domain.TaskID{}, nil
	}
	if !p.Is(u.Peer) {
		return domain.RefusalSpoofed, domain.TaskID{}, nil
	}
	switch u.Kind {
	case domain.UpdateMessage:
		return messageRefusal(r, p, u, now), domain.TaskID{}, nil
	case domain.UpdateAction:
		refusal, task, err := actionRefusal(ctx, tx, in, c)
		if err != nil || refusal != "" || u.ActionID == "" {
			return refusal, task, err
		}
		// Before callback IDs were used, a crash between command and
		// offset could leave a receipt under the update's original key.
		legacy, err := updateKey(in.Channel, u.ID, string(in.Action.Action.Kind))
		if err != nil {
			return "", task, err
		}
		_, found, err := tx.Receipt(ctx, ReceiptKey{Lineage: s.lineage, Actor: r.Owner, Key: legacy})
		if found {
			return domain.RefusalDuplicate, task, err
		}
		return "", task, err
	case domain.UpdatePairing, domain.UpdateOther:
	}
	return domain.RefusalMalformed, domain.TaskID{}, nil
}

func messageRefusal(r domain.ChannelRecord, p domain.ChannelPairing, u domain.ChannelUpdate, now time.Time) domain.UpdateRefusal {
	if !r.Direction.Inbound() {
		return domain.RefusalDirection
	}
	if u.SentAt.IsZero() || u.SentAt.Before(p.PairedAt.Truncate(time.Second)) || now.Sub(u.SentAt) > MaxUpdateAge() {
		return domain.RefusalStale
	}
	if _, _, err := taskText(u.Text); err != nil {
		return domain.RefusalMalformed
	}
	return ""
}

// actionRefusal checks an action: its reference opened, under the current
// pairing, the channel's direction has the action, and the occurrence of
// an alert action exists, whose task it returns.
func actionRefusal(ctx context.Context, tx ReadTx, in ChannelInbound, c StoredChannel) (domain.UpdateRefusal, domain.TaskID, error) {
	a, d := in.Action.Action, c.Channel.Record().Direction
	if in.Unopened != "" {
		return in.Unopened, domain.TaskID{}, nil
	}
	if in.Action.Pairing != c.State.Pairing.Generation {
		return domain.RefusalStale, domain.TaskID{}, nil
	}
	if a.Kind == channelrouting.ActionUndo && d.Inbound() {
		return "", a.Task, nil
	}
	if !a.Kind.Alert() || !d.TwoWay() {
		return domain.RefusalDirection, domain.TaskID{}, nil
	}
	o, err := tx.Occurrence(ctx, in.Workspace, a.Occurrence)
	if errors.Is(err, ErrNotFound) {
		return domain.RefusalStale, domain.TaskID{}, nil
	}
	return "", o.Task, err
}

// taskText splits the text of a message into the title of a task, its
// first line cut to the title's limit, and the details, the rest cut to
// theirs. Text without a line a title can be made of is refused.
func taskText(text string) (title, details string, err error) {
	if !utf8.ValidString(text) {
		return "", "", errors.New("the text is not valid UTF-8")
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if title, err = domain.NormalizeTitle(cutRunes(strings.TrimSpace(first), domain.MaxTitleLength)); err != nil {
		return "", "", err
	}
	details = cutRunes(strings.TrimSpace(rest), domain.MaxDetailsLength)
	if domain.CheckDetails(details) != nil {
		details = ""
	}
	return title, details, nil
}

// cutRunes returns s cut to at most n code points.
func cutRunes(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// updateKey derives the idempotency key of the command an update runs: a
// version 8 UUID of the SHA-256 of the channel, the update's ID and the
// purpose. The same update always gives the same key, and no other
// update, channel or purpose gives it.
func updateKey(channel domain.ChannelID, update int64, purpose string) (domain.IdempotencyKey, error) {
	sum := sha256.Sum256([]byte("taskline-channel-update\x00" + channel.String() + "\x00" + strconv.FormatInt(update, 10) + "\x00" + purpose))
	var u uuid.UUID
	copy(u[:], sum[:])
	u[6], u[8] = u[6]&0x0f|0x80, u[8]&0x3f|0x80
	return domain.IdempotencyKeyFrom(u)
}

// answerFunc decides the reply to an update from the channel as it is
// when the reply is made.
type answerFunc = func(to channelrouting.Target, tx ReadTx) (channelrouting.Decision, error)

// capture creates the task of a message and returns the answer that names
// it.
func (s *Service) capture(ctx context.Context, actor Actor, in ChannelInbound, c domain.Channel) (answerFunc, error) {
	title, details, err := taskText(in.Update.Text)
	if err != nil {
		return nil, err
	}
	key, err := updateKey(in.Channel, in.Update.ID, "capture")
	if err != nil {
		return nil, err
	}
	res, err := s.CreateTask(ctx, actor, CreateTask{
		Workspace: in.Workspace, Key: key, Title: title, Details: details, Organization: c.Record().Audience.Captured(),
	})
	if err != nil {
		return nil, errx.Wrap("capture a task through the channel "+c.Name().String(), err)
	}
	id := res.Task().ID()
	if id.IsZero() {
		// The receipt's result was pruned: the task is the first entity
		// the command touched.
		if id, err = domain.ParseTaskID(firstAffected(res)); err != nil {
			return nil, errx.Wrap("find the captured task", err)
		}
	}
	return func(to channelrouting.Target, tx ReadTx) (channelrouting.Decision, error) {
		d, err := readTaskDetail(ctx, tx, in.Workspace, id)
		if err != nil {
			return channelrouting.Decision{}, err
		}
		return channelrouting.Captured(to, channelrouting.Subject{Task: d.Task.Task, Origins: d.Origins}, s.now()), nil
	}, nil
}

func firstAffected(res MutationResult) string {
	if len(res.Affected) == 0 {
		return ""
	}
	return res.Affected[0].ID
}

// A provider may redeliver the same callback in a new update. Scope its
// handle to the channel and pairing. Other adapters use the update itself.
func actionKey(in ChannelInbound) (domain.IdempotencyKey, error) {
	if in.Update.ActionID == "" {
		return updateKey(in.Channel, in.Update.ID, string(in.Action.Action.Kind))
	}
	return updateKey(in.Channel, in.Action.Pairing, "callback\x00"+in.Update.ActionID)
}

// act runs the command of an action and returns the answer that says what
// it did.
func (s *Service) act(ctx context.Context, actor Actor, in ChannelInbound, plan inboundPlan) (answerFunc, error) {
	a := in.Action.Action
	key, err := actionKey(in)
	if err != nil {
		return nil, err
	}
	alert := Alert{Occurrence: a.Occurrence, Generation: a.Generation}
	var (
		res     MutationResult
		outcome channelrouting.Outcome
		until   time.Time
	)
	switch a.Kind {
	case channelrouting.ActionOpen:
		return subjectAnswer(ctx, in.Workspace, plan.task, channelrouting.Opened), nil
	case channelrouting.ActionComplete:
		outcome = channelrouting.OutcomeCompleted
		res, err = s.CompleteTask(ctx, actor, CompleteTask{Workspace: in.Workspace, Key: key, ID: plan.task, Alert: alert})
	case channelrouting.ActionAcknowledge:
		outcome = channelrouting.OutcomeAcknowledged
		res, err = s.AcknowledgeReminder(ctx, actor, AcknowledgeReminder{Workspace: in.Workspace, Key: key, ID: plan.task, Alert: alert})
	case channelrouting.ActionSnooze15, channelrouting.ActionSnoozeHour, channelrouting.ActionSnoozeTomorrow:
		outcome = channelrouting.OutcomeSnoozed
		if until, err = s.snoozeEnd(a.Kind, plan.stored.Channel); err == nil {
			cmd := SnoozeTask{Workspace: in.Workspace, Key: key, ID: plan.task, Until: until, Alert: alert}
			res, err = s.snoozeTask(ctx, actor, cmd, string(a.Kind))
			until = recordedSnooze(res, alert)
			if res.Outcome == OutcomeAlreadyApplied {
				outcome = channelrouting.OutcomeUnavailable
			}
		}
	case channelrouting.ActionUndo:
		outcome = channelrouting.OutcomeUndone
		res, err = s.TransitionTask(ctx, actor, TransitionTask{
			Workspace: in.Workspace, Key: key, ID: plan.task, ExpectedRevision: a.Revision,
			Transition: domain.Transition{Action: domain.ActionDelete},
		})
	default:
		outcome = channelrouting.OutcomeUnavailable
	}
	if outcome, err = actionOutcome(a.Kind, outcome, res, err); err != nil {
		return nil, err
	}
	return subjectAnswer(ctx, in.Workspace, plan.task, func(to channelrouting.Target, sub channelrouting.Subject) channelrouting.Decision {
		return channelrouting.Answered(to, channelrouting.Result{Outcome: outcome, Subject: sub, Until: until})
	}), nil
}

// A receipt holds the original end, including any longer snooze
// that a native action had already set on this occurrence.
func recordedSnooze(res MutationResult, alert Alert) time.Time {
	entity, ok := res.Entity.(TaskEntity)
	if !ok {
		return time.Time{}
	}
	for i := range entity.Reminders {
		if o := entity.Reminders[i].Record().Current; o.ID == alert.Occurrence {
			return o.Effective()
		}
	}
	return time.Time{}
}

// actionOutcome returns what an answer says of the action: done, the
// outcome of one that worked, unless the command's result or its error is
// one that the peer can be told of.
func actionOutcome(
	kind channelrouting.ActionKind, done channelrouting.Outcome, res MutationResult, err error,
) (channelrouting.Outcome, error) {
	if errors.Is(err, ErrRevisionConflict) && kind == channelrouting.ActionUndo {
		return channelrouting.OutcomeChanged, nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, domain.ErrValidation) {
		// The task is gone, purged or no longer alertable, or the snooze
		// has no end to give: the action cannot be used any more.
		return channelrouting.OutcomeUnavailable, nil
	}
	if err != nil {
		return "", errx.Wrap("run the action "+string(kind)+" of a channel", err)
	}
	if res.Outcome == OutcomeStaleAction {
		return channelrouting.OutcomeStale, nil
	}
	return done, nil
}

// subjectAnswer returns the answer that decide makes of the task as it is
// when the reply is made. A task that is gone is answered without it,
// which names nothing.
func subjectAnswer(
	ctx context.Context, ws domain.WorkspaceID, id domain.TaskID,
	decide func(to channelrouting.Target, sub channelrouting.Subject) channelrouting.Decision,
) answerFunc {
	return func(to channelrouting.Target, tx ReadTx) (channelrouting.Decision, error) {
		d, err := readTaskDetail(ctx, tx, ws, id)
		if errors.Is(err, ErrNotFound) {
			return channelrouting.Answered(to, channelrouting.Result{Outcome: channelrouting.OutcomeUnavailable}), nil
		}
		if err != nil {
			return channelrouting.Decision{}, err
		}
		return decide(to, channelrouting.Subject{Task: d.Task.Task, Origins: d.Origins}), nil
	}
}

// snoozeEnd returns when a snooze action ends: 15 minutes or an hour from
// now, or 09:00 on the next calendar day of the channel's zone.
func (s *Service) snoozeEnd(kind channelrouting.ActionKind, c domain.Channel) (time.Time, error) {
	now := s.now()
	switch kind {
	case channelrouting.ActionSnooze15:
		return now.Add(15 * time.Minute), nil
	case channelrouting.ActionSnoozeHour:
		return now.Add(time.Hour), nil
	case channelrouting.ActionSnoozeTomorrow:
		loc, err := s.channelZone(c)
		if err != nil || loc == nil {
			return time.Time{}, domain.Invalid("until", domain.ReasonRequired, "the channel has no time zone to place tomorrow in")
		}
		local := now.In(loc)
		wall := time.Date(local.Year(), local.Month(), local.Day()+1, SnoozeTomorrowHour, 0, 0, 0, time.UTC)
		r, err := domain.ResolveLocal(wall, loc)
		if err != nil {
			return time.Time{}, err
		}
		if len(r.Candidates) > 0 {
			return domain.Instant(r.Candidates[0]), nil
		}
		return domain.Instant(r.Next), nil
	case channelrouting.ActionOpen, channelrouting.ActionAcknowledge, channelrouting.ActionComplete, channelrouting.ActionUndo:
	}
	return time.Time{}, domain.Invalid("until", domain.ReasonInvalidValue, "the action is no snooze")
}

// SnoozeTomorrowHour is the local hour a snooze until tomorrow ends at.
const SnoozeTomorrowHour = 9

// channelZone loads the channel's time zone, or returns nil for a channel
// without one.
func (s *Service) channelZone(c domain.Channel) (*time.Location, error) {
	name := c.Record().TimeZone
	if name == "" || s.zones == nil {
		return nil, nil //nolint:nilnil // no zone is a valid answer, and the caller checks for nil
	}
	return s.zones.Load(name)
}

// targetOf reads the channel as a decision sees it: its settings,
// its state and its zone. A zone that does not load is left out, which a
// decision about a channel with quiet hours refuses.
func (s *Service) targetOf(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.ChannelID) (channelrouting.Target, error) {
	stored, err := tx.Channel(ctx, ws, id)
	if err != nil {
		return channelrouting.Target{}, err
	}
	to := channelrouting.Target{Channel: stored.Channel, State: stored.State}
	if loc, err := s.channelZone(stored.Channel); err == nil {
		to.Zone = loc
	}
	return to, nil
}

// channelReply makes the reply to an update in one read transaction: the
// channel, and whatever answer reads of the task and its origins, are of
// one snapshot. A refused decision is no reply.
func (s *Service) channelReply(ctx context.Context, in ChannelInbound, answer answerFunc) (channelrouting.Message, error) {
	var out channelrouting.Message
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		out = channelrouting.Message{}
		to, err := s.targetOf(ctx, tx, in.Workspace, in.Channel)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		d, err := answer(to, tx)
		if err == nil && d.Verdict == channelrouting.VerdictSend {
			out = d.Message
		}
		return err
	})
	return out, err
}

// advanceOffset moves the channel's offset to the update, once its
// command is done. A channel that was removed meanwhile has none.
func (s *Service) advanceOffset(ctx context.Context, in ChannelInbound) error {
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		stored, err := tx.Channel(ctx, in.Workspace, in.Channel)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		stored.State.Offset = max(stored.State.Offset, in.Update.ID)
		return tx.SaveChannelState(ctx, in.Workspace, in.Channel, stored.State)
	})
}

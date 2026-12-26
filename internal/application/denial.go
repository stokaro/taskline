package application

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// denialWindow is how soon after the last of a run of identical denials a
// new one counts in the run's audit record instead of adding a record, and
// the span over which [denialRecordCap] counts the new records of a
// client.
const denialWindow = time.Minute

// denialRecordCap is the most new denial records an MCP client gets in any
// [denialWindow]. A denial past the cap that would add a record counts in
// the run of the same denial without its target instead, and starts that
// run if there is none. So the records a client adds in a window are at
// most the cap plus one per command type, reason and build, whatever
// targets its calls name.
const denialRecordCap = 32

// denialAuditSeconds bounds each write of denials, in seconds. The write
// is detached from the request, so a caller that cancels the request or
// lets its deadline pass does not erase the record.
const denialAuditSeconds = 5

// burstWindow is how long the service counts the repeats of a denial in
// memory: the denials of one client, command type and reason from the
// first of a burst until burstWindow later cost one write together
// instead of a transaction each. Without it, a client with only the read
// scope could keep the single writer of the store busy and slow the
// owner's commands, which wait for the same writer.
const burstWindow = time.Second

// burstCap is the most bursts the service counts in memory at a time. A
// denial that would start one more is written before its reply, as it
// would be without bursts. A burst belongs to one client, command type and
// reason, so only many clients that the owner registered, each refused
// many commands within a second, reach the cap.
const burstCap = 256

// errNoIdentity reports a client that no longer holds the identity its
// denials were made with, so they are not recorded.
var errNoIdentity = errors.New("the MCP client no longer holds the identity it authenticated with")

// denial is the refusal of a command by policy: the actor's MCP client
// lacks a scope the command needs, or only the owner runs the command. It
// is classified [ErrForbidden] and carries the reason its audit record
// keeps.
type denial struct {
	reason AuditReason
	err    error
}

func (d *denial) Error() string { return d.err.Error() }
func (d *denial) Unwrap() error { return d.err }

func errDenied(reason AuditReason, message string) error {
	return &denial{reason: reason, err: errForbidden(message)}
}

// target is the entity a denied command named in its parameters: a task,
// a group or an organization by ID, an MCP client by name, or none.
// Nothing else from the parameters reaches the audit record.
type target struct {
	task    domain.TaskID
	group   domain.GroupID
	org     domain.OrganizationID
	contact domain.ContactID
	cred    domain.CredentialID
	channel domain.ChannelID
	name    domain.ClientName
}

// channelTarget is the target of a command on the channel id; none for a
// zero ID.
func channelTarget(id domain.ChannelID) target { return target{channel: id} }

// taskTarget is the target of a command on the task id; none for a zero
// ID.
func taskTarget(id domain.TaskID) target { return target{task: id} }

// groupTarget is the target of a command on the group id; none for a zero
// ID.
func groupTarget(id domain.GroupID) target { return target{group: id} }

// organizationTarget is the target of a command on the organization id;
// none for a zero ID.
func organizationTarget(id domain.OrganizationID) target { return target{org: id} }

// contactTarget is the target of a command on the contact id; none for a
// zero ID.
func contactTarget(id domain.ContactID) target { return target{contact: id} }

// credentialTarget is the target of a command on the credential id; none
// for a zero ID.
func credentialTarget(id domain.CredentialID) target { return target{cred: id} }

// clientTarget is the target of a clients.* command on the client name,
// when it is one a client can have, or none.
func clientTarget(name string) target {
	n, err := domain.ParseClientName(name)
	if err != nil {
		return target{}
	}
	return target{name: n}
}

// kind is the [AuditEntry] kind of the target, or "" for none. A target
// names one entity at most.
func (t target) kind() string {
	// Statements rather than the cases of a switch, so that the mutation
	// ratchet sees each condition as covered.
	if !t.task.IsZero() {
		return KindTask
	}
	if !t.group.IsZero() {
		return KindGroup
	}
	if !t.org.IsZero() {
		return KindOrganization
	}
	if !t.contact.IsZero() {
		return KindContact
	}
	if !t.cred.IsZero() {
		return KindCredential
	}
	if !t.channel.IsZero() {
		return KindChannel
	}
	if !t.name.IsZero() {
		return KindClientName
	}
	return ""
}

// affected returns the affected set of a denial of principal's client in
// ws: the target, without revisions, when it exists, and nothing
// otherwise. A task, a group or an organization exists when ws has it,
// deleted and archived ones included; a client name exists when
// principal registered a client by it, revoked ones included. A client
// therefore cannot write an ID of its choice into the audit trail.
func (t target) affected(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, principal domain.PrincipalID) ([]AuditEntry, error) {
	switch t.kind() {
	case KindTask:
		_, err := tx.Task(ctx, ws, t.task)
		return existing(err, KindTask, t.task.String())
	case KindGroup:
		_, err := tx.Group(ctx, ws, t.group)
		return existing(err, KindGroup, t.group.String())
	case KindOrganization:
		_, err := tx.Organization(ctx, ws, t.org)
		return existing(err, KindOrganization, t.org.String())
	case KindContact:
		_, err := tx.Contact(ctx, ws, t.contact)
		return existing(err, KindContact, t.contact.String())
	case KindCredential:
		_, err := tx.ManagedCredential(ctx, ws, t.cred)
		return existing(err, KindCredential, t.cred.String())
	case KindChannel:
		_, err := tx.Channel(ctx, ws, t.channel)
		return existing(err, KindChannel, t.channel.String())
	case KindClientName:
		registered, err := tx.HasClient(ctx, principal, t.name)
		if err != nil || !registered {
			return nil, err
		}
		return []AuditEntry{{Kind: KindClientName, ID: t.name.String()}}, nil
	default:
		return nil, nil
	}
}

// existing returns the affected set of a denial whose target lookup
// ended with err: the target when it exists, nothing when it does not, and
// the error of a lookup that failed.
func existing(err error, kind, id string) ([]AuditEntry, error) {
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []AuditEntry{{Kind: kind, ID: id}}, nil
}

// denialKey names the denials that a burst counts together. Every part is
// a value the service verified or chose, never one the client sent: the
// client, its principal and the hash of its token come from
// authentication, and the command type and the reason are constants of
// this package. The build is the service's own, so it is the same for
// every key. The keys are therefore bounded by the clients the owner
// registered, whatever the clients send.
type denialKey struct {
	client    domain.ClientID
	principal domain.PrincipalID
	token     domain.ClientTokenHash
	command   string
	reason    AuditReason
}

// deniedCall is one refused call that a write records: its request, the
// target it named and the time it was refused, as the audit keeps it (at)
// and as the clock read it (tick). A burst's window is measured on the
// clock's readings, whose monotonic part a change of the wall clock does
// not move.
type deniedCall struct {
	request string
	target  target
	at      time.Time
	tick    time.Time
}

// count is a number of repeated denials that one write counts together:
// the first of them and the time of the latest.
type count struct {
	n     int
	first deniedCall
	last  time.Time
}

func (c *count) add(call *deniedCall) {
	if c.n == 0 {
		c.first = *call
	}
	c.n++
	if call.at.After(c.last) {
		c.last = call.at
	}
}

// repeats are the denials of a burst after its first. Those that name the
// first denial's target (same) count in its record; the others name
// another target or none, and count in the run of the same denial without
// a target. A record that names a target thus counts only tries on it.
type repeats struct {
	same, other count
}

func (r repeats) none() bool { return r.same.n == 0 && r.other.n == 0 }

// burst is the state of the denials of one key while its writer runs. The
// open burst began with its first denial, which the clock read at start
// and which named target. Until the writer takes that denial, first holds
// it, and pending counts the denials after it. The repeats of the burst
// before wait in carried, and the writer writes them together with the
// open burst's first denial.
type burst struct {
	key     denialKey
	start   time.Time
	target  target
	first   *deniedCall
	pending repeats
	carried repeats
}

// denialBursts holds the bursts of a service, at most [burstCap], and the
// writers that write them. [Service.Close] closes stop, which ends the
// waits of the writers, and no burst starts after that.
type denialBursts struct {
	mu     sync.Mutex
	bursts map[denialKey]*burst
	closed bool
	stop   chan struct{}
	writes sync.WaitGroup
}

// refuse returns err. When err is a policy denial of an MCP client, it
// first hands the denial to the writer of its burst, which writes the
// denial's audit record (docs/security-and-policy.md §5) in a short
// transaction of its own that stores no receipt and no change and takes no
// sequence. The reply does not wait for the write, so it takes the same
// time whether a write happens or not. The write runs under the values of
// ctx but not its cancellation. A failure to write the record is logged,
// and the caller still gets the denial. So is a denial of a client whose
// identity no longer holds, which has no record. Only past [burstCap], and
// once the service is closed, is the denial written before the reply.
func (s *Service) refuse(ctx context.Context, actor Actor, command string, t target, err error) error {
	d, ok := errors.AsType[*denial](err)
	if !ok || actor.Client.IsZero() {
		return err
	}
	key := denialKey{client: actor.Client, principal: actor.Principal, token: actor.token, command: command, reason: d.reason}
	tick := s.clock.Now()
	call := &deniedCall{request: RequestID(ctx), target: t, at: domain.Instant(tick), tick: tick}
	ctx = context.WithoutCancel(ctx)
	if !s.coalesce(ctx, key, call) {
		s.writeDenials(ctx, key, call, domain.AuditID{}, repeats{})
	}
	return err
}

// coalesce counts call in the open burst of key, and reports whether it
// did. A call when key has no burst starts one, with a writer that runs
// under ctx; a call after the open burst's window, once the writer took
// its first denial, starts the next one. A call is not counted when the
// service holds [burstCap] bursts or is closed.
func (s *Service) coalesce(ctx context.Context, key denialKey, call *deniedCall) bool {
	d := &s.denials
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false
	}
	b, ok := d.bursts[key]
	if !ok {
		if len(d.bursts) >= burstCap {
			return false
		}
		b = &burst{key: key, start: call.tick, target: call.target, first: call}
		d.bursts[key] = b
		d.writes.Add(1)
		go s.writeBursts(ctx, b)
		return true
	}
	if b.first == nil && !call.tick.Before(b.start.Add(burstWindow)) {
		b.carried, b.pending = b.pending, repeats{}
		b.start, b.target, b.first = call.tick, call.target, call
		return true
	}
	if call.target == b.target {
		b.pending.same.add(call)
	} else {
		b.pending.other.add(call)
	}
	return true
}

// writeBursts writes the bursts of b's key. It writes the first denial of
// a burst, with the repeats of the burst before, and waits until the
// burst's window has passed or the service closes. When a denial after
// the window started the next burst meanwhile, it goes on with that one;
// otherwise it writes the repeats of the burst and ends, and the next
// denial of the key starts a new writer.
func (s *Service) writeBursts(ctx context.Context, b *burst) {
	d := &s.denials
	defer d.writes.Done()
	var last domain.AuditID
	for {
		d.mu.Lock()
		call, carried, end := b.first, b.carried, b.start.Add(burstWindow)
		if call == nil {
			pending := b.pending
			delete(d.bursts, b.key)
			d.mu.Unlock()
			if !pending.none() {
				s.writeDenials(ctx, b.key, nil, last, pending)
			}
			return
		}
		b.first, b.carried = nil, repeats{}
		d.mu.Unlock()
		last = s.writeDenials(ctx, b.key, call, last, carried)
		s.pause(end.Sub(s.clock.Now()))
	}
}

// pause waits for d on the service's clock, or until the service closes.
// It returns at once for a d that is not positive.
func (s *Service) pause(d time.Duration) {
	t := s.clock.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
	case <-s.denials.stop:
	}
}

// Close writes the denials that the service still counts in memory and
// waits for every write of a denial that it started. A crash or a kill
// loses those counts (docs/security-and-policy.md §5); the core calls
// Close once its server has drained and before it closes the store.
// Commands still run after Close, and a denial is then written before its
// reply. Close may be called more than once.
//
// Each writer of a burst then makes at most three writes, each bounded by
// [denialAuditSeconds]: the one it runs, the first denial of a burst that
// began meanwhile, and the repeats of that burst. So Close returns within
// about 15 s even when the store is that slow, and at once when it is not.
func (s *Service) Close() {
	d := &s.denials
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		close(d.stop)
	}
	d.mu.Unlock()
	d.writes.Wait()
}

// writeDenials writes denials of key in one transaction within
// [denialAuditSeconds]: call, the first denial of a burst, when there is
// one, and r, the repeats of the burst whose first denial has the record
// prev. Repeats that name that denial's target count in prev, and the
// others in the run of the same denial without a target. The repeats were
// refused during that burst, so a count in an existing record needs no
// check of the client's identity once prev is written; a new record does
// ([Service.recordCall]). When prev is zero, the repeats count as the
// others do. It logs, part by part, the denials it could not record, and
// returns the ID of call's record.
func (s *Service) writeDenials(ctx context.Context, key denialKey, call *deniedCall, prev domain.AuditID, r repeats) domain.AuditID {
	wctx, cancel := context.WithTimeout(ctx, denialAuditSeconds*time.Second)
	defer cancel()
	var (
		id   domain.AuditID
		lost [3]error
	)
	err := s.store.Update(wctx, func(ctx context.Context, tx Tx) error {
		var err error
		if call != nil {
			id, err = s.recordCall(ctx, tx, key, call, domain.AuditID{})
			if lost[0], err = apart(err); err != nil {
				return err
			}
		}
		if lost[1], err = apart(s.countRepeats(ctx, tx, key, prev, prev, r.same)); err != nil {
			return err
		}
		lost[2], err = apart(s.countRepeats(ctx, tx, key, domain.AuditID{}, prev, r.other))
		return err
	})
	if err != nil {
		id, lost = domain.AuditID{}, [3]error{err, err, err}
	}
	if call != nil {
		s.logLost(ctx, key, *call, 1, lost[0])
	}
	s.logLost(ctx, key, r.same.first, r.same.n, lost[1])
	s.logLost(ctx, key, r.other.first, r.other.n, lost[2])
	return id
}

// apart separates errNoIdentity, which loses only the denials of a write
// that needed the client's identity, from any other error, which fails
// the whole write.
func apart(err error) (lost, failed error) {
	if errors.Is(err, errNoIdentity) {
		return err, nil
	}
	return nil, err
}

// countRepeats counts the repeats c of a denial of key in the record into,
// or, when into is zero, in the run of the same denial without a target,
// which a record of c's first starts if there is none ([Service.recordCall]
// with voucher, the record of the first denial of their burst).
func (s *Service) countRepeats(ctx context.Context, tx Tx, key denialKey, into, voucher domain.AuditID, c count) error {
	if c.n == 0 {
		return nil
	}
	if !into.IsZero() {
		return tx.CountDenials(ctx, into, c.n, c.last)
	}
	untargeted := c.first
	untargeted.target = target{}
	id, err := s.recordCall(ctx, tx, key, &untargeted, voucher)
	if err != nil {
		return err
	}
	return tx.CountDenials(ctx, id, c.n-1, c.last)
}

// logLost logs the n denials of key that a write could not record for
// err, if any, under the request of call, the first of them, and the kind
// of the target it named.
func (s *Service) logLost(ctx context.Context, key denialKey, call deniedCall, n int, err error) {
	if err == nil || n == 0 {
		return
	}
	ctx = WithRequestID(ctx, call.request)
	attrs := []slog.Attr{
		slog.String("command", key.command), slog.String("client_id", key.client.String()),
		slog.String("reason", string(key.reason)), slog.String("target_kind", call.target.kind()), slog.Int("denials", n),
	}
	if errors.Is(err, errNoIdentity) {
		s.log.LogAttrs(ctx, slog.LevelWarn, "refused a command to a client whose identity no longer holds",
			RequestAttrs(ctx, attrs...)...)
		return
	}
	s.log.LogAttrs(ctx, slog.LevelError, "write the audit record of a denied command",
		RequestAttrs(ctx, append(attrs, slog.String("error", err.Error()))...)...)
}

// heldIdentity returns the client of key while it is active with the
// principal and the token that its denials were made with. A client that
// is not has no identity to hold to account, so its denials are not
// written; that is errNoIdentity.
func heldIdentity(ctx context.Context, tx ReadTx, key denialKey) (Client, error) {
	c, err := tx.Client(ctx, key.client)
	if errors.Is(err, ErrNotFound) {
		return Client{}, errNoIdentity
	}
	if err != nil {
		return Client{}, err
	}
	if c.State != ClientActive || c.Principal != key.principal || !c.TokenHash.Equal(key.token) {
		return Client{}, errNoIdentity
	}
	return c, nil
}

// recordCall records the denial call of key, in the workspace the client
// is bound to, under call's request, and returns the ID of the record it
// counts in ([recordDenial]). A new record names the client, so it needs
// the client to hold the identity the denial was made with
// ([heldIdentity]). So does a count in an existing record, unless voucher
// is the record of the first denial of call's burst: that shows that the
// identity held then, and call was refused during that burst. Otherwise
// voucher is zero.
func (s *Service) recordCall(ctx context.Context, tx Tx, key denialKey, call *deniedCall, voucher domain.AuditID) (domain.AuditID, error) {
	ctx = WithRequestID(ctx, call.request)
	ws, err := boundWorkspace(ctx, tx, key.principal)
	if err != nil {
		return domain.AuditID{}, err
	}
	affected, err := call.target.affected(ctx, tx, ws, key.principal)
	if err != nil {
		return domain.AuditID{}, err
	}
	actor := Actor{Principal: key.principal, Client: key.client}
	rec := auditActorOf(actor, Client{ID: key.client}).record(key.command, OutcomeDenied, affected, call.at)
	rec.Workspace, rec.Reason = ws, key.reason
	if rec, err = s.completeAudit(ctx, rec); err != nil {
		return domain.AuditID{}, err
	}
	if !voucher.IsZero() {
		id, repeated, rerr := tx.RepeatDenial(ctx, rec, call.at.Add(-denialWindow))
		if rerr != nil || repeated {
			return id, rerr
		}
	}
	c, err := heldIdentity(ctx, tx, key)
	if err != nil {
		return domain.AuditID{}, err
	}
	rec.ClientName = c.Name.String()
	return recordDenial(ctx, tx, rec, call.at)
}

// recordDenial stores the denial rec made at now and returns the ID of
// the record it counts in. It counts in the run of the same denial when
// one was last seen within [denialWindow]. Otherwise it adds a record
// while the client has fewer than [denialRecordCap] from the window, and
// past the cap it counts in the run of the same denial without its
// target, which it starts if there is none.
func recordDenial(ctx context.Context, tx Tx, rec AuditRecord, now time.Time) (domain.AuditID, error) {
	since := now.Add(-denialWindow)
	id, repeated, err := tx.RepeatDenial(ctx, rec, since)
	if err != nil || repeated {
		return id, err
	}
	n, err := tx.DenialRecords(ctx, rec.Client, since)
	if err != nil {
		return domain.AuditID{}, err
	}
	if n >= denialRecordCap {
		rec.Affected = nil
		if id, repeated, err = tx.RepeatDenial(ctx, rec, since); err != nil || repeated {
			return id, err
		}
	}
	return rec.ID, tx.InsertAudit(ctx, rec)
}

// boundWorkspace returns the workspace the MCP clients of principal are
// bound to. A client is registered by its principal on the local core,
// and in P1 that principal is a member of the one local workspace, which
// its sessions see; a principal with none or several is an error.
func boundWorkspace(ctx context.Context, tx ReadTx, principal domain.PrincipalID) (domain.WorkspaceID, error) {
	wss, err := tx.Workspaces(ctx, principal)
	if err != nil {
		return domain.WorkspaceID{}, err
	}
	if len(wss) != 1 {
		return domain.WorkspaceID{}, errors.New("the principal of the MCP client is not a member of exactly one workspace")
	}
	return wss[0], nil
}

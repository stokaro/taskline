package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// MaxHourlyDigests bounds routine deliveries across a workspace. Quiet
// hours and per-channel cadence can defer an individual channel further.
const MaxHourlyDigests = 4

// DigestPlan pins the audience policy and the exact sorted IDs rendered
// by this batch. The cursor advances past considered records only in
// this channel. It never advances an acknowledgement or an exposure.
type DigestPlan struct {
	PolicyRevision       domain.Revision
	Included, Considered string
	LastConsidered       int64
}

// DigestQuery requests either one new batch (subject to cadence) or
// only the members still eligible at claim time.
type DigestQuery struct {
	Channel  domain.ChannelRecord
	Now      time.Time
	Manifest string
	Limit    int
}

func planDigest(ctx context.Context, tx Tx, to channelrouting.Target, now time.Time) (int, error) {
	r := to.Channel.Record()
	if r.Digest.Interval() == 0 {
		return 0, nil
	}
	decision, plan, err := digestBatch(ctx, tx, to, now, "")
	if err != nil || plan.LastConsidered == 0 {
		return 0, err
	}
	d := ChannelDelivery{
		Workspace: r.WorkspaceID, Channel: r.ID, Digest: true, AlertAt: now,
		DigestPlan: plan, Generation: to.State.Pairing.Generation, State: domain.DeliveryScheduled,
		CreatedAt: now, UpdatedAt: now, NotBefore: now,
	}
	switch decision.Verdict {
	case channelrouting.VerdictRefuse:
		d.State, d.Reason = domain.DeliveryCanceled, string(decision.Refusal)
	case channelrouting.VerdictDefer:
		d.NotBefore = decision.Until
	case channelrouting.VerdictSend:
	}
	if err := tx.SaveChannelDelivery(ctx, d); err != nil {
		return 0, err
	}
	return 1, nil
}

func decideDigest(
	ctx context.Context, tx ReadTx, to channelrouting.Target, d ChannelDelivery, now time.Time,
) (channelrouting.Decision, error) {
	closed := channelrouting.Decision{Verdict: channelrouting.VerdictRefuse, Refusal: DeliveryClosed}
	if d.Generation != to.State.Pairing.Generation || d.PolicyRevision != to.Channel.Revision() {
		return closed, nil
	}
	decision, plan, err := digestBatch(ctx, tx, to, now, d.Included)
	if err != nil {
		return channelrouting.Decision{}, err
	}
	if plan.Included != d.Included {
		return closed, nil
	}
	return decision, nil
}

func digestBatch(
	ctx context.Context, tx ReadTx, to channelrouting.Target, now time.Time, manifest string,
) (channelrouting.Decision, DigestPlan, error) {
	r := to.Channel.Record()
	rows, err := tx.DigestCandidates(ctx, DigestQuery{Channel: r, Now: now, Manifest: manifest, Limit: channelrouting.MaxDigestChanges})
	if err != nil {
		return channelrouting.Decision{}, DigestPlan{}, err
	}
	digest := channelrouting.Digest{Recipient: r.Owner}
	plan := DigestPlan{PolicyRevision: r.Revision}
	considered := make([]int64, len(rows))
	for i := range rows {
		considered[i] = rows[i].Sequence
		plan.LastConsidered = rows[i].Sequence
		change, readErr := digestChange(ctx, tx, r.WorkspaceID, &rows[i], now)
		if errors.Is(readErr, ErrNotFound) {
			continue
		}
		if readErr != nil {
			return channelrouting.Decision{}, DigestPlan{}, readErr
		}
		digest.Changes = append(digest.Changes, change)
	}
	slices.Sort(considered)
	ordered, err := json.Marshal(considered)
	if err != nil {
		return channelrouting.Decision{}, DigestPlan{}, err
	}
	plan.Considered = string(ordered)
	out := channelrouting.DecideDigest(to, digest, now)
	slices.Sort(out.IncludedChanges)
	ids, err := json.Marshal(append([]int64{}, out.IncludedChanges...))
	plan.Included = string(ids)
	return out.Decision, plan, err
}

func digestChange(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, row *ContextChange, now time.Time,
) (channelrouting.DigestChange, error) {
	var out channelrouting.DigestChange
	item, err := tx.ContextItem(ctx, ws, row.Item, row.Revision)
	if err != nil {
		return out, err
	}
	if subjectErr := digestSubject(ctx, tx, item.Target, ws, &out); subjectErr != nil {
		return out, subjectErr
	}
	origins := out.Origins.Origins.Origins()
	for _, ref := range item.Statement.Evidence {
		e, readErr := tx.Evidence(ctx, ws, ref.Evidence)
		if readErr != nil {
			return out, readErr
		}
		origins = append(origins, e.Origin)
	}
	out.Origins.Origins = domain.NewOriginSet(origins...)
	out.Sequence = row.Sequence
	v, err := verifyContextItem(ctx, tx, item, now)
	if err != nil {
		return out, err
	}
	gaps, err := contextGaps(ctx, tx, ws, item.Target, now)
	if err != nil {
		return out, err
	}
	out.Text = digestExplanation(&v, gaps)
	return out, nil
}

// Full-content channels get a reason instead of stale text. A task or
// group may also depend on sources outside this channel's audience.
// The local card is the place to inspect resource names and details.
func digestExplanation(v *ContextItemView, gaps []ContextGap) string {
	const unknown = "Unable to verify this statement. Check the context card."
	switch v.OutsideWindow {
	case "":
	case "expired":
		return "Validity ended. Review the saved history."
	case "future":
		return "Not yet effective. Review the saved history."
	default:
		return unknown
	}
	if v.Item.Statement.State != domain.ContextCurrent {
		return "Statement no longer current. Review its history."
	}
	switch v.Verification {
	case ContextVerificationDue:
		return "Supporting information changed. Verify this statement."
	case ContextVerificationUnknown:
		for _, gap := range gaps {
			if gap.Reason == "access_denied" {
				return "Access to a source was denied. Check the context card."
			}
		}
		return unknown
	case ContextVerified:
	default:
		return unknown
	}
	if len(gaps) == 0 {
		return string(v.Item.Statement.Kind) + ": " + v.Item.Statement.Text
	}
	switch gaps[0].Reason {
	case "interpreting":
		return "Interpretation pending. Check the context card."
	case "reconciling":
		return "Reconciliation pending. Check the context card."
	case "blocked":
		return "Processing blocked. Check the context card."
	default:
		return "Source coverage incomplete. Check the context card."
	}
}

func digestSubject(
	ctx context.Context, tx ReadTx, target domain.ContextTarget, ws domain.WorkspaceID, out *channelrouting.DigestChange,
) error {
	if id := target.Task(); !id.IsZero() {
		return digestTask(ctx, tx, ws, id, out)
	}
	g, err := tx.Group(ctx, ws, target.Group())
	if err != nil {
		return err
	}
	if g.Deleted() {
		return ErrNotFound
	}
	entity, err := groupEntity(ctx, tx, g)
	if err != nil {
		return err
	}
	out.Urgency = domain.UrgencyNormal
	out.Title = g.Name()
	out.Origins = domain.TaskOrigins(entity.Organization, domain.TaskContent{Typed: true})
	return nil
}

func digestTask(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, out *channelrouting.DigestChange) error {
	identity, err := tx.TaskIdentity(ctx, ws, id)
	if err != nil {
		return err
	}
	if !identity.MergedInto.IsZero() {
		return ErrNotFound
	}
	detail, err := readTaskDetail(ctx, tx, ws, id)
	if err != nil {
		return err
	}
	if detail.Task.Task.Deleted() {
		return ErrNotFound
	}
	out.Urgency = detail.Task.Task.Record().Urgency
	out.Title, out.Origins = detail.Task.Task.Record().Title, detail.Origins
	return nil
}

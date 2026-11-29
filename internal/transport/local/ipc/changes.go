package ipc

import "github.com/stokaro/taskline/internal/application"

// MethodChangesList pages through a workspace's change feed. The owner and
// an MCP client with the read scope may call it.
const MethodChangesList = "changes.list"

// ChangeOp says what a change record reports.
type ChangeOp string

// Enum lists the operations of the command layer.
func (ChangeOp) Enum() []string {
	return names([]application.ChangeOp{application.ChangeChanged, application.ChangeDerived})
}

// ListChangesParams asks for the commits of a workspace after a position.
// A client keeps the epoch, the next_seq and the next_index of the last
// page it applied, and sends all three.
type ListChangesParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// Epoch is the epoch of the page that AfterSeq comes from. Absent
	// with an absent AfterSeq starts at the beginning; a position without
	// its epoch, or from another epoch, gets a reset.
	Epoch string `json:"epoch,omitzero" jsonschema:"maxLength=64"`
	// AfterSeq is the next_seq of the last page the client applied;
	// absent starts at the beginning. A result's commit_seq is not a
	// position: other writers may have committed before it.
	AfterSeq int64 `json:"after_seq,omitzero" jsonschema:"minimum=0"`
	// AfterIndex is the next_index of that page: the records of the commit
	// after AfterSeq the client applied. A client that can continue inside
	// a commit sends it in every request to a core that lists
	// [FeatureFeedIndex], 0 included. Without it, a commit larger than a
	// page fails with validation_failed instead of being split.
	AfterIndex *int `json:"after_index,omitzero" jsonschema:"minimum=0"`
	// Limit is the most commits to return; zero means 100.
	Limit int `json:"limit,omitzero" jsonschema:"minimum=1,maximum=500"`
}

// Change names an entity a commit changed and the revision it left. The
// client reads the entity again through the ordinary methods.
type Change struct {
	Seq      int64    `json:"seq" jsonschema:"minimum=1"`
	Kind     string   `json:"kind"`
	ID       string   `json:"id" jsonschema:"format=uuid"`
	Revision int64    `json:"revision" jsonschema:"minimum=1"`
	Op       ChangeOp `json:"op"`
}

// ListChangesResult is one page of the change feed. The client asks again
// from NextSeq while More is true, with Epoch. Reset means the feed cannot
// say what changed after the position the client sent: the position has
// no epoch or another one, as after a restore of the store from a backup,
// or it is below what the feed keeps or above its last commit. The client
// then reads again everything it keeps and continues from NextSeq in
// Epoch.
type ListChangesResult struct {
	// Epoch names the history the sequences belong to. It is opaque.
	Epoch   string   `json:"epoch" jsonschema:"minLength=1,maxLength=64"`
	Changes []Change `json:"changes"`
	// NextSeq is the last commit the page holds entirely.
	NextSeq int64 `json:"next_seq" jsonschema:"minimum=0"`
	// NextIndex is how many records of the commit after NextSeq the client
	// has read when the page ends inside a commit larger than a page, and
	// absent otherwise. The client sends it back as after_index, 0 when it
	// is absent.
	NextIndex int  `json:"next_index,omitzero" jsonschema:"minimum=0"`
	More      bool `json:"more"`
	Reset     bool `json:"reset"`
}

// ChangesOf renders a page of the change feed.
func ChangesOf(p application.ChangePage) ListChangesResult {
	out := ListChangesResult{
		Epoch: p.Epoch, Changes: make([]Change, 0, len(p.Changes)), NextSeq: p.Next, NextIndex: p.NextIndex, More: p.More,
		Reset: p.Reset,
	}
	for _, r := range p.Changes {
		out.Changes = append(out.Changes, Change{Seq: r.Seq, Kind: r.Kind, ID: r.ID, Revision: int64(r.Revision), Op: ChangeOp(r.Op)})
	}
	return out
}

// MethodChangesSubscribe starts the session's change notifications for a
// workspace. The owner and an MCP client with the read scope may call it,
// once per workspace and session; the notifications end with the session.
const MethodChangesSubscribe = "changes.subscribe"

// The notifications of changes.subscribe: frames from the core without an
// id, which the client does not answer.
const (
	// NotifyChangesCommitted names the entities one commit changed.
	NotifyChangesCommitted = "changes.committed"
	// NotifyChangesResync says that the client missed commits and reads
	// the change feed from its position.
	NotifyChangesResync = "changes.resync"
)

// FeatureNotifications is the feature in hello's features of a core that
// sends notifications to a session that subscribes.
const FeatureNotifications = "notifications"

// FeatureFeedIndex is the feature in hello's features of a core whose
// changes.list continues inside a commit larger than a page: it takes
// after_index and returns next_index. An older core refuses after_index
// as an unknown member, so a client sends it only to a core that lists
// this feature.
const FeatureFeedIndex = "feed_index"

// MaxNotifiedChanges is the most entities a changes.committed names. A
// commit that changed more is notified as a changes.resync.
const MaxNotifiedChanges = application.MaxNotifiedChanges

// SubscribeChangesParams asks for the notifications of a workspace's
// commits after a position of the change feed, as changes.list takes it.
type SubscribeChangesParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// Epoch and AfterSeq are a position of changes.list or of a
	// notification. Absent, the notifications start with the next commit.
	// A position without its epoch, from another epoch, or that the
	// subscription cannot replay starts with a changes.resync.
	Epoch    string `json:"epoch,omitzero" jsonschema:"maxLength=64"`
	AfterSeq int64  `json:"after_seq,omitzero" jsonschema:"minimum=0"`
	// AfterIndex is the next_index of a changes.list page. A position
	// inside a commit starts with a changes.resync, because a
	// notification names a whole commit.
	AfterIndex int `json:"after_index,omitzero" jsonschema:"minimum=0"`
}

// SubscribeChangesResult starts the notifications. Every commit after the
// position the client sent follows as a notification, in order and once,
// or is covered by a later changes.resync: first those committed up to
// Seq, then new ones.
type SubscribeChangesResult struct {
	Epoch string `json:"epoch" jsonschema:"minLength=1,maxLength=64"`
	// Seq is the last commit when the subscription started. A client that
	// sent no position starts there; one that did has caught up once it
	// applied the notification of Seq.
	Seq int64 `json:"seq" jsonschema:"minimum=0"`
}

// ChangeRef names an entity a commit changed and the revision it left.
type ChangeRef struct {
	Kind     string   `json:"kind"`
	ID       string   `json:"id" jsonschema:"format=uuid"`
	Revision int64    `json:"revision" jsonschema:"minimum=1"`
	Op       ChangeOp `json:"op"`
}

// ChangesCommitted are the params of a changes.committed notification:
// commit Seq, which follows the last one the client was told of. The
// client reads the entities again through the ordinary methods.
type ChangesCommitted struct {
	WorkspaceID string      `json:"workspace_id" jsonschema:"format=uuid"`
	Seq         int64       `json:"seq" jsonschema:"minimum=1"`
	Changes     []ChangeRef `json:"changes" jsonschema:"maxItems=1000"`
}

// ChangesResync are the params of a changes.resync notification: the
// client missed commits up to Seq, so it pages through changes.list from
// its position, which may answer reset. Later notifications follow Seq.
type ChangesResync struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	Seq         int64  `json:"seq" jsonschema:"minimum=0"`
}

// NoticeOf renders a notice of a subscription as the method and the
// params of its notification.
func NoticeOf(n application.Notice) (method string, params any) {
	if n.Resync {
		return NotifyChangesResync, ChangesResync{WorkspaceID: n.Workspace.String(), Seq: n.Seq}
	}
	refs := make([]ChangeRef, 0, len(n.Changes))
	for _, r := range n.Changes {
		refs = append(refs, ChangeRef{Kind: r.Kind, ID: r.ID, Revision: int64(r.Revision), Op: ChangeOp(r.Op)})
	}
	return NotifyChangesCommitted, ChangesCommitted{WorkspaceID: n.Workspace.String(), Seq: n.Seq, Changes: refs}
}

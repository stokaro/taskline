package ipc

import (
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// SummaryOf renders a task without its details, with its effective
// organization.
func SummaryOf(e application.TaskEntity) TaskSummary {
	r := e.Task.Record()
	return TaskSummary{
		ID:          r.ID.String(),
		WorkspaceID: r.WorkspaceID.String(),
		Revision:    int64(r.Revision),
		Title:       r.Title,
		Excerpt:     r.Excerpt,
		Status:      Status(r.Status),
		Urgency:     Urgency(r.Urgency),
		Pinned:      r.Pinned,
		Deadline:    DeadlineOf(r.Deadline),
		OverdueAt:   r.Deadline.OverdueAt(),
		ReviewAt:    e.ReviewAt,
		CreatedAt:   r.CreatedAt,
		CreatedBy:   r.CreatedBy.String(),
		UpdatedAt:   r.UpdatedAt,
		UpdatedBy:   r.UpdatedBy.String(),
		CompletedAt: r.CompletedAt,
		CanceledAt:  r.CanceledAt,
		ArchivedAt:  r.ArchivedAt,
		DeletedAt:   r.DeletedAt,

		ActivationSeq: r.ActivationSeq,

		CollectionGuide: r.CollectionGuide,

		GroupID:                 r.GroupID.String(),
		SortKey:                 string(r.SortKey),
		OrganizationAssignment:  OrganizationAssignment(r.Organization.Assignment),
		OrganizationID:          r.Organization.ID.String(),
		EffectiveOrganizationID: e.Organization.String(),
	}
}

// DeadlineOf renders a deadline.
func DeadlineOf(d domain.Deadline) Deadline {
	out := Deadline{Kind: DeadlineKind(d.Kind()), At: d.At(), TimeZone: d.Zone()}
	if d.Kind() == domain.DeadlineDate {
		out.Date = d.Date().String()
	}
	return out
}

// FieldErrorOf renders an invalid field. RFC 3339 has no seconds in an
// offset, and its JSON encoding drops them, which names another instant,
// so a candidate whose offset has seconds goes in UTC.
func FieldErrorOf(fe *domain.FieldError) FieldError {
	out := FieldError{Field: fe.Field, Reason: fe.Reason, Message: fe.Message}
	for _, c := range fe.Candidates {
		if _, offset := c.Zone(); offset%60 != 0 {
			c = c.UTC()
		}
		out.Candidates = append(out.Candidates, c)
	}
	return out
}

// InputOf converts a deadline a client sent into the domain's input.
func InputOf(s DeadlineSpec) domain.DeadlineInput {
	return domain.DeadlineInput{Kind: domain.DeadlineKind(s.Kind), Date: s.Date, At: s.At, Local: s.Local, TimeZone: s.TimeZone}
}

// TaskOf renders a complete task with the caller's reminders that it
// carries, and the end of a snooze when it is after now.
func TaskOf(e application.TaskEntity, now time.Time) Task {
	summary := SummaryOf(e)
	summary.SnoozedUntil = e.SnoozedUntil(now)
	r := e.Task.Record()
	return Task{
		TaskSummary:     summary,
		Details:         r.Details,
		ResumeNote:      r.Resume.Text,
		ResumeUpdatedAt: r.Resume.UpdatedAt,
		Reminders:       RemindersOf(e.Reminders),
	}
}

// TaskDetailOf renders a task as [TaskOf] does, with its contacts, its
// links and the summary of its origins.
func TaskDetailOf(d application.TaskDetail, now time.Time) TaskDetail {
	origins := d.Origins.Origins.Origins()
	out := TaskDetail{
		MergedInto: d.Identity.MergedInto.String(), IdentityPlan: d.IdentityPlan,
		Task: TaskOf(d.Task, now),
		OriginSummary: OriginSummary{
			Origins:                 make([]Origin, 0, len(origins)),
			OrganizationKeyEligible: d.Origins.OrganizationKeyEligible(d.Origins.Effective),
		},
	}
	for _, alias := range d.Identity.Aliases {
		out.Aliases = append(out.Aliases, alias.String())
	}
	for _, o := range origins {
		out.OriginSummary.Origins = append(out.OriginSummary.Origins,
			Origin{Scope: OriginScope(o.Scope), OrganizationID: o.Organization.String()})
	}
	out.Contacts = make([]TaskContact, 0, len(d.Contacts))
	for i := range d.Contacts {
		out.Contacts = append(out.Contacts, TaskContactOf(d.Contacts[i]))
	}
	out.Links = make([]TaskLink, 0, len(d.Links))
	for i := range d.Links {
		l := TaskLinkOf(d.Links[i])
		l.TargetDeleted = slices.Contains(d.DeletedTargets, d.Links[i].ID())
		out.Links = append(out.Links, l)
	}
	out.OrganizationAssignedBy = assignedByOf(d.OrganizationOverride)
	return out
}

// assignedByOf renders the author of an organization override: an MCP
// client by its name, and a local program as the user, since its name
// proves nothing. The core never assigns an organization on its own, so
// a system author has no rendering and the member is left out.
func assignedByOf(o *domain.FieldOverride) *OrganizationAssignedBy {
	if o == nil {
		return nil
	}
	r := o.Record()
	switch r.Author.Kind {
	case domain.ClientMCP:
		return &OrganizationAssignedBy{ActorKind: AssignerClient, ClientName: r.Author.ClientName, At: r.At}
	case domain.ClientLocal, domain.ClientChannel:
		// A channel acts for its owner, whose peer the core verified.
		return &OrganizationAssignedBy{ActorKind: AssignerUser, At: r.At}
	case domain.ClientSystem:
	}
	return nil
}

// MutationOf renders a command result, a task in it as [TaskOf] does.
func MutationOf(res application.MutationResult, now time.Time) MutationResult {
	out := MutationResult{
		Outcome:   Outcome(res.Outcome),
		Replayed:  res.Replayed,
		Command:   res.CommandType,
		CommitSeq: res.CommitSeq,
		Affected:  affectedOf(res.Affected),

		AffectedTruncated: res.AffectedTruncated,
		StaleState:        staleStateOf(res),
	}
	// No entity at all is a replay whose stored result was pruned. The
	// switch names every kind of entity, so a kind added later fails the
	// exhaustive check until it is mapped here. The core returns entities
	// as values; the pointer types implement the interface too and map to
	// nothing.
	switch e := res.Entity.(type) {
	case application.TaskEntity:
		task := TaskOf(e, now)
		out.Task = &task
	case application.GroupEntity:
		group := GroupOf(e)
		out.Group = &group
	case application.OrganizationEntity:
		org := OrganizationOf(e.Organization)
		out.Organization = &org
	case application.ContactEntity:
		contact := ContactOf(e.Contact)
		out.Contact = &contact
	case application.ProposalEntity:
		proposal := ProposalOf(e.Proposal)
		out.Proposal = &proposal
	case application.SourceScheduleEntity:
		s := SourceScheduleOf(e.Schedule)
		out.SourceSchedule = &s
	case application.SourceConnectionEntity:
		conn := SourceConnectionOf(e.Connection)
		out.SourceConnection = &conn
	case application.FlowEntity:
		flow := FlowSelectionOf(e)
		out.Flow = &flow
	case application.ContextItemEntity:
		item := ContextItemOf(e.Item)
		out.ContextItem = &item
	case application.ReviewEntity:
		review := ReviewConditionOf(e.Review)
		out.Review = &review
	case application.AssistancePolicy, application.AttentionRule:
		out.setPreference(e)
	case application.ContextSeenEntity:
		out.ContextSeen = &ContextSeen{
			Kind: ContextKind(e.Target.Kind()), TargetID: e.Target.ID(), ChangeIDs: e.ChangeIDs, Marked: e.Marked,
		}
	case application.ChannelEntity:
		channel := ChannelOf(e)
		out.Channel = &channel
	case application.CredentialEntity, *application.TaskEntity, *application.GroupEntity,
		*application.OrganizationEntity, *application.ContactEntity,
		*application.ProposalEntity, *application.ChannelEntity, *application.CredentialEntity,
		*application.SourceScheduleEntity, *application.SourceConnectionEntity, *application.FlowEntity, *application.ContextItemEntity,
		*application.ReviewEntity, *application.ContextSeenEntity, *application.AttentionRule, *application.AssistancePolicy:
		// Credential methods have their own results.
	}
	out.Refetch = refetchOf(res)
	return out
}

func (out *MutationResult) setPreference(e any) {
	switch v := e.(type) {
	case application.AssistancePolicy:
		out.Assistance = &v
	case application.AttentionRule:
		out.Attention = &v
	}
}

func refetchOf(res application.MutationResult) []Ref {
	var refs []Ref
	for _, r := range res.Refetch {
		refs = append(refs, Ref(r))
	}
	return refs
}

func affectedOf(changes []application.Affected) []Affected {
	out := make([]Affected, 0, len(changes))
	for _, change := range changes {
		out = append(out, Affected{Kind: change.Kind, ID: change.ID, Revision: int64(change.Revision)})
	}
	return out
}

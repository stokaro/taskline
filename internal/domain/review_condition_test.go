package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

const reviewedID = "7bed8af9-9780-4124-ba8e-ac522d2cbb5c"

func parsed[T any](c *qt.C, parse func(string) (T, error)) T {
	c.Helper()
	id, err := parse(reviewedID)
	c.Assert(err, qt.IsNil)
	return id
}

func evidenceRef(c *qt.C, revision domain.Revision) domain.EvidenceRef {
	c.Helper()
	return domain.EvidenceRef{Evidence: parsed(c, domain.ParseEvidenceID), Revision: revision}
}

func waitingReview(c *qt.C) domain.ReviewCondition {
	c.Helper()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return domain.ReviewCondition{
		ID: parsed(c, domain.ParseReviewConditionID), Workspace: parsed(c, domain.ParseWorkspaceID), Task: parsed(c, domain.ParseTaskID),
		Recipient: parsed(c, domain.ParsePrincipalID), Revision: 1, State: domain.ReviewWaiting, ReviewAt: at.Add(time.Hour), TimeZone: "UTC",
		StartedAt: at, UpdatedAt: at,
	}
}

func TestReviewFallsDueAtItsTime(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := waitingReview(c)
	c.Assert(r.StatusAt(r.ReviewAt.Add(-time.Nanosecond)), qt.Equals, domain.ReviewWaiting)
	c.Assert(r.StatusAt(r.ReviewAt), qt.Equals, domain.ReviewDue)
	r.State = domain.ReviewSatisfied
	c.Assert(r.StatusAt(r.ReviewAt), qt.Equals, domain.ReviewSatisfied)
}

func TestStoredReviewsAreChecked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	by := parsed(c, domain.ParsePrincipalID)
	for name, tc := range map[string]struct {
		edit  func(*domain.ReviewCondition)
		field string
	}{
		"waiting":               {func(*domain.ReviewCondition) {}, ""},
		"no ID":                 {func(r *domain.ReviewCondition) { r.ID = domain.ReviewConditionID{} }, "review"},
		"no workspace":          {func(r *domain.ReviewCondition) { r.Workspace = domain.WorkspaceID{} }, "review"},
		"no task":               {func(r *domain.ReviewCondition) { r.Task = domain.TaskID{} }, "review"},
		"no recipient":          {func(r *domain.ReviewCondition) { r.Recipient = domain.PrincipalID{} }, "review"},
		"revision 0":            {func(r *domain.ReviewCondition) { r.Revision = 0 }, "review"},
		"no review time":        {func(r *domain.ReviewCondition) { r.ReviewAt = time.Time{} }, "review_at"},
		"no start":              {func(r *domain.ReviewCondition) { r.StartedAt = time.Time{} }, "review_at"},
		"updated before start":  {func(r *domain.ReviewCondition) { r.UpdatedAt = r.StartedAt.Add(-1) }, "review_at"},
		"no zone":               {func(r *domain.ReviewCondition) { r.TimeZone = "" }, "time_zone"},
		"waiting but resolved":  {func(r *domain.ReviewCondition) { r.ResolvedBy = by }, "state"},
		"waiting with evidence": {func(r *domain.ReviewCondition) { r.Evidence = evidenceRef(c, 1) }, "state"},
		"satisfied by a person": {func(r *domain.ReviewCondition) { r.State, r.ResolvedBy = domain.ReviewSatisfied, by }, ""},
		"satisfied by evidence": {func(r *domain.ReviewCondition) { r.State, r.Evidence = domain.ReviewSatisfied, evidenceRef(c, 1) }, ""},
		"satisfied by nothing":  {func(r *domain.ReviewCondition) { r.State = domain.ReviewSatisfied }, "state"},
		"evidence at revision 0": {func(r *domain.ReviewCondition) {
			r.State, r.Evidence = domain.ReviewSatisfied, evidenceRef(c, 0)
		}, "evidence"},
		"a revision of nothing":   {func(r *domain.ReviewCondition) { r.Evidence.Revision = 1 }, "evidence"},
		"canceled by a person":    {func(r *domain.ReviewCondition) { r.State, r.ResolvedBy = domain.ReviewCanceled, by }, ""},
		"canceled by nobody":      {func(r *domain.ReviewCondition) { r.State = domain.ReviewCanceled }, "state"},
		"due is never stored":     {func(r *domain.ReviewCondition) { r.State, r.ResolvedBy = domain.ReviewDue, by }, "state"},
		"an incomplete predicate": {func(r *domain.ReviewCondition) { r.Predicate.Kind = domain.ReviewReply }, "predicate"},
	} {
		r := waitingReview(c)
		tc.edit(&r)
		checkField(c, name, r.Check(), tc.field)
	}
}

func checkField(c *qt.C, name string, err error, field string) {
	c.Helper()
	if field == "" {
		c.Check(err, qt.IsNil, qt.Commentf("%s", name))
		return
	}
	c.Check(err, qt.ErrorMatches, `(?s).*\b`+field+`\b.*`, qt.Commentf("%s", name))
}

func TestReviewPredicates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	reply := domain.ReviewPredicate{
		Kind: domain.ReviewReply, Connection: parsed(c, domain.ParseSourceConnectionID), Resource: "team", Thread: "42", ExpectedActor: "Sam",
	}
	done := domain.ReviewPredicate{Kind: domain.ReviewSourceDone, Connection: reply.Connection, Resource: "team", ExternalID: "42"}
	for name, tc := range map[string]struct {
		base  domain.ReviewPredicate
		edit  func(*domain.ReviewPredicate)
		field string
	}{
		"none":                      {edit: func(*domain.ReviewPredicate) {}},
		"a reply":                   {reply, func(*domain.ReviewPredicate) {}, ""},
		"a reply of anyone":         {reply, func(p *domain.ReviewPredicate) { p.ExpectedActor = "" }, ""},
		"a reply without a thread":  {reply, func(p *domain.ReviewPredicate) { p.Thread = " " }, "predicate"},
		"a reply to an object":      {reply, func(p *domain.ReviewPredicate) { p.ExternalID = "42" }, "predicate"},
		"done":                      {done, func(*domain.ReviewPredicate) {}, ""},
		"done without an object":    {done, func(p *domain.ReviewPredicate) { p.ExternalID = " " }, "predicate"},
		"done in a thread":          {done, func(p *domain.ReviewPredicate) { p.Thread = "42" }, "predicate"},
		"done by someone":           {done, func(p *domain.ReviewPredicate) { p.ExpectedActor = "Sam" }, "predicate"},
		"an unknown kind":           {done, func(p *domain.ReviewPredicate) { p.Kind = "opened" }, "predicate"},
		"no connection":             {done, func(p *domain.ReviewPredicate) { p.Connection = domain.SourceConnectionID{} }, "predicate"},
		"no resource":               {done, func(p *domain.ReviewPredicate) { p.Resource = " " }, "predicate"},
		"the longest resource":      {done, func(p *domain.ReviewPredicate) { p.Resource = strings.Repeat("r", 500) }, ""},
		"a resource too long":       {done, func(p *domain.ReviewPredicate) { p.Resource = strings.Repeat("r", 501) }, "resource"},
		"the longest actor":         {reply, func(p *domain.ReviewPredicate) { p.ExpectedActor = strings.Repeat("a", 320) }, ""},
		"an actor too long":         {reply, func(p *domain.ReviewPredicate) { p.ExpectedActor = strings.Repeat("a", 321) }, "expected_actor"},
		"a thread too long":         {reply, func(p *domain.ReviewPredicate) { p.Thread = strings.Repeat("t", 501) }, "thread"},
		"an object name too long":   {done, func(p *domain.ReviewPredicate) { p.ExternalID = strings.Repeat("o", 501) }, "external_id"},
		"the longest object name":   {done, func(p *domain.ReviewPredicate) { p.ExternalID = strings.Repeat("o", 500) }, ""},
		"the longest thread to see": {reply, func(p *domain.ReviewPredicate) { p.Thread = strings.Repeat("t", 500) }, ""},
	} {
		p := tc.base
		tc.edit(&p)
		checkField(c, name, p.Check(), tc.field)
	}
}

// TestAReviewReminderFollowsItsReview: a removed reminder of a review is
// armed again at the next review time, but not for a closed task.
func TestAReviewReminderFollowsItsReview(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	m := planned(c, created.Add(time.Hour))
	next := created.Add(48 * time.Hour)
	armed, changed, err := m.RearmReview(next, occurrence(c, secondUUID), activeTask(c), created.Add(2*time.Hour))
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert(armed.Record().At, qt.Equals, next)
	c.Assert(armed.Record().Generation, qt.Equals, m.Record().Generation+1)

	_, changed, err = m.RearmReview(next, occurrence(c, secondUUID), apply(c, activeTask(c), domain.ActionComplete), created)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(changed, qt.IsFalse)
}

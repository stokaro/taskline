package application

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// Treat absences as unknown even when the other source has a precise instant.
// Each direction matters because a card may encounter either citation first.
func TestCompareIndependentSourceDeadlines(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	day := &Evidence{DueDate: "2026-12-10"}
	at := time.Date(2026, time.December, 10, 9, 0, 0, 0, time.UTC)
	instant := &Evidence{DueAt: at}
	unknown := &Evidence{}
	for _, known := range []*Evidence{day, instant} {
		c.Check(differentDeadlines(known, unknown), qt.IsFalse)
		c.Check(differentDeadlines(unknown, known), qt.IsFalse)
		c.Check(differentDeadlines(known, known), qt.IsFalse)
	}
	c.Check(differentDeadlines(day, instant), qt.IsTrue)
	c.Check(differentDeadlines(instant, &Evidence{DueAt: at.Add(time.Minute)}), qt.IsTrue)
	c.Check(differentDeadlines(day, &Evidence{DueDate: "2026-12-11"}), qt.IsTrue)
}

// A namespace can have an identically spelled handle with no connection
// to the same person. Only a source's own prior identity or another object
// on that connection establishes a known assignee change.
func TestCompareScopedSourceClaims(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	a, err := domain.ParseSourceConnectionID("4e8d865b-d240-40f3-b3f1-225f4943bcac")
	c.Assert(err, qt.IsNil)
	b, err := domain.ParseSourceConnectionID("c8d92a35-252b-41bc-8ab6-a83376fa8f14")
	c.Assert(err, qt.IsNil)
	source := linkedSource{current: Evidence{
		Connection: a, Status: contract.StatusDone,
		Attributes: contract.AssigneeAttributes(contract.Party{Handle: "ada"}),
	}}
	peer := linkedSource{current: Evidence{
		Connection: b, Status: contract.StatusOpen,
		Attributes: contract.AssigneeAttributes(contract.Party{Handle: "sam"}),
	}}
	check := func(closed, changed bool) {
		c.Helper()
		status, owner, deadline := source.differences([]*linkedSource{&peer})
		c.Assert([]bool{status, owner, deadline}, qt.DeepEquals, []bool{closed, changed, false})
	}
	check(true, false)
	peer.current.Connection = a
	check(true, true)
	peer.current.Status = contract.StatusDone
	check(false, true)
	peer.current.Attributes = nil
	check(false, false)
	peer.current.Attributes = source.current.Attributes
	check(false, false)
	source.current.Attributes = nil
	check(false, false)
}

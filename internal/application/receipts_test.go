package application_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// storedResults reads the stored results of an earlier build that
// testdata/receipts/<dir> pins, by command type.
func storedResults(c *qt.C, dir string) map[string][]byte {
	c.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "receipts", dir, "*.json"))
	c.Assert(err, qt.IsNil)
	out := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Clean(p))
		c.Assert(err, qt.IsNil)
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = b
	}
	return out
}

// TestStoredResultsOfEarlierBuilds decodes the receipt results that the
// schema 2, 3 and 5 builds wrote (testdata/receipts/README.md) by their
// command types, as a replay and the upgrade check do, and checks the
// tasks they hold: a result without the members later builds added
// decodes to their defaults, no deadline included, the pin of a schema 5
// result is kept, and the old spelling of the canceled status reads as
// the current one.
func TestStoredResultsOfEarlierBuilds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	schema2, schema3, schema5 := storedResults(c, "schema2"), storedResults(c, "schema3"), storedResults(c, "schema5")
	// Schema 5 added tasks.update, schema 8 tasks.move, schema 9
	// tasks.assign_organization, schema 12 the commands on a task's
	// contacts and links the reminder commands in schema 15 and the identity commands in schema 42. Schema 3
	// stored a result for every other command type.
	later := []string{
		application.CommandUpdateTask, application.CommandMoveTask, application.CommandAssignTaskOrganization,
		application.CommandMergeTasks, application.CommandSplitTasks,
		application.CommandAddTaskLink, application.CommandUpdateTaskLink, application.CommandRemoveTaskLink,
		application.CommandAddTaskContact, application.CommandRemoveTaskContact,
		application.CommandSnoozeTask, application.CommandEndSnooze,
	}
	c.Assert(slices.Sorted(maps.Keys(schema3)), qt.DeepEquals,
		slices.DeleteFunc(application.ResultCommandTypes(), func(s string) bool {
			return slices.Contains(later, s) || !strings.HasPrefix(s, "tasks.")
		}))
	c.Assert(schema2, qt.HasLen, 3)
	c.Assert(slices.Sorted(maps.Keys(schema5)), qt.DeepEquals, []string{application.CommandCreateTask, application.CommandUpdateTask})

	type want struct {
		status     domain.Status
		revision   domain.Revision
		activation int64
		archived   bool
		deleted    bool
		pinned     bool
	}
	cases := map[string]map[string]want{
		"schema2": {
			"tasks.create":   {domain.StatusOpen, 1, 1, false, false, false},
			"tasks.complete": {domain.StatusCompleted, 2, 1, false, false, false},
			"tasks.cancel":   {domain.StatusCanceled, 2, 1, false, false, false},
		},
		"schema3": {
			"tasks.create":     {domain.StatusOpen, 1, 1, false, false, false},
			"tasks.complete":   {domain.StatusCompleted, 2, 1, false, false, false},
			"tasks.reopen":     {domain.StatusOpen, 3, 2, false, false, false},
			"tasks.set_status": {domain.StatusInProgress, 4, 2, false, false, false},
			"tasks.cancel":     {domain.StatusCanceled, 5, 2, false, false, false},
			"tasks.archive":    {domain.StatusCanceled, 6, 2, true, false, false},
			"tasks.unarchive":  {domain.StatusCanceled, 7, 2, false, false, false},
			"tasks.delete":     {domain.StatusCanceled, 8, 2, false, true, false},
			"tasks.restore":    {domain.StatusCanceled, 9, 2, false, false, false},
		},
		"schema5": {
			"tasks.create": {domain.StatusOpen, 1, 1, false, false, true},
			"tasks.update": {domain.StatusOpen, 2, 1, false, false, true},
		},
	}
	for dir, results := range map[string]map[string][]byte{"schema2": schema2, "schema3": schema3, "schema5": schema5} {
		for command, b := range results {
			comment := qt.Commentf("%s/%s", dir, command)
			c.Assert(application.CheckReceipt(application.Receipt{CommandType: command, Result: b}), qt.IsNil, comment)
			e, err := application.DecodeResult(command, b)
			c.Assert(err, qt.IsNil, comment)
			r := application.MutationResult{Entity: e}.Task().Record()
			w, ok := cases[dir][command]
			c.Assert(ok, qt.IsTrue, comment)
			c.Assert(want{r.Status, r.Revision, r.ActivationSeq, !r.ArchivedAt.IsZero(), !r.DeletedAt.IsZero(), r.Pinned}, qt.Equals, w, comment)
			c.Assert(r.CreatedAt.Location(), qt.Equals, time.UTC, comment)
			c.Assert(r.Deadline, qt.Equals, domain.Deadline{}, comment)
			// No place and no organization: Inbox, no sort key and the
			// inherited organization, which is personal in Inbox.
			type place struct {
				group domain.GroupID
				key   domain.SortKey
				org   domain.TaskOrganization
			}
			c.Assert(place{r.GroupID, r.SortKey, r.Organization}, qt.Equals, place{org: domain.Inherited()}, comment)
			c.Assert(e, qt.CmpEquals(cmpDomain),
				application.Entity(application.TaskEntity{Task: application.MutationResult{Entity: e}.Task()}), comment)
		}
	}
	// The file pins the spelling the schema 2 build stored.
	c.Assert(string(schema2["tasks.cancel"]), qt.Contains, `"status":"cancelled"`) //nolint:misspell // the stored spelling
	c.Assert(string(schema2["tasks.complete"]), qt.Not(qt.Contains), "activation_seq")
	// The edit of schema 5 is kept as it was written: the cleared excerpt
	// is left out, and the result has no deadline member.
	e, err := application.DecodeResult(application.CommandUpdateTask, schema5["tasks.update"])
	c.Assert(err, qt.IsNil)
	r := application.MutationResult{Entity: e}.Task().Record()
	c.Assert([]string{r.Title, r.Excerpt, r.Details, string(r.Urgency)}, qt.DeepEquals,
		[]string{"Edited by schema 5", "", "Some details", string(domain.UrgencyUrgent)})
	c.Assert(string(schema5["tasks.update"]), qt.Not(qt.Contains), "deadline")
}

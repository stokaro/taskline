package cli_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (f *fakeCore) MergeTasks(_ context.Context, _ application.Actor, cmd application.ChangeTaskIdentity,
) (application.MutationResult, error) {
	return f.identityRequest(cmd, application.CommandMergeTasks)
}

func (f *fakeCore) SplitTasks(_ context.Context, _ application.Actor, cmd application.ChangeTaskIdentity,
) (application.MutationResult, error) {
	return f.identityRequest(cmd, application.CommandSplitTasks)
}

func (f *fakeCore) identityRequest(cmd application.ChangeTaskIdentity, method string) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.identity = append(f.identity, cmd)
	return f.change(cmd.Canonical, cmd.CanonicalRevision, method, func(t domain.Task) (domain.Task, bool, error) {
		return t, true, nil
	})
}

func TestIdentityCommandsRequireBothPreviews(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	a := addTask(c, f, 1, "Root", domain.GroupID{})
	b := addTask(c, f, 2, "Member", domain.GroupID{})
	h.fails("task", "merge", a, b, "--member-revision", "1", "--keep-canonical")
	h.fails("task", "merge", a, b, "--revision", "1", "--member-revision", "0", "--keep-canonical")
	h.fails("task", "merge", a, b, "--revision", "1", "--member-revision", "1")
	h.fails("task", "split", a, b, "--revision", "1")
	c.Assert(f.identity, qt.HasLen, 0)
	h.ok("task", "merge", a, b, "--revision", "1", "--member-revision", "1", "--member-plan", "preview", "--keep-canonical")
	h.ok("task", "split", a, b, "--revision", "1", "--member-revision", "2")
	c.Assert(f.identity, qt.HasLen, 2)
	for i, cmd := range f.identity {
		c.Assert(cmd.Canonical.String(), qt.Equals, a)
		c.Assert(cmd.CanonicalRevision, qt.Equals, domain.Revision(1))
		c.Assert(cmd.Member.String(), qt.Equals, b)
		c.Assert(cmd.MemberRevision, qt.Equals, domain.Revision(i+1))
		c.Assert(cmd.KeepCanonical, qt.Equals, i == 0)
	}
	c.Assert(f.identity[0].MemberPlan, qt.Equals, "preview")
	c.Assert(f.identity[1].MemberPlan, qt.Equals, "")
}

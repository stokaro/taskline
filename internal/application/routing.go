package application

import (
	"context"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// MaxRoutedTasks is the most tasks one inference call may carry.
const MaxRoutedTasks = 100

// RouteTasks is an inference call over tasks to route: the tasks it
// carries, in the order it sends them, and who runs it, with which model
// and endpoint.
type RouteTasks struct {
	Workspace domain.WorkspaceID
	Tasks     []domain.TaskID
	// Principal is the execution principal the call runs for.
	Principal domain.PrincipalID
	Model     string
	Endpoint  string
}

// TaskRoute is the routing of an inference call over tasks: the decision
// and the notes its grants are bound to, one for each task in the order
// asked. A dispatch sends exactly these notes and redeems a grant with
// them ([keyrouting.Grant.Redeem]).
type TaskRoute struct {
	Decision keyrouting.Decision
	Notes    []keyrouting.Note
}

// RouteTasks decides which credentials may process an inference call over
// the tasks ([keyrouting.Decide]). It reads each task with its links and
// contacts, the origins of its content and the workspace's credential
// eligibilities in one read transaction, so a task assigned to another
// organization while it routes is routed either wholly before or wholly
// after the change, never with its old organization against the
// credentials read after it. The note of each task is its ID, its origins
// and its content as the call sends it ([taskContent]). The actor needs
// the read scope, since the call reads the tasks' content; an unknown task
// is [ErrNotFound] and an invalid query an error classified
// [domain.ErrValidation], neither with a decision.
func (s *Service) RouteTasks(ctx context.Context, actor Actor, q RouteTasks) (TaskRoute, error) {
	if err := checkRouteTasks(q); err != nil {
		return TaskRoute{}, err
	}
	var out TaskRoute
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		notes := make([]keyrouting.Note, 0, len(q.Tasks))
		for _, id := range q.Tasks {
			d, err := readTaskDetail(ctx, tx, q.Workspace, id)
			if err != nil {
				return err
			}
			notes = append(notes, keyrouting.Note{ID: id.String(), Origins: d.Origins, Content: taskContent(d)})
		}
		creds, err := tx.CredentialEligibilities(ctx, q.Workspace)
		if err != nil {
			return err
		}
		d, err := keyrouting.Decide(creds, keyrouting.Request{
			Workspace: q.Workspace, Principal: q.Principal, Model: q.Model, Endpoint: q.Endpoint, Notes: notes,
		})
		out = TaskRoute{Decision: d, Notes: notes}
		return err
	})
	if err != nil {
		return TaskRoute{}, err
	}
	return out, nil
}

// checkRouteTasks refuses a query without a workspace, with no task, more
// than [MaxRoutedTasks] tasks or a task twice. The router checks the rest
// of the call.
func checkRouteTasks(q RouteTasks) error {
	switch {
	case q.Workspace.IsZero():
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case len(q.Tasks) == 0:
		return domain.Invalid("tasks", domain.ReasonRequired, "the call carries no task")
	case len(q.Tasks) > MaxRoutedTasks:
		return domain.Invalid("tasks", domain.ReasonTooMany,
			"the call carries "+strconv.Itoa(len(q.Tasks))+" tasks; the limit is "+strconv.Itoa(MaxRoutedTasks))
	}
	seen := make(map[domain.TaskID]bool, len(q.Tasks))
	for i, id := range q.Tasks {
		field := "tasks[" + strconv.Itoa(i) + "]"
		switch {
		case id.IsZero():
			return domain.Invalid(field, domain.ReasonRequired, "the task ID is missing")
		case seen[id]:
			return domain.Invalid(field, domain.ReasonInvalidValue, "the call carries task "+id.String()+" twice")
		}
		seen[id] = true
	}
	return nil
}

// taskContent is a task as an inference call sends it: its title, excerpt
// and details, then each link as its kind, target and label, and each
// contact as its role and display name, one per line, in their order.
// Everything the call may send of the task is in it, so a grant bound to
// it covers the whole of what the call carries.
func taskContent(d TaskDetail) string {
	r := d.Task.Task.Record()
	var b strings.Builder
	for _, s := range []string{r.Title, r.Excerpt, r.Details} {
		b.WriteString(s)
		b.WriteByte('\n')
	}
	for i := range d.Links {
		l := d.Links[i].Record()
		b.WriteString("link " + string(l.Kind) + " " + l.Target + " " + l.Label + "\n")
	}
	for i := range d.Contacts {
		b.WriteString("contact " + string(d.Contacts[i].Relation.Record().Role) + " " + d.Contacts[i].DisplayName + "\n")
	}
	return b.String()
}

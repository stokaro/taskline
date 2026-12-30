package application

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// MaxRoutedTasks is the most tasks one inference call may carry.
const MaxRoutedTasks = 100

// RouteTasks is an inference call over tasks to route: the tasks it
// carries, in the order it sends them, and who runs it, with which model
// and endpoint.
type RouteTasks struct {
	// MCP selects one owner-configured connection for a bounded API tool run.
	MCP domain.SourceConnectionID
	// ToolContent is the inventory or result read by the core, never a client parameter.
	ToolContent string
	Reanalysis  string
	Workspace   domain.WorkspaceID
	Tasks       []domain.TaskID
	Proposal    ProposalSelection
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

// ErrAnalysisStale means that a note or key binding changed during analysis.
var ErrAnalysisStale = errx.NewSentinel("the notes or key binding changed during analysis")

// RouteTasks decides which credentials may process an inference call over
// the tasks ([keyrouting.Decide]). It reads each note's text,
// content origins and the workspace's credential
// eligibilities in one read transaction, so a task assigned to another
// organization while it routes is routed either wholly before or wholly
// after the change, never with its old organization against the
// credentials read after it. The note of each task is its ID, its origins
// and its content as the call sends it ([readRoutedNote]). The actor needs
// the read scope, since the call reads the tasks' content. An MCP client
// routes only calls that run for its own principal; the owner may name
// another execution principal, such as a flow's, and an MCP client that
// does gets [ErrForbidden]. An unknown task is [ErrNotFound] and an
// invalid query an error classified [domain.ErrValidation], neither with
// a decision.
func (s *Service) RouteTasks(ctx context.Context, actor Actor, q RouteTasks) (TaskRoute, error) {
	if err := checkRouteTasks(q); err != nil {
		return TaskRoute{}, err
	}
	if !actor.Client.IsZero() && q.Principal != actor.Principal {
		return TaskRoute{}, errForbidden("an MCP client routes calls only for its own principal")
	}
	var out TaskRoute
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		notes, err := routedNotes(ctx, tx, q)
		if err != nil {
			return err
		}
		if !q.MCP.IsZero() {
			if !actor.Client.IsZero() || !q.Proposal.ID.IsZero() {
				return ErrForbidden
			}
			extra, routeErr := mcpNote(ctx, tx, q.Workspace, q.MCP, q.ToolContent, notes)
			if routeErr != nil {
				return routeErr
			}
			notes = append(notes, extra)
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

func routedNotes(ctx context.Context, tx ReadTx, q RouteTasks) ([]keyrouting.Note, error) {
	var notes []keyrouting.Note
	if !q.Proposal.ID.IsZero() {
		return proposalNotes(ctx, tx, q)
	}
	for _, id := range q.Tasks {
		note, err := readRoutedNote(ctx, tx, q.Workspace, id)
		if err != nil {
			return nil, err
		}
		notes = append(notes, note)
	}
	return notes, nil
}

// AnalysisBinding identifies the credential and generation that produced an
// analysis result. Manual credential controls invalidate earlier bindings.
type AnalysisBinding struct {
	Credential          domain.CredentialID
	EligibilityRevision domain.Revision
	Generation          int64
}

// VerifyAnalysisResult checks the exact notes and still-authorized key
// binding from one committed snapshot before returning a result.
func (s *Service) VerifyAnalysisResult(ctx context.Context, ws domain.WorkspaceID, notes []keyrouting.Note, binding AnalysisBinding) error {
	return s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		return s.verifyAnalysisResult(ctx, tx, ws, notes, binding)
	})
}

func (s *Service) verifyAnalysisResult(
	ctx context.Context, tx ReadTx, ws domain.WorkspaceID, notes []keyrouting.Note, binding AnalysisBinding,
) error {
	if err := verifyAnalysisNotes(ctx, tx, ws, notes); err != nil {
		return err
	}
	if err := verifyCredentialBinding(ctx, tx, ws, binding.Credential, binding.EligibilityRevision); err != nil {
		return err
	}
	managed, err := tx.ManagedCredential(ctx, ws, binding.Credential)
	if err != nil {
		return err
	}
	if managed.Control.Generation() != binding.Generation || managed.Control.StateAt(s.now()) != domain.CredentialEnabled {
		return ErrAnalysisStale
	}
	return nil
}

func verifyAnalysisNotes(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, notes []keyrouting.Note) error {
	for i, sent := range notes {
		now, err := currentRoutedNote(ctx, tx, ws, notes, i)
		if err != nil {
			return err
		}
		if now.ID != sent.ID || now.Revision != sent.Revision || now.Content != sent.Content || now.Origins.Effective != sent.Origins.Effective ||
			!slices.Equal(now.Origins.Origins.Origins(), sent.Origins.Origins.Origins()) {
			return errx.ClassifyNew("the note changed since it was selected for analysis", ErrAnalysisStale)
		}
	}
	return nil
}

// RouteAcquisition is an acquisition to route: a selected resource of a
// source connection, the capability the job uses, and the tasks whose
// content the job sends to the source, such as a search query built from
// them, in the order it sends them. Tasks is empty for a job that sends no
// content, as a scheduled scan does.
type RouteAcquisition struct {
	Gathering  bool
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	Capability domain.AcquisitionCapability
	Tasks      []domain.TaskID
}

// RouteAcquisition selects the access profile that may run the
// acquisition ([keyrouting.SelectAcquisition]). It reads the origins of
// each task and the connection, the profiles and the organizations'
// personal sources settings in one read transaction, so a task assigned
// to another organization while it routes is judged wholly before or
// wholly after the change. The actor needs the read scope, since the job
// sends the tasks' content. A refusal is an error classified
// [keyrouting.ErrAcquisitionRefused]; an unknown task is [ErrNotFound]
// and an invalid query an error classified [domain.ErrValidation].
func (s *Service) RouteAcquisition(ctx context.Context, actor Actor, q RouteAcquisition) (keyrouting.AcquisitionGrant, error) {
	if q.Workspace.IsZero() {
		return keyrouting.AcquisitionGrant{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if err := checkTaskList(q.Tasks); err != nil {
		return keyrouting.AcquisitionGrant{}, err
	}
	var out keyrouting.AcquisitionGrant
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		content := make([]domain.NoteOrigins, 0, len(q.Tasks))
		for _, id := range q.Tasks {
			d, err := readTaskDetail(ctx, tx, q.Workspace, id)
			if err != nil {
				return err
			}
			if err := checkGatherPolicy(ctx, tx, q, d.Task.Task); err != nil {
				return err
			}
			content = append(content, d.Origins)
		}
		g, err := keyrouting.SelectAcquisition(ctx, tx, keyrouting.AcquisitionRequest{
			Workspace: q.Workspace, Connection: q.Connection, Resource: q.Resource, Capability: q.Capability, Content: content,
		})
		out = g
		return err
	})
	if err != nil {
		return keyrouting.AcquisitionGrant{}, err
	}
	return out, nil
}

// checkRouteTasks refuses a query without a workspace, with no task, more
// than [MaxRoutedTasks] tasks or a task twice. The router checks the rest
// of the call.
func checkRouteTasks(q RouteTasks) error {
	if q.Workspace.IsZero() {
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if !q.Proposal.ID.IsZero() {
		if q.Proposal.Revision < 1 || q.Proposal.EvidenceRevision < 1 || len(q.Tasks) > 1 ||
			(len(q.Tasks) == 1) != (q.Proposal.ContextRevision > 0) {
			return domain.Invalid("proposal_id", domain.ReasonInvalidValue, "select both revisions and at most one context task")
		}
		return checkTaskList(q.Tasks)
	}
	if len(q.Tasks) == 0 {
		return domain.Invalid("tasks", domain.ReasonRequired, "the call carries no task")
	}
	return checkTaskList(q.Tasks)
}

// checkTaskList refuses more than [MaxRoutedTasks] tasks, a zero task ID
// or a task twice.
func checkTaskList(tasks []domain.TaskID) error {
	if len(tasks) > MaxRoutedTasks {
		return domain.Invalid("tasks", domain.ReasonTooMany,
			"the call carries "+strconv.Itoa(len(tasks))+" tasks; the limit is "+strconv.Itoa(MaxRoutedTasks))
	}
	seen := make(map[domain.TaskID]bool, len(tasks))
	for i, id := range tasks {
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

// readRoutedNote encloses the selected task's own text and provenance.
// Linked records and shared contact data need their own origin tracking
// before they can be added to model context.
func readRoutedNote(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (keyrouting.Note, error) {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return keyrouting.Note{}, err
	}
	if !task.Record().DeletedAt.IsZero() {
		return keyrouting.Note{}, errNotFound("note")
	}
	entity, err := taskEntity(ctx, tx, task)
	if err != nil {
		return keyrouting.Note{}, err
	}
	origins, err := noteOrigins(ctx, tx, entity, false)
	if err != nil {
		return keyrouting.Note{}, err
	}
	r := task.Record()
	return keyrouting.Note{
		ID: id.String(), Revision: task.Revision(), Origins: origins,
		Content: strings.Join([]string{r.Title, r.Excerpt, r.Details, ""}, "\n"),
	}, nil
}

func checkGatherPolicy(ctx context.Context, tx ReadTx, q RouteAcquisition, task domain.Task) error {
	if !q.Gathering {
		return nil
	}
	if task.Deleted() {
		return ErrNotFound
	}
	_, scheduled, err := tx.SourceSchedule(ctx, q.Workspace, q.Connection, q.Resource)
	if err != nil {
		return err
	}
	if scheduled {
		return ErrForbidden
	}
	policy, err := tx.AssistancePolicy(ctx, q.Workspace, task.GroupID())
	if err != nil {
		return err
	}
	if !policy.AllowsSource(q.Connection) {
		return ErrForbidden
	}
	return nil
}

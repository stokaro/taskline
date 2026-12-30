package application

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

const guideDeadline = "deadline"

// GuideChoice records only an ordered selection of predefined questions.
// Neither free-form model output nor a second copy of the note is stored.
type GuideChoice struct {
	Fields       []string
	RunID        string
	CredentialID string
}

// Check rejects malformed results before publication and again on read.
func (g GuideChoice) Check() error {
	if _, err := domain.ParseRunID(g.RunID); err != nil {
		return err
	}
	if _, err := domain.ParseCredentialID(g.CredentialID); err != nil {
		return err
	}
	if len(g.Fields) == 0 || len(g.Fields) > 5 {
		return errors.New("select one to five checklist fields")
	}
	seen := map[string]bool{}
	for _, v := range g.Fields {
		switch v {
		case "link", "assignee", guideDeadline, "requester", "thread", "issue", "document", "decision":
		default:
			return errors.New("unrecognized checklist field")
		}
		if seen[v] {
			return errors.New("repeated checklist field")
		}
		seen[v] = true
	}
	return nil
}

// CollectItem is a question for the person, never a suggested edit.
type CollectItem struct {
	Field     string `json:"field"`
	Collected bool   `json:"collected"`
}

// CollectionGuide reports the checklist for exactly this task revision.
type CollectionGuide struct {
	Revision domain.Revision `json:"revision"`
	GroupID  string          `json:"group_id,omitzero"`
	Items    []CollectItem   `json:"items"`
	RunID    string          `json:"run_id,omitzero"`
}

// CollectionGuide derives current completion from the source links, people
// and deadline. It never makes a provider request or acknowledges a change.
func (s *Service) CollectionGuide(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.TaskID) (CollectionGuide, error) {
	var out CollectionGuide
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		d, err := readTaskDetail(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		task := d.Task.Task
		out.Revision, out.GroupID = task.Revision(), task.GroupID().String()
		note, err := readRoutedNote(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		choice, err := tx.Guide(ctx, ws, id, keyrouting.NoteDigest([]keyrouting.Note{note}))
		if err != nil {
			return err
		}
		if task.Deleted() {
			return ErrNotFound
		}
		policy, err := tx.AssistancePolicy(ctx, ws, task.GroupID())
		if err != nil {
			return err
		}
		fields := guideTemplate(task)
		if choice.RunID != "" && !slices.Contains(policy.Excluded, "key/"+choice.CredentialID) {
			fields, out.RunID = choice.Fields, choice.RunID
		}
		out.Items = collectionItems(d, fields)
		return nil
	})
	return out, err
}

func guideTemplate(task domain.Task) []string {
	r := task.Record()
	input := strings.ToLower(r.Title + " " + r.Details)
	fields := []string{"link", "assignee", guideDeadline}
	switch {
	case strings.Contains(input, "slack"), strings.Contains(input, "thread"), strings.Contains(input, "переписк"):
		fields[0] = "thread"
	case strings.Contains(input, "jira"), strings.Contains(input, "github"), strings.Contains(input, "тикет"):
		fields[0] = "issue"
	case strings.Contains(input, "document"), strings.Contains(input, "документ"):
		fields[0] = "document"
	}
	if !task.GroupID().IsZero() {
		fields = append(fields, "requester")
	}
	return fields
}

func collectionItems(d TaskDetail, fields []string) []CollectItem {
	done := map[string]bool{guideDeadline: d.Task.Task.Deadline().Kind() != domain.DeadlineNone}
	for i := range d.Links {
		link := &d.Links[i]
		v := link.Record()
		if v.Kind == domain.LinkTaskReference {
			continue
		}
		done["link"] = true
		switch {
		case strings.Contains(v.Target, "slack.com/"), strings.Contains(v.Target, "mail.google.com/"):
			done["thread"] = true
		case strings.Contains(v.Target, "/issues/"), strings.Contains(v.Target, "/browse/"):
			done["issue"] = true
		default:
			done["document"] = true
		}
	}
	for i := range d.Contacts {
		person := &d.Contacts[i]
		done[string(person.Relation.Record().Role)] = true
	}
	done["decision"] = d.Task.Task.Record().Details != ""
	out := make([]CollectItem, len(fields))
	for i, f := range fields {
		out[i] = CollectItem{Field: f, Collected: done[f]}
	}
	return out
}

// PublishGuide binds the selection to the exact authorized note and current
// key in the same transaction that writes the derived checklist.
func (s *Service) PublishGuide(ctx context.Context, actor Actor, ws domain.WorkspaceID, route TaskRoute,
	binding AnalysisBinding, g GuideChoice,
) error {
	if !actor.Client.IsZero() || len(route.Notes) != 1 || g.CredentialID != binding.Credential.String() ||
		!routeHasCredential(route, binding.Credential) {
		return ErrForbidden
	}
	if err := g.Check(); err != nil {
		return err
	}
	id, err := domain.ParseTaskID(route.Notes[0].ID)
	if err != nil {
		return err
	}
	return s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeWrite); err != nil {
			return err
		}
		if err := s.verifyAnalysisResult(ctx, tx, ws, route.Notes, binding); err != nil {
			return err
		}
		if err := checkGuideKey(ctx, tx, ws, id, binding.Credential); err != nil {
			return err
		}
		return tx.SaveGuide(ctx, ws, id, keyrouting.NoteDigest(route.Notes), g)
	})
}

func checkGuideKey(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, key domain.CredentialID) error {
	task, err := tx.Task(ctx, ws, id)
	if err != nil {
		return err
	}
	if task.Deleted() {
		return ErrNotFound
	}
	policy, err := tx.AssistancePolicy(ctx, ws, task.GroupID())
	if err != nil {
		return err
	}
	if !policy.AllowsKey(key) {
		return ErrForbidden
	}
	return nil
}

// GuideRoutes orders eligible API identities for a checklist. The user's
// exclusions may narrow a grant. They cannot make another key eligible.
func (s *Service) GuideRoutes(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.TaskID) ([]TaskRoute, error) {
	if !actor.Client.IsZero() {
		return nil, ErrForbidden
	}
	var routes []TaskRoute
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeWrite); err != nil {
			return err
		}
		task, err := tx.Task(ctx, ws, id)
		if err != nil {
			return err
		}
		if task.Deleted() {
			return ErrNotFound
		}
		policy, err := tx.AssistancePolicy(ctx, ws, task.GroupID())
		if err != nil {
			return err
		}
		note, err := readRoutedNote(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		creds, err := s.credentialStatuses(ctx, tx, ws)
		if err != nil {
			return err
		}
		routes, err = eligibleGuides(ws, actor, note, creds, policy)
		return err
	})
	return routes, err
}

func eligibleGuides(ws domain.WorkspaceID, actor Actor, note keyrouting.Note,
	creds []CredentialStatus, policy AssistancePolicy,
) ([]TaskRoute, error) {
	var routes []TaskRoute
	slices.SortStableFunc(creds, func(a, b CredentialStatus) int {
		return cmp.Compare(a.Credential.Control.Record().Priority, b.Credential.Control.Record().Priority)
	})
	for i := range creds {
		c := &creds[i]
		if !c.Availability.Usable || !policy.AllowsKey(c.Eligibility.ID()) {
			continue
		}
		route, err := guideRoute(ws, actor, note, c.Eligibility)
		if err != nil {
			return nil, err
		}
		if len(route.Decision.Grants()) != 0 {
			routes = append(routes, route)
		}
	}
	return routes, nil
}

func guideRoute(ws domain.WorkspaceID, actor Actor, note keyrouting.Note, cred domain.CredentialEligibility) (TaskRoute, error) {
	rec := cred.Record()
	for _, endpoint := range rec.Endpoints {
		if !strings.HasPrefix(endpoint, "https://") {
			continue
		}
		notes := []keyrouting.Note{note}
		decision, err := keyrouting.Decide([]domain.CredentialEligibility{cred}, keyrouting.Request{
			Workspace: ws, Principal: actor.Principal, Notes: notes, Model: rec.Models[0], Endpoint: endpoint,
		})
		return TaskRoute{Decision: decision, Notes: notes}, err
	}
	return TaskRoute{}, nil
}

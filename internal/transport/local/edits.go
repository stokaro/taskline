package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func (s *Server) updateTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ch, errs := changeOf(p.ChangeTaskParams, nil)
	patch := domain.TaskPatch{
		Title:    patchOf(p.Title, same[string]),
		Excerpt:  patchOf(p.Excerpt, same[string]),
		Details:  patchOf(p.Details, same[string]),
		Urgency:  patchOf(p.Urgency, func(v ipc.Urgency) domain.Urgency { return domain.Urgency(v) }),
		Pinned:   patchOf(p.Pinned, same[bool]),
		Deadline: patchOf(p.Deadline, ipc.InputOf),
	}
	var proof *domain.EvidenceRef
	if p.DeadlineEvidence != nil {
		var id domain.EvidenceID
		id, errs = parse(errs, "deadline_evidence.evidence_id", p.DeadlineEvidence.EvidenceID, domain.ParseEvidenceID)
		proof = &domain.EvidenceRef{Evidence: id, Revision: domain.Revision(p.DeadlineEvidence.Revision)}
	}
	if len(errs) > 0 {
		// The command layer never sees this request, so its other invalid
		// members are reported here, with the identifiers
		// (docs/api-and-mcp.md).
		return nil, domain.JoinInvalid(append(errs, ch.revision.CheckExpected(), patch.Check(s.cfg.Zones))...)
	}
	res, err := s.cfg.Service.UpdateTask(ctx, actor, application.UpdateTask{
		Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision, Patch: patch, DeadlineEvidence: proof,
	})
	if err != nil {
		return nil, err
	}
	return ipc.MutationOf(res, s.cfg.Clock.Now()), nil
}

// patchOf converts a member of an update into the domain's patch of its
// field: absent keeps, null clears and a value sets. The domain decides
// which fields may be cleared.
func patchOf[W, D any](p ipc.Patch[W], conv func(W) D) domain.Patch[D] {
	if p.IsNull() {
		return domain.Clear[D]()
	}
	if v, ok := p.Value(); ok {
		return domain.Set(conv(v))
	}
	return domain.Patch[D]{}
}

func same[T any](v T) T { return v }

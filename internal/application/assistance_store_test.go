package application_test

import (
	"context"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) AssistancePolicy(_ context.Context, ws domain.WorkspaceID, g domain.GroupID) (application.AssistancePolicy, error) {
	if p, ok := tx.s.collection.assistance[g]; ok {
		return p, nil
	}
	return application.AssistancePolicy{Workspace: ws.String(), Group: g.String()}, nil
}

func (tx *memTx) SaveAssistancePolicy(_ context.Context, p application.AssistancePolicy) error {
	var g domain.GroupID
	if p.Group != "" {
		id, err := domain.ParseGroupID(p.Group)
		if err != nil {
			return err
		}
		g = id
	}
	if tx.s.collection.assistance == nil {
		tx.s.collection.assistance = map[domain.GroupID]application.AssistancePolicy{}
	}
	tx.s.collection.assistance[g] = p
	return nil
}

func (tx *memTx) Guide(_ context.Context, _ domain.WorkspaceID, _ domain.TaskID, k [32]byte) (application.GuideChoice, error) {
	return tx.s.collection.guides[k], nil
}

func (tx *memTx) SaveGuide(_ context.Context, _ domain.WorkspaceID, _ domain.TaskID, k [32]byte, g application.GuideChoice) error {
	if tx.s.collection.guides == nil {
		tx.s.collection.guides = map[[32]byte]application.GuideChoice{}
	}
	tx.s.collection.guides[k] = g
	return nil
}

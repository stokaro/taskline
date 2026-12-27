package application

import (
	"encoding/json/v2"
	"errors"

	"github.com/stokaro/taskline/internal/domain"
)

// ContextSeenEntity is the receipt of one explicit acknowledgement.
type ContextSeenEntity struct {
	Target    domain.ContextTarget
	ChangeIDs []int64
	Marked    int
	Revision  domain.Revision
}

func (e ContextSeenEntity) ref() Affected {
	return Affected{Kind: KindContextSeen, ID: e.Target.ID(), Revision: e.Revision}
}

func (e ContextSeenEntity) encode() ([]byte, error) {
	return encodeDoc(contextSeenData{
		Kind: e.Target.Kind(), Target: e.Target.ID(), ChangeIDs: e.ChangeIDs, Marked: e.Marked, Revision: e.Revision,
	})
}

type contextSeenData struct {
	Kind      string          `json:"kind"`
	Target    string          `json:"target_id"`
	ChangeIDs []int64         `json:"change_ids"`
	Marked    int             `json:"marked"`
	Revision  domain.Revision `json:"revision"`
}

func decodeContextSeenEntity(b []byte) (Entity, error) {
	var data contextSeenData
	if err := json.Unmarshal(b, &data, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	target, err := domain.ParseContextTarget(data.Kind, data.Target)
	if err != nil {
		return nil, err
	}
	if !validContextChangeIDs(data.ChangeIDs) || data.Marked < 0 || data.Marked > len(data.ChangeIDs) || data.Revision < 0 {
		return nil, errors.New("invalid result of acknowledged context changes")
	}
	return ContextSeenEntity{Target: target, ChangeIDs: data.ChangeIDs, Marked: data.Marked, Revision: data.Revision}, nil
}

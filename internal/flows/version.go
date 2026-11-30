package flows

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
)

// ValidID reports whether an ID can name a rule or its version history.
func ValidID(id string) bool { return name(id) }

// Proof records which rule and input produced a preview without keeping
// a second copy of the source text or the resulting proposal.
type Proof struct {
	Version   int64     `json:"version"`
	RuleHash  string    `json:"rule_hash"`
	InputHash string    `json:"input_hash"`
	Event     string    `json:"event_id"`
	Evidence  string    `json:"evidence_id"`
	Effect    Operation `json:"effect"`
	Steps     []string  `json:"steps"`
}

// Prove replays the rule and returns an inspectable record of its path and
// intended effect. The proof does not run the effect or call a provider.
func (r *Rule) Prove(event Event) (Proof, error) {
	result, err := r.Replay(event)
	if err != nil {
		return Proof{}, err
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return Proof{}, err
	}
	hash := sha256.Sum256(encoded)
	return Proof{
		Version: result.Version, RuleHash: result.Hash, InputHash: hex.EncodeToString(hash[:]), Event: result.Event,
		Evidence: result.Evidence,
		Effect:   result.Effect.Kind, Steps: result.Steps,
	}, nil
}

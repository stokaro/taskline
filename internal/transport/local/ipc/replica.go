package ipc

// Replica methods are offered only by a bound native cache.
const (
	MethodReplicaStatus  = "replica.status"
	MethodReplicaResolve = "replica.resolve"
)

// ReplicaParams requests the state of the device queue.
type ReplicaParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// Resolution selects a single conflicted proposal and the revision shown.
// KeepServer discards it. A resubmission receives a fresh idempotency key.
type Resolution struct {
	ReplicaParams
	Key        string `json:"key" jsonschema:"format=uuid"`
	KeepServer bool   `json:"keep_server"`
	Revision   int64  `json:"revision" jsonschema:"minimum=0"`
}

// ReplicaStatus contains no credentials. Conflict details are only
// disclosed on the private device socket.
type ReplicaStatus struct {
	Origin    string           `json:"origin"`
	State     string           `json:"state"`
	Pending   int              `json:"pending" jsonschema:"minimum=0"`
	Conflicts int              `json:"conflicts" jsonschema:"minimum=0"`
	LastSync  string           `json:"last_sync,omitzero"`
	First     *ReplicaConflict `json:"first,omitzero"`
}

// ReplicaConflict describes the first unresolved proposal. The proposal
// and current fields are JSON for display. Resolution sends only the key.
type ReplicaConflict struct {
	Key      string `json:"key" jsonschema:"format=uuid"`
	Method   string `json:"method"`
	Reason   string `json:"reason"`
	Proposed string `json:"proposed"`
	Current  string `json:"current"`
	Revision int64  `json:"revision" jsonschema:"minimum=0"`
	Reapply  bool   `json:"reapply"`
}

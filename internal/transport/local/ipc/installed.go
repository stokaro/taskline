package ipc

import (
	"strings"

	"github.com/stokaro/taskline/internal/domain"
)

// InstalledEndpoint identifies a local execution profile, never a network
// address. Its source ID must be explicitly permitted on the credential.
const InstalledEndpoint = "taskline-cli://"

// InstalledSource accepts one canonical ID and no other URI components.
func InstalledSource(endpoint string) (domain.SourceConnectionID, bool) {
	raw, ok := strings.CutPrefix(endpoint, InstalledEndpoint)
	if !ok {
		return domain.SourceConnectionID{}, false
	}
	id, err := domain.ParseSourceConnectionID(raw)
	return id, err == nil && id.String() == raw
}

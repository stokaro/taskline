//go:build !darwin

package core

import "github.com/stokaro/taskline/internal/secrets"

// defaultSecrets returns [errNoSecretStore]: only macOS has a persistent
// secret store (docs/adr/0003-secret-storage.md), so a core elsewhere
// refuses the commands that keep a key.
func defaultSecrets() (secrets.Store, error) { return nil, errNoSecretStore }

//go:build darwin

package core

import "github.com/stokaro/taskline/internal/secrets"

// defaultSecrets returns the secret store of a running core: the user's
// keychain under [KeychainService].
func defaultSecrets() (secrets.Store, error) {
	return secrets.OpenKeychain(KeychainService)
}

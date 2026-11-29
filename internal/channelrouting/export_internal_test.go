package channelrouting

import "github.com/stokaro/taskline/internal/domain"

// ReferenceTagForTest exposes the tag of a reference body to the black-box
// tests, which seal bodies that Seal refuses to make: a reference whose
// tag verifies must still be refused for a version, an action or a subject
// this build does not know, and no exported function makes one.
func ReferenceTagForTest(key []byte, channel domain.ChannelID, body []byte) []byte {
	return referenceMAC(key, channel, body)
}

// Package email maps a provider's read-only mailbox excerpt to a planning
// item. Authentication, pagination, links and history belong to the adapter.
package email

import (
	"mime"
	"net/mail"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// Header is one field of a message header, in delivery order.
type Header struct {
	Name  string
	Value string
}

// Message contains only the metadata and plain text excerpt needed for
// planning. The provider's message ID is the identity within the selected
// account. A thread links messages together without combining their IDs.
type Message struct {
	ID        string
	ThreadID  string
	Revision  string
	URL       string
	CreatedAt time.Time
	UpdatedAt time.Time
	Headers   []Header
	Snippet   string
}

// Item returns an untrusted excerpt. The connector contract checks scope,
// text and size and fingerprints the result before the store sees it.
func (m Message) Item() contract.Item {
	out := contract.Item{
		ExternalID: m.ID, Version: m.Revision, Kind: "email_message", Thread: m.ThreadID,
		Body: m.Snippet, BodyTruncated: true, URL: m.URL, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
	}
	for _, h := range m.Headers {
		switch strings.ToLower(h.Name) {
		case "subject":
			out.Title = h.Value
			if decoded, err := new(mime.WordDecoder).DecodeHeader(h.Value); err == nil {
				out.Title = decoded
			}
		case "from":
			if address, err := mail.ParseAddress(h.Value); err == nil {
				out.Author = contract.Party{Name: address.Name, Handle: address.Address}
			}
		}
	}
	return out
}

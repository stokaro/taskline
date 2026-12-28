package email_test

import (
	"mime"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/email"
)

func TestMailboxExcerpt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := email.Message{
		ID: "first", ThreadID: "discussion", Revision: "r2", CreatedAt: at, UpdatedAt: at.Add(time.Hour),
		URL: "https://mail.example.test/discussion", Snippet: "What changed?",
		Headers: []email.Header{
			{Name: "SUBJECT", Value: mime.QEncoding.Encode("UTF-8", "Café")},
			{Name: "FROM", Value: "Example Sender <sender@example.test>"},
			{Name: "To", Value: "recipient@example.test"},
			{Name: "Message-ID", Value: "<another@example.test>"},
		},
	}
	c.Assert(m.Item(), qt.DeepEquals, contract.Item{
		ExternalID: "first", Thread: "discussion", Kind: "email_message", Version: "r2",
		Title: "Café", Body: "What changed?", BodyTruncated: true, URL: m.URL,
		CreatedAt: at, UpdatedAt: at.Add(time.Hour), Author: contract.Party{Name: "Example Sender", Handle: "sender@example.test"},
	})

	const unsupported = "=?unknown-charset?Q?Review?="
	m.Headers = []email.Header{{Name: "Subject", Value: unsupported}, {Name: "From", Value: "no mailbox"}}
	item := m.Item()
	c.Assert(item.Title, qt.Equals, unsupported)
	c.Assert(item.Author, qt.Equals, contract.Party{})
}

package application

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestDigestFreshnessHidesUnverifiedTextAndResourceNames(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		window        string
		verification  ContextVerification
		gap, expected string
	}{
		{"new", ContextVerified, "", "Unable to verify this statement. Check the context card."},
		{"", "new", "", "Unable to verify this statement. Check the context card."},
		{"expired", ContextVerified, "", "Validity ended. Review the saved history."},
		{"future", ContextVerified, "", "Not yet effective. Review the saved history."},
		{"", ContextVerificationDue, "", "Supporting information changed. Verify this statement."},
		{"", ContextVerificationUnknown, "", "Unable to verify this statement. Check the context card."},
		{"", ContextVerificationUnknown, "access_denied", "Access to a source was denied. Check the context card."},
		{"", ContextVerificationUnknown, "unavailable", "Unable to verify this statement. Check the context card."},
		{"", ContextVerified, "interpreting", "Interpretation pending. Check the context card."},
		{"", ContextVerified, "reconciling", "Reconciliation pending. Check the context card."},
		{"", ContextVerified, "blocked", "Processing blocked. Check the context card."},
		{"", ContextVerified, "partial", "Source coverage incomplete. Check the context card."},
		{"", ContextVerified, "", "decision: Approved"},
	} {
		v := ContextItemView{Verification: tc.verification, OutsideWindow: tc.window}
		v.Item.Statement = domain.ContextStatement{Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: "Approved"}
		var gaps []ContextGap
		if tc.gap != "" {
			gaps = []ContextGap{{Provider: "github", Resource: "private/repo", Reason: tc.gap}}
		}
		c.Assert(digestExplanation(&v, gaps), qt.Equals, tc.expected)
	}
	v := ContextItemView{Verification: ContextVerified}
	v.Item.Statement = domain.ContextStatement{State: domain.ContextDisputed, Text: "Do not use"}
	c.Assert(digestExplanation(&v, nil), qt.Equals, "Statement no longer current. Review its history.")
}

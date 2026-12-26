package ipc_test

import (
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic identifiers of the channel fixtures. The token is a word, not
// shaped like any provider's token, and the pairing code is not one the
// core draws: its alphabet has no I, O, 0 or 1.
const (
	fxChannel  = "7a6b5c4d-3e2f-4a1b-8c9d-0e1f2a3b4c5d"
	fxChannelB = "1b2c3d4e-5f6a-4b7c-8d9e-0f1a2b3c4d5e"
	fxToken    = "fixture-token"
	fxCode     = "PAIRING001"
)

// channelFixtures returns the golden messages of the channels methods: a
// channel with every member, one with only the required ones, the params
// with each kind of member, and the answers that carry a channel.
func channelFixtures() []fixture {
	// A paired channel bound to an organization, with quiet hours over
	// midnight, a failed send and refused updates.
	work := ipc.Channel{
		ID: fxChannel, WorkspaceID: fxWorkspace, Revision: 4, Name: "work-bot", Kind: "telegram", Direction: "both",
		ContentLevel: "generic", MinUrgency: "high", GraceSeconds: 300,
		QuietHours: &ipc.QuietHours{Start: "22:00", End: "07:00"}, TimeZone: "Europe/Prague",
		Audience: ipc.ChannelAudience{Kind: "bound", Organizations: []string{fxOrg}},
		OwnerID:  fxOwner, CreatedAt: fxTime(1), UpdatedAt: fxTime(9), UpdatedBy: fxOwner,
		Pairing:      ipc.ChannelPairing{Status: "paired", Conversation: "4242", Sender: "4242", PairedAt: fxTime(3), Generation: 2},
		UpdateOffset: 1207,
		Receive:      ipc.ChannelHealth{LastOKAt: fxTime(12)},
		Send: ipc.ChannelHealth{
			LastOKAt: fxTime(8), LastFaultAt: fxTime(11), Fault: "rate_limited", Failures: 2, RetryAt: fxTime(13),
		},
		Refusals: []ipc.ChannelRefusal{
			{Reason: "spoofed", Count: 3, FirstAt: fxTime(4), LastAt: fxTime(10)},
			{Reason: "duplicate", Count: 1, FirstAt: fxTime(6), LastAt: fxTime(6)},
		},
	}
	// A new channel with the defaults, paused, whose pairing challenge is
	// open, as a command result carries it: without the refusals.
	fresh := ipc.Channel{
		ID: fxChannelB, WorkspaceID: fxWorkspace, Revision: 1, Name: "home", Kind: "telegram", Direction: "outbound", Paused: true,
		ContentLevel: "title", MinUrgency: "urgent", GraceSeconds: 0,
		Audience: ipc.ChannelAudience{Kind: "organizations", Personal: true, Organizations: []string{fxOrg}},
		OwnerID:  fxOwner, CreatedAt: fxTime(1), UpdatedAt: fxTime(1), UpdatedBy: fxOwner,
		Pairing: ipc.ChannelPairing{Status: "pending", ExpiresAt: fxTime(11), Generation: 1},
	}
	unpaired := fresh
	unpaired.Paused, unpaired.Pairing, unpaired.Refusals = false, ipc.ChannelPairing{Status: "unpaired"}, []ipc.ChannelRefusal{}
	unpaired.Audience = ipc.ChannelAudience{Kind: "personal", Organizations: []string{}}
	change := ipc.ChangeChannelParams{WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxChannel, ExpectedRevision: 4}
	conflict := failure(ipc.CodeRevisionConflict, false, "the channel changed since revision 3")
	conflict.Data.CurrentChannel = &fresh
	notStored := failure(ipc.CodeSecretUnavailable, true, "the channel home ("+fxChannelB+") exists, and its token is not stored: "+
		"the secret store is not available; send channels.set_token with the token (taskline channel set-token), "+
		"or repeat channels.add with the same idempotency_key")
	return []fixture{
		{"Channel/paired", work},
		{"Channel/pending", fresh},
		{"Channel/unpaired", unpaired},
		{"ListChannelsParams/workspace", ipc.ListChannelsParams{WorkspaceID: fxWorkspace}},
		{"ListChannelsResult/two", ipc.ListChannelsResult{Channels: []ipc.Channel{unpaired, work}}},
		{"ListChannelsResult/empty", ipc.ListChannelsResult{Channels: []ipc.Channel{}}},
		{"ChannelParams/channel", ipc.ChannelParams{WorkspaceID: fxWorkspace, ID: fxChannel}},
		{"AddChannelParams/minimal", ipc.AddChannelParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, Name: "home", Kind: "telegram", Token: fxToken,
		}},
		{"AddChannelParams/full", ipc.AddChannelParams{
			WorkspaceID: fxWorkspace, IdempotencyKey: fxKey, ID: fxChannel, Name: "work-bot", Kind: "telegram", Direction: "both",
			ContentLevel: "generic", MinUrgency: "high", GraceSeconds: new(int64(0)),
			QuietHours: &ipc.QuietHoursSpec{Start: "22:00", End: "07:00"}, TimeZone: "Europe/Prague",
			Audience: &ipc.AudienceSpec{Kind: "organizations", Personal: true, Organizations: []string{fxOrg}},
			Token:    fxToken,
		}},
		{"SetChannelTokenParams/replace", ipc.SetChannelTokenParams{WorkspaceID: fxWorkspace, ID: fxChannel, Token: fxToken}},
		{"SetChannelTokenResult/stored", ipc.SetChannelTokenResult{Channel: unpaired}},
		{"ChangeChannelParams/at-revision", change},
		{"UpdateChannelParams/set", ipc.UpdateChannelParams{
			ChangeChannelParams: change, Name: ipc.Set("work"), Direction: ipc.Set(ipc.ChannelDirection("inbound")),
			ContentLevel: ipc.Set(ipc.ContentLevel("full")), MinUrgency: ipc.Set(ipc.Urgency("normal")), GraceSeconds: ipc.Set(int64(600)),
			QuietHours: ipc.Set(ipc.QuietHoursSpec{Start: "23:30", End: "06:15"}), TimeZone: ipc.Set("Europe/Prague"),
			Audience: ipc.Set(ipc.AudienceSpec{Kind: "personal"}),
		}},
		{"UpdateChannelParams/clear", ipc.UpdateChannelParams{
			ChangeChannelParams: change, QuietHours: ipc.Null[ipc.QuietHoursSpec](), TimeZone: ipc.Null[string](),
		}},
		{"PairChannelResult/open", ipc.PairChannelResult{Channel: fresh, Code: fxCode, ExpiresAt: fxTime(11), CommitSeq: 21}},
		{"TestChannelResult/ok", ipc.TestChannelResult{
			OK: true, Identity: &ipc.ChannelIdentity{ID: "4242", Name: "Taskline work", Handle: "taskline_work_bot"},
		}},
		{"TestChannelResult/fault", ipc.TestChannelResult{Fault: "unauthorized", Status: 401}},
		{"TestChannelResult/no-token", ipc.TestChannelResult{Fault: "secret_missing"}},
		{"MutationResult/channel", ipc.MutationResult{
			Outcome: "applied", Command: ipc.MethodChannelsAdd, CommitSeq: 20, Channel: &fresh,
			Affected: []ipc.Affected{{Kind: "channel", ID: fxChannelB, Revision: 1}},
		}},
		{"Response/revision-conflict-channel", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("7"), Error: conflict}},
		{"Response/secret-unavailable", ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("8"), Error: notStored}},
	}
}

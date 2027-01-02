package mcp

import (
	"context"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Names of the administrative tools: the notification channels. The core
// offers their methods to a client with the admin scope alone, so an
// ordinary client's session never lists them, and a client that has them
// has no task tool.
const (
	ToolChannelsList     = "channels_list"
	ToolChannelsAdd      = "channels_add"
	ToolChannelsSetToken = "channels_set_token"
	ToolChannelsUpdate   = "channels_update"
	ToolChannelsPause    = "channels_pause"
	ToolChannelsResume   = "channels_resume"
	ToolChannelsPair     = "channels_pair"
	ToolChannelsUnpair   = "channels_unpair"
	ToolChannelsTest     = "channels_test"
	ToolChannelsRemove   = "channels_remove"
)

// adminInstructions are the server instructions of a bridge whose client
// holds the admin scope: it manages channels and reaches no task.
func adminInstructions() string {
	return "Taskline notifies the user of due tasks through notification channels, such as a Telegram bot. " +
		"This client manages those channels and reaches no task. Use channels_list to read them with their pairing and health, " +
		"channels_add to add one with its provider token, channels_pair to open the pairing code its peer answers, and " +
		"channels_test to check its token. A provider token is a secret: pass one to channels_add or channels_set_token only " +
		"when the user gave it to you for that, and repeat it nowhere else; no answer contains it. Give a pairing code to the " +
		"user alone. Every change is recorded as made by this MCP client. Every answer and error of a change carries its " +
		"idempotency_key. When you retry a change after an error or a timeout, send the same idempotency_key again, so the " +
		"change happens once."
}

// instructionsFor returns the server instructions for a session with the
// methods: those of the channels for an admin client, which has no task
// method, and those of the tasks otherwise.
func instructionsFor(methods []string) string {
	if slices.Contains(methods, ipc.MethodTasksList) {
		return instructions()
	}
	const scheduleInstructions = "Use sources_set_schedule to change a configured source schedule. " +
		"Pass the last observed schedule revision, or zero when creating a schedule."
	var admin []string
	if slices.Contains(methods, ipc.MethodAgentsManage) {
		admin = append(admin, "Only share agent issuance results with the intended host. Use agents_list for redacted status.")
	}
	if slices.Contains(methods, ipc.MethodChannelsList) {
		admin = append(admin, adminInstructions())
	}
	if slices.Contains(methods, ipc.MethodSourcesSetSchedule) {
		admin = append(admin, scheduleInstructions)
	}
	if slices.Contains(methods, ipc.MethodCredentialsList) {
		admin = append(admin, credentialInstructions())
	}
	if len(admin) == 0 {
		return instructions()
	}
	return strings.Join(admin, " ")
}

// channelTools returns the administrative tools with the core methods
// each calls.
func channelTools() []tool {
	change := func(def *mcpsdk.Tool, method string) tool {
		return tool{def, []string{method}, func(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
			return runChannelChange(ctx, b, args, method)
		}}
	}
	return []tool{
		{channelsListTool(), []string{ipc.MethodChannelsList}, runChannelsList},
		{channelsAddTool(), []string{ipc.MethodChannelsAdd}, runChannelsAdd},
		{channelsSetTokenTool(), []string{ipc.MethodChannelsSetToken}, runChannelsSetToken},
		{channelsUpdateTool(), []string{ipc.MethodChannelsUpdate}, runChannelsUpdate},
		change(channelsPauseTool(), ipc.MethodChannelsPause),
		change(channelsResumeTool(), ipc.MethodChannelsResume),
		{channelsPairTool(), []string{ipc.MethodChannelsPair}, runChannelsPair},
		change(channelsUnpairTool(), ipc.MethodChannelsUnpair),
		{channelsTestTool(), []string{ipc.MethodChannelsTest}, runChannelsTest},
		change(channelsRemoveTool(), ipc.MethodChannelsRemove),
	}
}

// JSON member names of the channel schemas.
const (
	memberToken     = "token"
	memberChannel   = "channel"
	memberDirection = "direction"
	memberContent   = "content_level"
	memberDigest    = "digest_cadence"
	memberMinUrg    = "min_urgency"
	memberGrace     = "grace_seconds"
	memberQuiet     = "quiet_hours"
	memberAudience  = "audience"
	memberRevisionX = "expected_revision"
)

// maxGraceSeconds is the longest grace of a channel, a day.
const maxGraceSeconds = 86400

func dayMinute(what string) schema {
	return described(str().with("minLength", 5).with("maxLength", 5).with("pattern", "^([01][0-9]|2[0-3]):[0-5][0-9]$"),
		what+", HH:MM on a 24-hour clock.")
}

// quietSchema is the quiet hours of a channel, as an argument and in an
// answer.
func quietSchema() schema {
	return schema{
		"type": "object",
		"properties": schema{
			"start": dayMinute("The start of the window"),
			"end":   dayMinute("The end of the window, not part of it; a start after the end runs over midnight"),
		},
		"required": []string{"start", "end"},
	}
}

// audienceProps are the members of a channel's audience.
func audienceProps() schema {
	return schema{
		memberKind: described(enum(ipc.AudienceKind("").Enum()),
			"personal: personal tasks only. organizations: the tasks of the organizations named, and with personal true "+
				"the personal ones too. bound: one organization; the channel carries its tasks only, and a task captured "+
				"through it belongs to it."),
		"personal": described(typed("boolean"), "With kind organizations, personal tasks leave through the channel too."),
		"organizations": described(array(uuidString()).with("maxItems", 50).with("uniqueItems", true),
			"The IDs of the organizations: one or more for kind organizations, exactly one for bound, none for personal."),
	}
}

func healthSchema(what string) schema {
	return described(object(schema{
		"last_ok_at":    timestamp(),
		"last_fault_at": timestamp(),
		"fault": described(enum(ipc.ChannelFault("").Enum()),
			"The fault of the last failed call since the last success; absent when the last call succeeded or none was made. "+
				"unauthorized: the provider refuses the token. secret_missing: no token is stored; use channels_set_token."),
		"failures": described(integer(0), "The failed calls since the last success."),
		"retry_at": described(timestamp(), "The earliest time of the next call after a fault."),
	}, "failures"), what)
}

// channelSchema is a channel as the tools answer with it. It has no
// member for a token, a pairing code or its hash.
func channelSchema() schema {
	return object(schema{
		"id":            uuidString(),
		memberWorkspace: uuidString(),
		memberRevision: described(integer(1),
			"Goes up with every change of the settings; channels_update, channels_pause, channels_resume, channels_unpair "+
				"and channels_remove need the current one. Pairing and health change without it."),
		memberName:      text(64),
		memberKind:      enum(ipc.ChannelKind("").Enum()),
		memberDirection: enum(ipc.ChannelDirection("").Enum()),
		"paused": described(typed("boolean"),
			"A paused channel neither sends nor takes messages, whatever its health."),
		memberContent: described(enum(ipc.ContentLevel("").Enum()),
			"How much of a task a message shows: full, its title, or a generic notice without task text."),
		memberDigest:    described(enum(ipc.DigestCadence("").Enum()), "Opt in to context change digests. Off by default."),
		memberMinUrg:    described(enum(ipc.Urgency("").Enum()), "Minimum urgency for reminders and context changes."),
		memberGrace:     described(integer(0).with("maximum", maxGraceSeconds), "How long the channel waits after an alert before it sends."),
		memberQuiet:     described(quietSchema(), "The daily window in which the channel holds its notifications; absent for none."),
		memberZone:      described(text(64), "The IANA time zone of the quiet hours; absent when the channel has none."),
		memberAudience:  object(audienceProps(), memberKind, "organizations"),
		"owner_id":      uuidString(),
		memberCreatedAt: timestamp(),
		memberUpdatedAt: timestamp(),
		memberUpdatedBy: uuidString(),
		"pairing": described(object(schema{
			memberStatus: described(enum(ipc.PairingStatus("").Enum()),
				"unpaired: the channel talks to nobody. pending: a pairing code is open. paired: the channel has its peer."),
			"conversation": described(text(128), "The conversation of the peer, as the provider names it."),
			"sender":       described(text(128), "The sender in that conversation, as the provider names it."),
			"paired_at":    timestamp(),
			"expires_at":   described(timestamp(), "When the open pairing code of a pending pairing ends."),
			"generation":   integer(0),
		}, memberStatus, "generation"), "The pairing. The code itself is only in the answer of channels_pair."),
		"update_offset": described(integer(0), "The provider's ID of the last update the channel took."),
		"receive":       healthSchema("The health of taking messages."),
		"send":          healthSchema("The health of sending."),
		"refusals": described(array(object(schema{
			"reason":   enum(ipc.UpdateRefusal("").Enum()),
			"count":    integer(1),
			"first_at": timestamp(),
			"last_at":  timestamp(),
		}, "reason", "count", "first_at", "last_at")).with("maxItems", 16),
			"The updates the channel refused, by reason, such as a message from somebody who is not its peer. "+
				"Present in channels_list; an answer of a change leaves it out."),
	}, "id", memberWorkspace, memberRevision, memberName, memberKind, memberDirection, "paused", memberContent, memberMinUrg,
		memberGrace, memberAudience, "owner_id", memberCreatedAt, memberUpdatedAt, memberUpdatedBy, "pairing", "update_offset",
		"receive", "send")
}

// channelMutationSchema is the answer of a tool that changes a channel.
func channelMutationSchema() schema {
	props := mutationProps()
	delete(props, "task")
	delete(props, "stale_state")
	props["outcome"] = described(enum(ipc.Outcome("").Enum()),
		"applied: the change was made. unchanged: the channel already was so. "+
			"already_applied: an earlier call with this key made the change; read the channel again with channels_list.")
	props[memberChannel] = described(channelSchema(),
		"The channel as the change left it; for channels_remove, the channel as it was. Absent after already_applied.")
	return object(props, "outcome", "command", "commit_seq", "affected", memberKey)
}

func channelInput(props schema, required ...string) schema {
	return inputOf("channel", props, required...)
}

func channelIDArg() schema {
	return described(nonEmpty(uuidString()), "The ID of the channel, from channels_list.")
}

// tokenArg marks the provider token argument as write-only.
func tokenArg() schema {
	return described(str().with("minLength", 1).with("maxLength", ipc.MaxTokenLength).with("writeOnly", true),
		"The provider token of the channel, such as the token of a Telegram bot. It is a secret: Taskline stores it in "+
			"its secret store and returns it in no answer. Pass only a token the user gave you for this channel.")
}

// channelSettingArgs are the settings that channels_add and
// channels_update take.
func channelSettingArgs() schema {
	return schema{
		memberDirection: described(enum(ipc.ChannelDirection("").Enum()),
			"inbound: the channel takes messages. outbound: it sends notifications. both: it does both."),
		memberContent: described(enum(ipc.ContentLevel("").Enum()),
			"How much of a task a message shows: full, its title, or a generic notice without task text."),
		memberDigest: described(enum(ipc.DigestCadence("").Enum()), "Opt in to context change digests. Off by default."),
		memberMinUrg: described(enum(ipc.Urgency("").Enum()), "Minimum urgency for reminders and context changes."),
		memberGrace: described(integerArg(0).with("maximum", maxGraceSeconds),
			"How many seconds the channel waits after an alert before it sends, so the alert on the user's device comes "+
				"first and a task handled meanwhile is not sent. 0 sends at once."),
		memberAudience: described(closed(audienceProps(), memberKind), "Whose tasks leave through the channel."),
	}
}

func channelsListTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolChannelsList,
		Title: "List notification channels",
		Description: "Lists the notification channels of the workspace by name, each with its settings, " +
			"whether it is paused, its pairing, the health of taking and of sending messages, and the updates it refused. " +
			"No answer contains a token or a pairing code.",
		InputSchema:  channelInput(schema{"after_id": described(uuidString(), "The next_id of the previous page.")}),
		OutputSchema: object(schema{"channels": array(channelSchema()).with("maxItems", 20), "next_id": uuidString()}, "channels"),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func channelsAddTool() *mcpsdk.Tool {
	args := channelSettingArgs()
	args[memberKey] = idempotencyArg()
	args[memberName] = described(text(64).with("minLength", 1),
		"The name of the channel: lowercase letters a-z, digits and hyphens, such as work-bot. No other channel has it.")
	args[memberKind] = described(enum(ipc.ChannelKind("").Enum()), "The kind of channel, which a channel keeps.")
	args[memberQuiet] = described(closedQuiet(), "The daily window in which the channel holds its notifications. It needs time_zone.")
	args[memberZone] = described(text(64).with("minLength", 1),
		"The IANA time zone of the quiet hours, such as Europe/Prague. Use the zone the user gave or the one of their "+
			"system; ask the user when you do not know it, and never assume UTC.")
	args[memberToken] = tokenArg()
	return &mcpsdk.Tool{
		Name:  ToolChannelsAdd,
		Title: "Add a notification channel",
		Description: "Adds a notification channel and stores its provider token. A setting you leave out takes its " +
			"default: both directions, the title of a task, urgent tasks only, a grace of 300 seconds, no quiet hours and " +
			"personal tasks only. The new channel talks to nobody until it is paired with channels_pair. When the token " +
			"cannot be stored, the call fails with secret_unavailable and says that the channel exists without its token: " +
			"call channels_add again with the same idempotency_key and the token, or channels_set_token. The answer, and " +
			"an error, carry the idempotency_key of the change.",
		InputSchema:  channelInput(args, memberName, memberKind, memberToken),
		OutputSchema: channelMutationSchema(),
		// It contacts no provider: the token is stored, not used.
		Annotations: &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

// closedQuiet is the quiet hours argument, which takes no other member.
func closedQuiet() schema { return quietSchema().with("additionalProperties", false) }

func channelsSetTokenTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolChannelsSetToken,
		Title: "Replace a channel's token",
		Description: "Replaces the provider token of a channel. The channel keeps its pairing, and the actions of " +
			"messages already sent keep working. Use channels_test afterwards to check the token.",
		InputSchema:  channelInput(schema{"id": channelIDArg(), memberToken: tokenArg()}, "id", memberToken),
		OutputSchema: object(schema{memberChannel: channelSchema()}, memberChannel),
		Annotations:  changeAnnotations(),
	}
}

// channelChangeArgs are the input members every change of a channel
// takes.
func channelChangeArgs() schema {
	return schema{
		memberKey:       idempotencyArg(),
		"id":            channelIDArg(),
		memberRevisionX: described(integerArg(1), "The revision of the channel you last read with channels_list."),
	}
}

// channelRevisionRule is the part of a channel tool's description about
// the revision and the key.
const channelRevisionRule = "Pass the revision you last read with channels_list; when the settings changed since, " +
	"the call fails with revision_conflict and returns the channel as current_channel. The answer, and an error, " +
	"carry the idempotency_key of the change; send it again when you retry."

func channelsUpdateTool() *mcpsdk.Tool {
	args := channelSettingArgs()
	maps.Copy(args, channelChangeArgs())
	args[memberName] = described(text(64).with("minLength", 1), "The new name: lowercase letters a-z, digits and hyphens.")
	args[memberQuiet] = described(schema{keyOneOf: []any{typed("null"), closedQuiet()}},
		"The daily window in which the channel holds its notifications; null removes it.")
	args[memberZone] = described(clearableText(64).with("minLength", 1),
		"The IANA time zone of the quiet hours; null removes it, which a channel with quiet hours refuses.")
	return &mcpsdk.Tool{
		Name:  ToolChannelsUpdate,
		Title: "Change a channel's settings",
		Description: "Changes the settings of a channel. An argument you leave out keeps its setting. The kind of a " +
			"channel never changes, and its token changes with channels_set_token. " + channelRevisionRule,
		InputSchema:  channelInput(args, "id", memberRevisionX),
		OutputSchema: channelMutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

func channelChangeTool(name, title, description string) *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: name, Title: title, Description: description + " " + channelRevisionRule,
		InputSchema:  channelInput(channelChangeArgs(), "id", memberRevisionX),
		OutputSchema: channelMutationSchema(),
		Annotations:  changeAnnotations(),
	}
}

func channelsPauseTool() *mcpsdk.Tool {
	return channelChangeTool(ToolChannelsPause, "Pause a channel",
		"Pauses a channel: it neither sends nor takes messages until channels_resume. Pausing a paused channel changes nothing.")
}

func channelsResumeTool() *mcpsdk.Tool {
	return channelChangeTool(ToolChannelsResume, "Resume a channel", "Ends the pause of a channel.")
}

func channelsUnpairTool() *mcpsdk.Tool {
	return channelChangeTool(ToolChannelsUnpair, "Unpair a channel",
		"Forgets the peer of a channel, or its open pairing code. The channel then talks to nobody, and the actions of "+
			"the messages it sent stop working. The settings keep their revision.")
}

func channelsRemoveTool() *mcpsdk.Tool {
	return channelChangeTool(ToolChannelsRemove, "Remove a channel",
		"Removes a channel with its token and its other secrets. It cannot be undone: a channel added again needs its "+
			"token and a new pairing. When the secrets cannot be removed, the call fails with secret_unavailable and "+
			"nothing is removed. Remove a channel only when the user asked for it.")
}

func channelsPairTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolChannelsPair,
		Title: "Open a pairing code",
		Description: "Opens a pairing code for a channel and returns it with its expiry. The channel's peer answers it " +
			"to bind the channel; for a Telegram channel, the peer sends /start and the code to the bot in a private chat. " +
			"The code is in this answer alone: Taskline keeps its hash, and calling again opens a new code and ends the " +
			"one before. Pairing replaces the peer the channel had, so the channel talks to nobody until the code is " +
			"answered. A paused channel is refused. Give the code to the user and to nobody else.",
		InputSchema: channelInput(schema{"id": channelIDArg()}, "id"),
		OutputSchema: object(schema{
			memberChannel: channelSchema(),
			"code":        described(text(64).with("minLength", 1), "The pairing code, shown this once."),
			"expires_at":  described(timestamp(), "When the code ends."),
			"commit_seq":  integer(0),
		}, memberChannel, "code", "expires_at", "commit_seq"),
		// Each call opens another code and ends the one before.
		Annotations: &mcpsdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
	}
}

func channelsTestTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name:  ToolChannelsTest,
		Title: "Test a channel's token",
		Description: "Asks the provider whom the stored token of a channel belongs to. It sends no message, needs no " +
			"pairing and changes nothing. ok true comes with the identity; otherwise fault says why, such as unauthorized " +
			"for a token the provider refuses or secret_missing for a channel without a stored token.",
		InputSchema: channelInput(schema{"id": channelIDArg()}, "id"),
		OutputSchema: object(schema{
			"ok": typed("boolean"),
			"identity": described(object(schema{
				"id":       str(),
				memberName: str(),
				"handle":   described(str(), "The public handle, such as a bot's username."),
			}, "id"), "Whom the token belongs to, with ok true."),
			"fault":  described(enum(ipc.ChannelFault("").Enum()), "Why the test failed, with ok false."),
			"status": described(typed("integer"), "The provider's status code, when it gave one."),
		}, "ok"),
		// The provider is asked, and nothing changes.
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(true)},
	}
}

type workspaceInput struct {
	WorkspaceID string `json:"workspace_id,omitzero"`
}

func runChannelsList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in ipc.ListChannelsParams
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	var out ipc.ListChannelsResult
	in.WorkspaceID = b.workspaceOr(in.WorkspaceID)
	err := b.call(ctx, ipc.MethodChannelsList, in, &out)
	return out, err
}

// channelSettings are the setting arguments of channels_add and
// channels_update. Each is a patch, so that an argument left out is
// told from null; the core decides which may be null.
type channelSettings struct {
	Name         ipc.Patch[string]             `json:"name,omitzero"`
	Direction    ipc.Patch[string]             `json:"direction,omitzero"`
	ContentLevel ipc.Patch[string]             `json:"content_level,omitzero"`
	Digest       ipc.Patch[ipc.DigestCadence]  `json:"digest_cadence,omitzero"`
	MinUrgency   ipc.Patch[string]             `json:"min_urgency,omitzero"`
	GraceSeconds ipc.Patch[wholeNumber]        `json:"grace_seconds,omitzero"`
	QuietHours   ipc.Patch[ipc.QuietHoursSpec] `json:"quiet_hours,omitzero"`
	TimeZone     ipc.Patch[string]             `json:"time_zone,omitzero"`
	Audience     ipc.Patch[audienceInput]      `json:"audience,omitzero"`
}

// audienceInput is the audience argument.
type audienceInput struct {
	Kind          string   `json:"kind,omitzero"`
	Personal      bool     `json:"personal,omitzero"`
	Organizations []string `json:"organizations,omitzero"`
}

func (a audienceInput) spec() ipc.AudienceSpec {
	out := ipc.AudienceSpec{Kind: ipc.AudienceKind(a.Kind), Personal: a.Personal}
	for _, id := range a.Organizations {
		out.Organizations = append(out.Organizations, uuidArg(id))
	}
	return out
}

// retyped converts the value of a patch and keeps absent and null.
func retyped[T, U any](p ipc.Patch[T], conv func(T) U) ipc.Patch[U] {
	if p.IsNull() {
		return ipc.Null[U]()
	}
	if v, ok := p.Value(); ok {
		return ipc.Set(conv(v))
	}
	return ipc.Patch[U]{}
}

type channelsAddInput struct {
	channelSettings

	WorkspaceID    string    `json:"workspace_id,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitzero"`
	Kind           string    `json:"kind,omitzero"`
	Token          ipc.Token `json:"token,omitzero"`
}

// notNull refuses null for the arguments of channels_add, which sets
// each setting or leaves it to its default.
func (s *channelSettings) notNull() error {
	for _, m := range []struct {
		name string
		null bool
	}{
		{memberName, s.Name.IsNull()},
		{memberDirection, s.Direction.IsNull()},
		{memberContent, s.ContentLevel.IsNull()},
		{memberDigest, s.Digest.IsNull()},
		{memberMinUrg, s.MinUrgency.IsNull()},
		{memberGrace, s.GraceSeconds.IsNull()},
		{memberQuiet, s.QuietHours.IsNull()},
		{memberZone, s.TimeZone.IsNull()},
		{memberAudience, s.Audience.IsNull()},
	} {
		if m.null {
			return invalid(m.name, "the argument "+m.name+" must not be null; leave it out for the default")
		}
	}
	return nil
}

func runChannelsAdd(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in channelsAddInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if err := in.notNull(); err != nil {
		return nil, err
	}
	if in.Token == "" {
		return nil, invalid(memberToken, "the token is required: the provider token the user gave for this channel")
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p := ipc.AddChannelParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, Kind: ipc.ChannelKind(in.Kind), Token: in.Token,
	}
	p.Name, _ = in.Name.Value()
	if v, ok := in.Direction.Value(); ok {
		p.Direction = ipc.ChannelDirection(v)
	}
	if v, ok := in.ContentLevel.Value(); ok {
		p.ContentLevel = ipc.ContentLevel(v)
	}
	p.Digest, _ = in.Digest.Value()
	if v, ok := in.MinUrgency.Value(); ok {
		p.MinUrgency = ipc.Urgency(v)
	}
	if v, ok := in.GraceSeconds.Value(); ok {
		p.GraceSeconds = new(int64(v))
	}
	if v, ok := in.QuietHours.Value(); ok {
		p.QuietHours = &v
	}
	p.TimeZone, _ = in.TimeZone.Value()
	if v, ok := in.Audience.Value(); ok {
		p.Audience = new(v.spec())
	}
	return b.mutate(ctx, ipc.MethodChannelsAdd, key, p)
}

type channelsSetTokenInput struct {
	WorkspaceID string    `json:"workspace_id,omitzero"`
	ID          string    `json:"id,omitzero"`
	Token       ipc.Token `json:"token,omitzero"`
}

func runChannelsSetToken(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in channelsSetTokenInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Token == "" {
		return nil, invalid(memberToken, "the token is required: the provider token the user gave for this channel")
	}
	var out ipc.SetChannelTokenResult
	err := b.call(ctx, ipc.MethodChannelsSetToken, ipc.SetChannelTokenParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), ID: uuidArg(in.ID), Token: in.Token,
	}, &out)
	return out, err
}

// channelChangeParams decodes the arguments every change of a channel
// takes into the params they share, with the idempotency key of the
// change. An agent always names the revision it acted on.
func (b *bridge) channelChangeParams(in *changeInput) (ipc.ChangeChannelParams, error) {
	if in.ExpectedRevision < 1 {
		return ipc.ChangeChannelParams{}, invalid(memberRevisionX, errRevisionRequired)
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return ipc.ChangeChannelParams{}, err
	}
	return ipc.ChangeChannelParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ID: uuidArg(in.ID),
		ExpectedRevision: int64(in.ExpectedRevision),
	}, nil
}

func runChannelChange(ctx context.Context, b *bridge, args jsontext.Value, method string) (any, error) {
	var in changeInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.channelChangeParams(&in)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, method, p.IdempotencyKey, p)
}

// channelsUpdateInput adds the settings of channels_update. The embedded
// members are inlined.
type channelsUpdateInput struct {
	changeInput
	channelSettings
}

func runChannelsUpdate(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in channelsUpdateInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.channelChangeParams(&in.changeInput)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodChannelsUpdate, p.IdempotencyKey, ipc.UpdateChannelParams{
		ChangeChannelParams: p, Name: in.Name,
		Direction:    retyped(in.Direction, func(v string) ipc.ChannelDirection { return ipc.ChannelDirection(v) }),
		ContentLevel: retyped(in.ContentLevel, func(v string) ipc.ContentLevel { return ipc.ContentLevel(v) }),
		Digest:       in.Digest,
		MinUrgency:   retyped(in.MinUrgency, func(v string) ipc.Urgency { return ipc.Urgency(v) }),
		GraceSeconds: retyped(in.GraceSeconds, func(v wholeNumber) int64 { return int64(v) }),
		QuietHours:   in.QuietHours, TimeZone: in.TimeZone,
		Audience: retyped(in.Audience, audienceInput.spec),
	})
}

type channelRefInput struct {
	WorkspaceID string `json:"workspace_id,omitzero"`
	ID          string `json:"id,omitzero"`
}

func (b *bridge) channelRef(args jsontext.Value) (ipc.ChannelParams, error) {
	var in channelRefInput
	if err := decode(args, &in); err != nil {
		return ipc.ChannelParams{}, err
	}
	return ipc.ChannelParams{WorkspaceID: b.workspaceOr(in.WorkspaceID), ID: uuidArg(in.ID)}, nil
}

func runChannelsPair(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	p, err := b.channelRef(args)
	if err != nil {
		return nil, err
	}
	var out ipc.PairChannelResult
	err = b.call(ctx, ipc.MethodChannelsPair, p, &out)
	return out, err
}

func runChannelsTest(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	p, err := b.channelRef(args)
	if err != nil {
		return nil, err
	}
	var out ipc.TestChannelResult
	err = b.call(ctx, ipc.MethodChannelsTest, p, &out)
	return out, err
}

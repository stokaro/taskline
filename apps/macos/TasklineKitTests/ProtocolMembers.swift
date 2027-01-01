import Foundation

@testable import TasklineKit

/// The members of each Swift wire type, by the name of its definition in
/// api/ipc/v1/protocol.schema.json, for ProtocolParityTests.membersMatch.
/// One list per area of the protocol, so a new type has a place and no
/// list outgrows a screen.
enum ProtocolMembers {
    typealias Entry = (String, Set<String>)

    static var all: [Entry] {
        envelope + tasks + changes + places + reminders + channels + sources + contextItems + reviews
    }

    static let reviews: [Entry] = [
        ("ReviewPredicate", keys(IPC.ReviewPredicate.CodingKeys.self)),
        ("ReviewCondition", keys(IPC.ReviewCondition.CodingKeys.self)),
        ("ReviewSourceCheck", keys(IPC.ReviewSourceCheck.CodingKeys.self)),
        ("ListedReview", keys(IPC.ListedReview.CodingKeys.self)),
        ("ListReviewsParams", keys(IPC.ListReviewsParams.CodingKeys.self)),
        ("ListReviewsResult", keys(IPC.ListReviewsResult.CodingKeys.self)),
        ("SetReviewParams", keys(IPC.SetReviewParams.CodingKeys.self)),
        ("ResolveReviewParams", keys(IPC.ResolveReviewParams.CodingKeys.self)),
    ]

    static let contextItems: [Entry] = [
        ("ContextEvidenceRef", keys(IPC.ContextEvidenceRef.CodingKeys.self)),
        ("ContextStatement", keys(IPC.ContextStatement.CodingKeys.self)),
        ("ContextItem", keys(IPC.ContextItem.CodingKeys.self)),
        ("ContextItemView", keys(IPC.ContextItemView.CodingKeys.self)),
        ("GetContextItemParams", keys(IPC.GetContextItemParams.CodingKeys.self)),
        ("ListContextItemsParams", keys(IPC.ListContextItemsParams.CodingKeys.self)),
        ("ListContextItemsResult", keys(IPC.ListContextItemsResult.CodingKeys.self)),
        ("RecordContextItemParams", keys(IPC.RecordContextItemParams.CodingKeys.self)),
    ]

    private static func keys<K: CodingKey & CaseIterable>(_: K.Type) -> Set<String> {
        Set(K.allCases.map(\.stringValue))
    }

    /// The envelope, hello and drain.
    static let envelope: [Entry] = [
        ("Request", keys(IPC.Request<JSONValue>.CodingKeys.self)),
        ("Response", keys(IPC.Response<JSONValue>.CodingKeys.self)),
        ("Error", keys(IPC.RPCError.CodingKeys.self)),
        ("ErrorData", keys(IPC.ErrorData.CodingKeys.self)),
        ("FieldError", keys(IPC.FieldError.CodingKeys.self)),
        ("Version", keys(IPC.Version.CodingKeys.self)),
        ("VersionRange", keys(IPC.VersionRange.CodingKeys.self)),
        ("HelloParams", keys(IPC.HelloParams.CodingKeys.self)),
        ("ClientInfo", keys(IPC.ClientInfo.CodingKeys.self)),
        ("HelloResult", keys(IPC.HelloResult.CodingKeys.self)),
        ("ServerInfo", keys(IPC.ServerInfo.CodingKeys.self)),
        ("StoreInfo", keys(IPC.StoreInfo.CodingKeys.self)),
        ("Actor", keys(IPC.Actor.CodingKeys.self)),
        ("ClientRef", keys(IPC.ClientRef.CodingKeys.self)),
        ("Workspace", keys(IPC.Workspace.CodingKeys.self)),
        ("Limits", keys(IPC.Limits.CodingKeys.self)),
        ("DrainParams", keys(IPC.DrainParams.CodingKeys.self)),
        ("DrainRefusal", keys(IPC.DrainRefusal.CodingKeys.self)),
        ("DrainResult", keys(IPC.DrainResult.CodingKeys.self)),
    ]

    /// Tasks and their commands.
    static let tasks: [Entry] = [
        ("Deadline", keys(IPC.Deadline.CodingKeys.self)),
        ("DeadlineSpec", keys(IPC.DeadlineSpec.CodingKeys.self)),
        ("TaskSummary", keys(IPC.TaskSummary.CodingKeys.self)),
        ("Task", IPC.Task.memberNames),
        ("Reminder", keys(IPC.Reminder.CodingKeys.self)),
        ("Occurrence", keys(IPC.Occurrence.CodingKeys.self)),
        ("TaskDetail", IPC.TaskDetail.memberNames),
        ("OriginSummary", keys(IPC.OriginSummary.CodingKeys.self)),
        ("OrganizationAssignedBy", keys(IPC.OrganizationAssignedBy.CodingKeys.self)),
        ("Origin", keys(IPC.Origin.CodingKeys.self)),
        ("CreateTaskParams", keys(IPC.CreateTaskParams.CodingKeys.self)),
        ("CompleteTaskParams", keys(IPC.CompleteTaskParams.CodingKeys.self)),
        ("ReopenTaskParams", keys(IPC.ReopenTaskParams.CodingKeys.self)),
        ("ChangeTaskParams", keys(IPC.ChangeTaskParams.CodingKeys.self)),
        ("TaskIdentityParams", keys(IPC.TaskIdentityParams.CodingKeys.self)),
        ("SetTaskStatusParams", keys(IPC.SetTaskStatusParams.CodingKeys.self)),
        ("UpdateTaskParams", keys(IPC.UpdateTaskParams.CodingKeys.self)),
        ("MoveTaskParams", keys(IPC.MoveTaskParams.CodingKeys.self)),
        ("AssignTaskOrganizationParams", keys(IPC.AssignTaskOrganizationParams.CodingKeys.self)),
        ("UpdateOrganizationParams", keys(IPC.UpdateOrganizationParams.CodingKeys.self)),
        ("GetTaskParams", keys(IPC.GetTaskParams.CodingKeys.self)),
        ("ListTasksParams", keys(IPC.ListTasksParams.CodingKeys.self)),
        ("ListTasksResult", keys(IPC.ListTasksResult.CodingKeys.self)),
        ("SearchTasksParams", keys(IPC.SearchTasksParams.CodingKeys.self)),
        ("SearchHit", IPC.SearchHit.memberNames),
        ("SearchTasksResult", keys(IPC.SearchTasksResult.CodingKeys.self)),
        ("Affected", keys(IPC.Affected.CodingKeys.self)),
        ("Ref", keys(IPC.Ref.CodingKeys.self)),
        ("MutationResult", keys(IPC.MutationResult.CodingKeys.self)),
        ("FlowSelection", keys(IPC.FlowSelection.CodingKeys.self)),
        ("Proof", keys(IPC.FlowProof.CodingKeys.self)),
    ]

    /// The change feed.
    static let changes: [Entry] = [
        ("ReplicaParams", keys(IPC.ReplicaParams.CodingKeys.self)),
        ("ReplicaConflict", keys(IPC.ReplicaConflict.CodingKeys.self)),
        ("ReplicaStatus", keys(IPC.ReplicaStatus.CodingKeys.self)),
        ("Resolution", keys(IPC.Resolution.CodingKeys.self)),
        ("ListChangesParams", keys(IPC.ListChangesParams.CodingKeys.self)),
        ("Change", keys(IPC.Change.CodingKeys.self)),
        ("ListChangesResult", keys(IPC.ListChangesResult.CodingKeys.self)),
    ]

    /// Groups, organizations, contexts, contacts and links.
    static let places: [Entry] = [
        ("Group", keys(IPC.Group.CodingKeys.self)),
        ("ListGroupsParams", keys(IPC.ListGroupsParams.CodingKeys.self)),
        ("ListGroupsResult", keys(IPC.ListGroupsResult.CodingKeys.self)),
        ("CreateGroupParams", keys(IPC.CreateGroupParams.CodingKeys.self)),
        ("UpdateGroupParams", keys(IPC.UpdateGroupParams.CodingKeys.self)),
        ("MoveGroupParams", keys(IPC.MoveGroupParams.CodingKeys.self)),
        ("ChangeGroupParams", keys(IPC.ChangeGroupParams.CodingKeys.self)),
        ("DeleteGroupParams", keys(IPC.DeleteGroupParams.CodingKeys.self)),
        ("Organization", keys(IPC.Organization.CodingKeys.self)),
        ("ParkContextParams", keys(IPC.ParkContextParams.CodingKeys.self)),
        ("ResumeContextParams", keys(IPC.ResumeContextParams.CodingKeys.self)),
        ("GetContextParams", keys(IPC.GetContextParams.CodingKeys.self)),
        ("GetContextResult", keys(IPC.GetContextResult.CodingKeys.self)),
        ("ContextCard", keys(IPC.ContextCard.CodingKeys.self)),
        ("ContextSnapshot", keys(IPC.ContextSnapshot.CodingKeys.self)),
        ("ContextConflict", keys(IPC.ContextConflict.CodingKeys.self)),
        ("ContextChangesParams", keys(IPC.ContextChangesParams.CodingKeys.self)),
        ("ContextChangesResult", keys(IPC.ContextChangesResult.CodingKeys.self)),
        ("ContextChange", keys(IPC.ContextChange.CodingKeys.self)),
        ("MarkContextSeenParams", keys(IPC.MarkContextSeenParams.CodingKeys.self)),
        ("ContextSeen", keys(IPC.ContextSeen.CodingKeys.self)),
        ("ContextObligation", keys(IPC.ContextObligation.CodingKeys.self)),
        ("ContextActivity", keys(IPC.ContextActivity.CodingKeys.self)),
        ("RecentContextsParams", keys(IPC.RecentContextsParams.CodingKeys.self)),
        ("RecentContextsResult", keys(IPC.RecentContextsResult.CodingKeys.self)),
        ("RecentContext", keys(IPC.RecentContext.CodingKeys.self)),
        ("Contact", keys(IPC.Contact.CodingKeys.self)),
        ("ContactMethod", keys(IPC.ContactMethod.CodingKeys.self)),
        ("ContactSummary", keys(IPC.ContactSummary.CodingKeys.self)),
        ("ListContactsResult", keys(IPC.ListContactsResult.CodingKeys.self)),
        ("TaskContact", keys(IPC.TaskContact.CodingKeys.self)),
        ("TaskLink", keys(IPC.TaskLink.CodingKeys.self)),
        ("AddTaskLinkParams", keys(IPC.AddTaskLinkParams.CodingKeys.self)),
        ("UpdateTaskLinkParams", keys(IPC.UpdateTaskLinkParams.CodingKeys.self)),
        ("AddTaskContactParams", keys(IPC.AddTaskContactParams.CodingKeys.self)),
        ("RemoveTaskRelationParams", keys(IPC.RemoveTaskRelationParams.CodingKeys.self)),
        ("ContactMethodSpec", keys(IPC.ContactMethodSpec.CodingKeys.self)),
        ("CreateContactParams", keys(IPC.CreateContactParams.CodingKeys.self)),
        ("ListContactsParams", keys(IPC.ListContactsParams.CodingKeys.self)),
    ]

    /// Reminders and alerts.
    static let reminders: [Entry] = [
        ("SnoozeTaskParams", keys(IPC.SnoozeTaskParams.CodingKeys.self)),
        ("EndSnoozeParams", keys(IPC.EndSnoozeParams.CodingKeys.self)),
        ("AcknowledgeReminderParams", keys(IPC.AcknowledgeReminderParams.CodingKeys.self)),
        ("CreateReminderParams", keys(IPC.CreateReminderParams.CodingKeys.self)),
        ("UpdateReminderParams", keys(IPC.UpdateReminderParams.CodingKeys.self)),
        ("DeleteReminderParams", keys(IPC.DeleteReminderParams.CodingKeys.self)),
        ("ListAlertsParams", keys(IPC.ListAlertsParams.CodingKeys.self)),
        ("Alert", keys(IPC.Alert.CodingKeys.self)),
        ("ListAlertsResult", keys(IPC.ListAlertsResult.CodingKeys.self)),
    ]

    static let channels: [Entry] = [
        ("Channel", keys(IPC.Channel.CodingKeys.self)),
        ("ChannelAudience", keys(IPC.ChannelAudience.CodingKeys.self)),
        ("ChannelHealth", keys(IPC.ChannelHealth.CodingKeys.self)),
        ("ChannelPairing", keys(IPC.ChannelPairing.CodingKeys.self)),
        ("ChannelRefusal", keys(IPC.ChannelRefusal.CodingKeys.self)),
        ("QuietHours", keys(IPC.QuietHours.CodingKeys.self)),
        ("AudienceSpec", keys(IPC.AudienceSpec.CodingKeys.self)),
        ("ListChannelsParams", keys(IPC.ListChannelsParams.CodingKeys.self)),
        ("ListChannelsResult", keys(IPC.ListChannelsResult.CodingKeys.self)),
        ("ChannelParams", keys(IPC.ChannelParams.CodingKeys.self)),
        ("AddChannelParams", keys(IPC.AddChannelParams.CodingKeys.self)),
        ("ChangeChannelParams", keys(IPC.ChangeChannelParams.CodingKeys.self)),
        ("SetChannelTokenParams", keys(IPC.SetChannelTokenParams.CodingKeys.self)),
        ("SetChannelTokenResult", keys(IPC.SetChannelTokenResult.CodingKeys.self)),
        ("PairChannelResult", keys(IPC.PairChannelResult.CodingKeys.self)),
        ("ChannelIdentity", keys(IPC.ChannelIdentity.CodingKeys.self)),
        ("TestChannelResult", keys(IPC.TestChannelResult.CodingKeys.self)),
        ("QuietHoursSpec", keys(IPC.QuietHours.CodingKeys.self)),
        (
            "UpdateChannelParams",
            keys(IPC.ChangeChannelParams.CodingKeys.self)
                .union(keys(IPC.UpdateChannelParams.CodingKeys.self))
        ),
    ]

    static let sources: [Entry] = [
        ("Proposal", keys(IPC.Proposal.CodingKeys.self)),
        ("ReviewMetrics", keys(IPC.ReviewMetrics.CodingKeys.self)),
        ("AttemptBreakdown", keys(IPC.AttemptBreakdown.CodingKeys.self)),
        ("Schedule", keys(IPC.Schedule.CodingKeys.self)),
        ("SourceSchedule", keys(IPC.SourceSchedule.CodingKeys.self)),
    ]
}

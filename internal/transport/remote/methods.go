package remote

import "github.com/stokaro/taskline/internal/transport/local/ipc"

// A new socket method remains private until it has a remote policy. In
// particular, files, local execution, enrollment and secrets stay local.
func allowed(method string, write bool) bool {
	switch method {
	case ipc.MethodTasksList, ipc.MethodTasksSearch, ipc.MethodTasksGet, ipc.MethodChangesList,
		ipc.MethodGroupsList, ipc.MethodOrganizationsList, ipc.MethodContactsGet, ipc.MethodContactsList,
		ipc.MethodContextGet, ipc.MethodContextRecent, ipc.MethodContextChanges, ipc.MethodContextItemsGet,
		ipc.MethodContextItemsList, ipc.MethodReviewsList,
		ipc.MethodAlertsList, ipc.MethodProposalsList, ipc.MethodCollectItems:
		return true
	case ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksMove, ipc.MethodTasksComplete,
		ipc.MethodTasksCancel, ipc.MethodTasksReopen, ipc.MethodTasksSetStatus, ipc.MethodTasksArchive,
		ipc.MethodTasksUnarchive, ipc.MethodTasksDelete, ipc.MethodTasksRestore, ipc.MethodTasksMerge,
		ipc.MethodTasksSplit, ipc.MethodTasksAssignOrganization, ipc.MethodTasksAddLink, ipc.MethodTasksUpdateLink,
		ipc.MethodTasksRemoveLink, ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact,
		ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate,
		ipc.MethodRemindersDelete, ipc.MethodRemindersAcknowledge, ipc.MethodOrganizationsCreate, ipc.MethodOrganizationsRename,
		ipc.MethodGroupsCreate, ipc.MethodGroupsMove,
		ipc.MethodGroupsUpdate, ipc.MethodGroupsArchive, ipc.MethodGroupsUnarchive, ipc.MethodGroupsDelete,
		ipc.MethodContactsCreate, ipc.MethodContactsUpdate, ipc.MethodContactsDelete, ipc.MethodContextPark,
		ipc.MethodContextResume, ipc.MethodContextMarkSeen, ipc.MethodContextFeedback, ipc.MethodContextItemsRecord,
		ipc.MethodAttentionGet, ipc.MethodAssistanceGet, ipc.MethodAttentionSet, ipc.MethodReviewsSet,
		ipc.MethodReviewsResolve, ipc.MethodAssistanceSet,
		ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss, ipc.MethodProposalsAssociate,
		ipc.MethodProposalsSeparate, ipc.MethodCredentialsList, ipc.MethodCredentialsSetBudget, ipc.MethodCredentialsPause,
		ipc.MethodCredentialsResume, ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodSourcesMetrics,
		ipc.MethodSourcesRefresh, ipc.MethodSourcesSetSchedule, ipc.MethodChannelsList, ipc.MethodChannelsGet:
		return write
	default:
		return false
	}
}

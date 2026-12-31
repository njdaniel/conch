package schema

import "regexp"

// Vocabularies is every closed vocabulary in this package: each string type
// whose values are a fixed list, keyed by the type's Go name, with its values
// in the order their constants are declared. cmd/schema-ts reads it to write
// the TypeScript union and validator for each one a generated type uses
// (issue #348), so the web client refuses exactly the values Go refuses.
//
// It is the one place the values are listed outside the type's own file.
// vocabularies_test.go reads this package's source and fails when a type's
// constants, its Valid() switch or its …Names() string disagree with the list
// here, so a value added to Go and not here fails go test.
var Vocabularies = map[string][]string{
	"AccountNoticeKind": values(
		AccountNoticeKindPasswordSetByLink, AccountNoticeKindOperatorSignInKept, AccountNoticeKindRecoveryRequested, AccountNoticeKindPasswordResetWithRecoveryCode,
		AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling, AccountNoticeKindAgentSponsorReassigned,
		AccountNoticeKindPasskeyAdded, AccountNoticeKindPasskeyRemoved,
		AccountNoticeKindTwoFactorRemoved, AccountNoticeKindTwoFactorEnrolled, AccountNoticeKindOperatorJoinedByStanding,
		AccountNoticeKindOperatorGrantedManagesByStanding,
	),
	"ActivityKind": values(
		ActivityKindRunStarted, ActivityKindCommandStarted, ActivityKindCommandFinished,
		ActivityKindReplyPosted, ActivityKindApprovalRequested, ActivityKindApprovalResolved,
		ActivityKindInterventionReceived, ActivityKindRunEnded,
	),
	"AgentTier":       values(AgentTierC, AgentTierA, AgentTierH),
	"ApprovalState":   values(ApprovalStatePending, ApprovalStateEscalated, ApprovalStateResolved, ApprovalStateExpired),
	"AudienceKind":    values(AudienceKindNet, AudienceKindPrincipals),
	"CredentialScope": values(CredentialScopeFull, CredentialScopeSetup),
	"Capability": values(
		CapabilityMessagesRead, CapabilityMessagesPost,
		CapabilityApprovalsRequest, CapabilityApprovalsAwait, CapabilityApprovalsCheck,
		CapabilitySessionsManage, CapabilityRunsManage, CapabilityAdminAct,
		CapabilityFilesUpload,
		CapabilityChannelsCreateOwned, CapabilityChannelsJoinPublic, CapabilityDirectoryRead,
		CapabilityVoiceJoin,
	),
	"ChannelPermission": values(
		ChannelPermissionRead, ChannelPermissionPost, ChannelPermissionPostNet,
		ChannelPermissionWhisper, ChannelPermissionWhisperAgent, ChannelPermissionAttach,
		ChannelPermissionVoiceListen, ChannelPermissionVoiceTalk,
	),
	"DiagnosticEventKind": values(
		DiagnosticSocketOpen, DiagnosticSocketClose, DiagnosticReconnect,
		DiagnosticHTTPFailure, DiagnosticVoiceState, DiagnosticDeviceError,
	),
	"DiagnosticSocket": values(DiagnosticSocketMessages, DiagnosticSocketEvents, DiagnosticSocketVoice),
	"DiagnosticVoiceStateName": values(
		DiagnosticVoiceIdle, DiagnosticVoiceConnecting, DiagnosticVoiceConnected,
		DiagnosticVoiceReconnecting, DiagnosticVoiceUnavailable, DiagnosticVoiceStopped,
	),
	"EscalationTargetKind": values(EscalationTargetPrincipal, EscalationTargetNtfyTopic),
	"GuestEndReason":       values(GuestEndVisit, GuestEndIdle, GuestEndExpired, GuestEndOperator, GuestEndRestore),
	"GuestOrigin":          values(GuestOriginAddress, GuestOriginInvite),
	"GuestState":           values(GuestStateActive, GuestStateEnded, GuestStateConverted),
	"HealthVoice":          values(HealthVoiceOK, HealthVoiceUnavailable, HealthVoiceNotConfigured),
	"IdentityClass":        values(IdentityGuest, IdentityMember, IdentityOperator, IdentityAgent),
	"InviteJoinMode":       values(InviteJoinAccount, InviteJoinGuest, InviteJoinBoth),
	"InviteKind":           values(InviteKindPersonal, InviteKindOpen),
	"InviteeDepth":         values(InviteeDepthDirect, InviteeDepthAll),
	"InterventionKind":     values(InterventionKindMessage, InterventionKindCancel, InterventionKindPause, InterventionKindResume),
	"InterventionState": values(
		InterventionStateRequested, InterventionStateAcknowledged, InterventionStateApplied, InterventionStateFailed,
	),
	"JoinWarning": values(
		JoinWarningLiveGuestsRemain, JoinWarningTrustedProxyUnset, JoinWarningOneAddress, JoinWarningReservedNamesInUse,
		JoinWarningServerNameInUse, JoinWarningNoDefaultChannel, JoinWarningMembersCanInvite,
	),
	"LoginNext":       values(LoginNextSignedIn, LoginNextTOTP, LoginNextSecondFactor),
	"NetRole":         values(NetRoleMember, NetRoleMonitor),
	"OpenJoiningMode": values(OpenJoiningOff, OpenJoiningGuest, OpenJoiningAccount, OpenJoiningBoth),
	"OptionKind":      values(OptionKindApprove, OptionKindReject, OptionKindCustom),
	"Outcome":         values(OutcomeApproved, OutcomeRejected, OutcomeCustom, OutcomeExpired),
	"PrincipalKind":   values(PrincipalHuman, PrincipalAgent),
	"PrincipalRole":   values(RoleOperator, RoleMember),
	"PrincipalState":  values(PrincipalStateActive, PrincipalStateDisabled, PrincipalStateHidden),
	"ProfileBadgeColour": values(
		ProfileBadgeColourGreen, ProfileBadgeColourBlue, ProfileBadgeColourViolet,
		ProfileBadgeColourPink, ProfileBadgeColourOrange, ProfileBadgeColourCyan,
	),
	"ProfileBadgeIcon": values(
		ProfileBadgeIconStar, ProfileBadgeIconHeart, ProfileBadgeIconFlame, ProfileBadgeIconBolt,
		ProfileBadgeIconSun, ProfileBadgeIconMoon, ProfileBadgeIconLeaf, ProfileBadgeIconFlower,
		ProfileBadgeIconPaw, ProfileBadgeIconCoffee, ProfileBadgeIconCake, ProfileBadgeIconMusic,
		ProfileBadgeIconDice, ProfileBadgeIconGamepad, ProfileBadgeIconSword, ProfileBadgeIconBook,
		ProfileBadgeIconBrush, ProfileBadgeIconRocket, ProfileBadgeIconTrophy, ProfileBadgeIconBug,
	),
	"ProblemReportOften": values(
		ProblemReportOftenEveryTime, ProblemReportOftenSometimes, ProblemReportOftenOnce,
	),
	"ProblemReportState": values(ProblemReportStateOpen, ProblemReportStateFiled),
	"SignInLinkPurpose": values(
		SignInLinkPurposeSignIn, SignInLinkPurposeDevice, SignInLinkPurposeReset,
		SignInLinkPurposeEnrollment, SignInLinkPurposeConversion,
	),
	"SocketCloseReason": values(
		SocketCloseClient, SocketCloseServerShutdown, SocketCloseKeepaliveTimeout, SocketCloseRevoked,
		SocketCloseRemoved, SocketCloseVoiceRemoved, SocketCloseSlowConsumer, SocketCloseSessionEnded,
		SocketCloseError,
	),
	"RunState": values(
		RunStateQueued, RunStateStarting, RunStateRunning, RunStateBlocked,
		RunStateWaiting, RunStateCompleted, RunStateFailed, RunStateCancelled,
	),
	"ServerMode":   values(ServerModeTemporary),
	"SessionState": values(SessionStateOnline, SessionStateStale, SessionStateOffline),
	"SessionStatus": values(
		SessionStatusOnline, SessionStatusIdle, SessionStatusRunning, SessionStatusBlocked,
		SessionStatusWaiting, SessionStatusFailed, SessionStatusStale, SessionStatusOffline,
	),
	"TradeSide": values(TradeSideBuy, TradeSideSell),
	"VoiceControlBlock": values(
		VoiceControlBlockNotConnected, VoiceControlBlockNoPublishGrant, VoiceControlBlockNoMicrophone,
		VoiceControlBlockDeafened, VoiceControlBlockMuted, VoiceControlBlockKeyDeviceLost,
		VoiceControlBlockMaxTransmit,
	),
	"VoiceControlCapture": values(VoiceControlCaptureOff, VoiceControlCaptureOn, VoiceControlCaptureUnavailable),
	"VoiceControlCommandKind": values(
		VoiceControlCommandStart, VoiceControlCommandSetMute, VoiceControlCommandSetDeafen,
		VoiceControlCommandGetState, VoiceControlCommandLeave,
		VoiceControlCommandSetDevices, VoiceControlCommandSetTalkMode,
	),
	// v3's kinds are a vocabulary of their own: the published v1 and v2
	// commands keep the one above as it is (voice_control_v3.go).
	"VoiceControlCommandKindV3": values(
		VoiceControlCommandV3Start, VoiceControlCommandV3SetMute, VoiceControlCommandV3SetDeafen,
		VoiceControlCommandV3GetState, VoiceControlCommandV3Leave,
		VoiceControlCommandV3SetDevices, VoiceControlCommandV3SetTalkMode,
		VoiceControlCommandV3SetShareAudio, VoiceControlCommandV3SetShareAudioMute,
	),
	// v4's, likewise (voice_control_v4.go), with diagnostics and call quality.
	"VoiceControlCommandKindV4": values(
		VoiceControlCommandV4Start, VoiceControlCommandV4SetMute, VoiceControlCommandV4SetDeafen,
		VoiceControlCommandV4GetState, VoiceControlCommandV4Leave,
		VoiceControlCommandV4SetDevices, VoiceControlCommandV4SetTalkMode,
		VoiceControlCommandV4SetShareAudio, VoiceControlCommandV4SetShareAudioMute,
		VoiceControlCommandV4SetDiagnostics, VoiceControlCommandV4GetCallQuality,
	),
	// The one kind v6 adds (voice_control_v6.go).
	"VoiceControlCommandKindV6": values(VoiceControlCommandV6SetVolumes),
	"VoiceControlCredential":    values(VoiceControlCredentialStored, VoiceControlCredentialEnv),
	"VoiceControlErrorCode": values(
		VoiceControlErrorTooLong, VoiceControlErrorMalformed, VoiceControlErrorUnknownSchema,
		VoiceControlErrorUnknownKind, VoiceControlErrorInvalid, VoiceControlErrorIDNotIncreasing,
		VoiceControlErrorNotStarted, VoiceControlErrorAlreadyStarted, VoiceControlErrorStopping,
	),
	"VoiceControlEventKind": values(
		VoiceControlEventHello, VoiceControlEventAck, VoiceControlEventState, VoiceControlEventProtocolError,
	),
	"VoiceControlEventKindV4": values(
		VoiceControlEventV4Ack, VoiceControlEventV4State, VoiceControlEventV4ProtocolError,
		VoiceControlEventV4Levels, VoiceControlEventV4GateEvent, VoiceControlEventV4CallQuality,
	),
	"VoiceControlGateWhyV4": values(
		VoiceControlGateWhyV4Sound, VoiceControlGateWhyV4HangEnded, VoiceControlGateWhyV4Mute,
		VoiceControlGateWhyV4Lock, VoiceControlGateWhyV4Limit,
	),
	"VoiceControlPipeKind": values(VoiceControlPipeKindAttached),
	"VoiceControlPlayback": values(VoiceControlPlaybackOff, VoiceControlPlaybackOn, VoiceControlPlaybackUnavailable),
	"VoiceControlPhase": values(
		VoiceControlPhaseStarting, VoiceControlPhaseConnecting, VoiceControlPhaseConnected,
		VoiceControlPhaseReconnecting, VoiceControlPhaseStopping, VoiceControlPhaseStopped,
		VoiceControlPhaseFailed,
	),
	"VoiceControlPTT": values(
		VoiceControlPTTUnknown, VoiceControlPTTReady, VoiceControlPTTNotConfigured, VoiceControlPTTUnavailable, VoiceControlPTTLost,
	),
	"VoiceControlPTTProblem": values(
		VoiceControlPTTProblemCannotOpen, VoiceControlPTTProblemRefused, VoiceControlPTTProblemReadFailed,
		VoiceControlPTTProblemEnded, VoiceControlPTTProblemPartialRecord,
	),
	"VoiceCompanionPublish":    values(VoiceCompanionPublishScreen, VoiceCompanionPublishNone),
	"VoiceShareAudioScope":     values(VoiceShareAudioScopeApplication, VoiceShareAudioScopeSystemExcludingCall),
	"VoiceShareAudioPublisher": values(VoiceShareAudioPublisherCompanion, VoiceShareAudioPublisherPerson),
	"VoiceControlReason": values(
		VoiceControlReasonRoomDeleted, VoiceControlReasonParticipantRemoved, VoiceControlReasonConnectionLost,
		VoiceControlReasonReconnectTimedOut, VoiceControlReasonConnectFailed, VoiceControlReasonServerUnreachable,
		VoiceControlReasonVoiceUnavailable, VoiceControlReasonNoSession, VoiceControlReasonServerShutdown,
		VoiceControlReasonLeft, VoiceControlReasonOwnerLost, VoiceControlReasonSignal,
		VoiceControlReasonNotSignedIn, VoiceControlReasonIdentityMismatch, VoiceControlReasonBadEnvironment,
		VoiceControlReasonBadConfig, VoiceControlReasonVoiceRequiresAuth, VoiceControlReasonNotAPerson,
		VoiceControlReasonVoiceNotAllowed, VoiceControlReasonNotAMember, VoiceControlReasonVoiceNotConfigured,
		VoiceControlReasonDuplicateIdentity, VoiceControlReasonVoiceRemoved, VoiceControlReasonAudioUnavailable,
		VoiceControlReasonStartTimeout, VoiceControlReasonProtocolError, VoiceControlReasonInternalError,
	),
	"VoiceControlShareAudio": values(
		VoiceControlShareAudioOff, VoiceControlShareAudioOn, VoiceControlShareAudioUnavailable,
	),
	"VoiceControlShareAudioProblem": values(
		VoiceControlShareAudioProblemNoPipeWire, VoiceControlShareAudioProblemNoProcessTree,
		VoiceControlShareAudioProblemPublishRefused, VoiceControlShareAudioProblemUnsupportedScope,
		VoiceControlShareAudioProblemUnsupported, VoiceControlShareAudioProblemNotConnected,
		VoiceControlShareAudioProblemNoSources,
	),
	// v5's (voice_control_v5.go): what the share's sound is now.
	"VoiceControlShareAudioSelectionV5": values(
		VoiceControlShareAudioSelectionApp, VoiceControlShareAudioSelectionSystem,
		VoiceControlShareAudioSelectionNoMatch, VoiceControlShareAudioSelectionAmbiguous,
	),
	"VoiceControlShareAudioStreamReason": values(
		VoiceControlShareAudioStreamCaptured, VoiceControlShareAudioStreamCallPlayback,
		VoiceControlShareAudioStreamConchClient, VoiceControlShareAudioStreamConchApplication,
		VoiceControlShareAudioStreamConchName, VoiceControlShareAudioStreamUnknownOwner,
		VoiceControlShareAudioStreamMissingTarget, VoiceControlShareAudioStreamAwaitingApplication,
		VoiceControlShareAudioStreamWrongFormat, VoiceControlShareAudioStreamEnded,
		VoiceControlShareAudioStreamFormatNotSupported,
	),
	"VoiceControlTalkMode": values(VoiceControlTalkModePushToTalk, VoiceControlTalkModeOpen),
	"VoiceDevicesConfig": values(
		VoiceDevicesConfigOK, VoiceDevicesConfigMissing, VoiceDevicesConfigRefused, VoiceDevicesConfigNone,
	),
	"VoiceDevicesPipeWire": values(VoiceDevicesPipeWireOK, VoiceDevicesPipeWireUnavailable),
	"VoiceShareEndReason": values(
		VoiceShareEndSelf, VoiceShareEndOperator, VoiceShareEndLeft,
		VoiceShareEndAccessLost, VoiceShareEndRotated, VoiceShareEndIdle,
	),
	"VoiceCameraEndReason": values(
		VoiceCameraEndSelf, VoiceCameraEndOperator, VoiceCameraEndLeft,
		VoiceCameraEndAccessLost, VoiceCameraEndRotated, VoiceCameraEndIdle,
	),
	// The sharer's declared resolution (issue #1483): the picker's three
	// (#1488, web/src/voice/share.ts ShareResolution), exactly.
	"VoiceShareResolution":   values(VoiceShareResolution720p, VoiceShareResolution1080p, VoiceShareResolutionSource),
	"VoiceShareResolutionV3": values(VoiceShareV3Resolution480p, VoiceShareV3Resolution720p, VoiceShareV3Resolution1080p, VoiceShareV3Resolution1440p, VoiceShareV3ResolutionSource),
	"VoiceTransmitState":     values(VoiceTransmitStateStarted, VoiceTransmitStateStopped),

	// Roles and permissions (ADR-014, issue #1012). Permission is in catalog
	// order, the order of Permissions. Row 12, use_camera, is ADR-015's;
	// row 13, create_temporary_rooms, is Permissions V2 B3's (#3230).
	"Permission": values(
		PermCreatePublicChannels, PermCreatePrivateChannels, PermMakeMemberLinks, PermSeeMemberDirectory,
		PermUseVoice, PermShareScreen, PermManageMembers, PermActAsMembers, PermManageChannels,
		PermChangeServerSettings, PermReadAuditLog, PermUseCamera, PermCreateTemporaryRooms,
	),
	"PermissionRole":   values(PermissionRoleMember, PermissionRoleOperator),
	"PermissionPreset": values(PresetPersonal, PresetGroup),
	"PermissionsWarning": values(
		PermissionsWarningDefaultChannelExposesMembers, PermissionsWarningOpenSignupOn,
		PermissionsWarningMemberLinksWhileInviteOnly,
	),
	"IssuedKind": values(IssuedCredential, IssuedHook),
	// A hook's body format (issue #3036, webhook-adapter.md §13).
	"HookFormat": values(HookFormatConch, HookFormatDiscord, HookFormatSlack),
	// The setup choice (Permissions V2 B1, design §4.1).
	"SetupChoice": values(SetupChoicePending, SetupChoiceOpen, SetupChoiceRestricted, SetupChoiceExisting),
	// The limits block (Permissions V2 B6, issue #3156), in the block's
	// order, the order of PermissionLimits.
	"PermissionLimit": values(
		LimitMemberLinkAllowance, LimitMemberLinksPerHour, LimitChannelsPerDay, LimitChannelsPerMember,
		LimitTemporaryRoomsOwnedPerPerson, LimitTemporaryRoomCreationsPerHour, LimitTemporaryRoomsAtOnce, LimitTemporaryRoomMaxCapacity,
	),
	// Temporary voice rooms (Permissions V2 B3, issue #3231): who may open
	// a room, why its owner changed and why it closed. Closed and
	// client-tolerant: a client shows one it does not know by its name.
	"TemporaryRoomAccess":            values(TemporaryRoomMemberVisible, TemporaryRoomInviteOnly),
	"TemporaryRoomOwnerChangeReason": values(TemporaryRoomOwnerLeft, TemporaryRoomOwnerIneligible, TemporaryRoomOwnerBanned, TemporaryRoomOwnerReassigned, TemporaryRoomOwnerNoneEligible, TemporaryRoomOwnerFilled),
	"TemporaryRoomCloseReason":       values(TemporaryRoomCloseEmpty, TemporaryRoomCloseEnded, TemporaryRoomCloseFeatureOff, TemporaryRoomCloseReconciled),
	// Member profiles (Permissions V2 B6, issue #3159): the three a writer
	// may choose, in MemberProfiles order, then custom, which only the
	// server stores.
	"MemberProfile": values(ProfilePrivate, ProfileCommunity, ProfileWorkplace, ProfileCustom),
	// Who can, and why (Permissions V2 B7a-2, issue #3251, D-B7-2): the
	// actions, the catalog in its order then the channel acts, with no DM
	// or call action; and the kinds of link of the chain. Both closed and
	// client-tolerant.
	"PermissionWhyAction": values(PermissionWhyActions()...),
	"PermissionWhyLinkKind": values(
		PermissionWhyLinkRoleCell, PermissionWhyLinkOwner, PermissionWhyLinkBrake,
		PermissionWhyLinkChannelMembership, PermissionWhyLinkPostingRule, PermissionWhyLinkManagerStanding,
		PermissionWhyLinkRoomOwnerStanding, PermissionWhyLinkManifestGrant, PermissionWhyLinkSponsorCeiling,
		PermissionWhyLinkSuspendedGrant,
	),
	// The permission audit view's categories (Permissions V2 B7a-4, issue
	// #3253): closed and client-tolerant.
	"PermissionAuditCategory": values(
		PermissionAuditPermissions, PermissionAuditBrakes, PermissionAuditAgents, PermissionAuditMemberLinks,
		PermissionAuditOperatorStanding, PermissionAuditTemporaryRooms, PermissionAuditAll,
	),

	// Preview as member (issue #1007, docs/design/permission-preview.md §8):
	// what kind of nobody a preview answer is the view of.
	"PreviewSimulation": values(PreviewSimulationRole),

	// The community model (ADR-013, issue #978). InviteKindV2 and
	// DirectoryScope are closed and client-tolerant.
	"ChannelVisibility": values(ChannelPublic, ChannelPrivate),
	"ChannelPosting":    values(ChannelPostingEveryone, ChannelPostingManagers),
	"InviteKindV2":      values(InviteKindMember),
	// Member link requests (Permissions V2 B2b, issue #2949): closed and
	// client-tolerant.
	"MemberLinkRequestState": values(MemberLinkRequestPending, MemberLinkRequestApproved, MemberLinkRequestRefused,
		MemberLinkRequestExpired, MemberLinkRequestClaimed),
	"DirectoryScope": values(DirectoryScopeEveryone, DirectoryScopeSharedChannels),

	// Agent sponsors and the grant ceiling (Permissions V2 B5, issue #3146):
	// how a membership was made, and why a grant is suspended. Both closed
	// and client-tolerant. break_glass is in the first from its first
	// version (04-multi-community.md §7.1).
	"ChannelMembershipVia": values(
		ChannelMembershipViaInvite, ChannelMembershipViaSelfJoin, ChannelMembershipViaAdded,
		ChannelMembershipViaOperatorStanding, ChannelMembershipViaBreakGlass,
	),
	"SuspendedGrantReason": values(
		SuspendedGrantSponsorLacksPermission, SuspendedGrantSponsorNotMember,
		SuspendedGrantSponsorMembershipByOperatorStanding,
		SuspendedGrantSponsorLacksUseVoice, SuspendedGrantSponsorLacksUseCamera, SuspendedGrantSponsorLacksShareScreen,
	),
	// Agent scope re-approval (Permissions V2 B5g, issue #3151): where a
	// held widening is, and why one was voided. Both closed and
	// client-tolerant.
	"AgentScopeRequestState": values(
		AgentScopeRequestPending, AgentScopeRequestApproved, AgentScopeRequestRefused,
		AgentScopeRequestExpired, AgentScopeRequestApplied, AgentScopeRequestVoided,
	),
	"AgentScopeVoidReason": values(
		AgentScopeVoidStale, AgentScopeVoidSponsorChanged, AgentScopeVoidPaused, AgentScopeVoidOverCeiling,
	),

	// AI administrators (issue #1326, docs/design/ai-administrators.md §3.3
	// to §3.6). AdminAction is in catalog order, the order of AdminActions.
	"AdminAction": values(
		AdminActionListMembers, AdminActionCreateMember, AdminActionRenameMember,
		AdminActionSetVoicePermission, AdminActionSetInvitePermission,
		AdminActionDisableMember, AdminActionEnableMember, AdminActionHideMember,
		AdminActionListCredentials, AdminActionRevokeCredential, AdminActionRevokeAllCredentials,
		AdminActionListHooks, AdminActionRevokeHook,
		AdminActionListChannels, AdminActionCreateChannel, AdminActionRenameChannel,
		AdminActionSetChannelDefault, AdminActionSetChannelVisibility,
		AdminActionArchiveChannel, AdminActionRestoreChannel,
		AdminActionListChannelMembers, AdminActionAddChannelMember,
		AdminActionRemoveChannelMember, AdminActionSetChannelMemberRights,
		AdminActionCreateMemberLink, AdminActionListMemberLinks, AdminActionCloseMemberLink,
		AdminActionListLinkJoiners, AdminActionDisableLinkJoiners, AdminActionDisableInvitees,
		AdminActionPauseInvites, AdminActionResumeInvites,
		AdminActionGetJoinSettings, AdminActionSetJoinSettings,
		AdminActionGetPermissions, AdminActionSetPermissions,
		AdminActionListReports, AdminActionGetReport, AdminActionUpdateReport,
		AdminActionExportAudit,
		AdminActionListChannelBans, AdminActionBanChannelMember, AdminActionUnbanChannelMember,
		AdminActionSetChannelTopic, AdminActionRemoveMessage,
		AdminActionListRecoveryRequests, AdminActionIssueRecoveryResetLink, AdminActionSetChannelPosting,
		AdminActionReadPermissionAudit,
	),
	"AdminGate": values(AdminGateDirect, AdminGateApproval),
	"AdminTargetKind": values(
		AdminTargetPrincipal, AdminTargetChannel, AdminTargetCredential,
		AdminTargetHook, AdminTargetInvite, AdminTargetReport, AdminTargetRecoveryRequest,
	),
	"AdminActionStatus": values(AdminActionRan, AdminActionPendingApproval),

	// Phone push and notification preferences (issue #1712,
	// docs/design/mobile-notifications.md §9.1).
	"NotificationKind":   values(NotificationKindMessage, NotificationKindMention, NotificationKindWhisper, NotificationKindDirect),
	"NotificationPolicy": values(NotificationPolicyOff, NotificationPolicyMentions, NotificationPolicyAll),
	// Channel notification settings (issue #1831).
	"NotificationLevel": values(NotificationLevelDefault, NotificationLevelOff, NotificationLevelMentions, NotificationLevelAll),
	"NotificationMute": values(
		NotificationMuteOff, NotificationMute15m, NotificationMute1h, NotificationMute3h,
		NotificationMute8h, NotificationMute24h, NotificationMuteIndefinite,
	),
	"PushPlatform": values(PushPlatformIOS, PushPlatformAndroid, PushPlatformWeb),
	"PushProvider": values(PushProviderAPNs, PushProviderFCM),
	"PushRegistrationEndReason": values(
		PushRegistrationEndSelf, PushRegistrationEndCredentialRevoked, PushRegistrationEndCredentialExpired,
		PushRegistrationEndProviderRejected, PushRegistrationEndStale,
	),
	"PushTransport": values(PushTransportWebPush, PushTransportRelay),

	// Local direct messages (issue #2016, ADR-017).
	"DMState":            values(DMStateOpen, DMStateArchived, DMStateHidden),
	"DMOrder":            values(DMOrderAsc, DMOrderDesc),
	"DMAcceptPolicy":     values(DMAcceptEveryone, DMAcceptSharedChannel, DMAcceptNobody),
	"DMChangeKind":       values(DMChangeOpened, DMChangeRead, DMChangeState, DMChangeParticipant),
	"MessageContextKind": values(MessageContextChannel, MessageContextDirect),

	// Private calls (issue #2029, DRAFT pending ADR-017).
	"PrivateCallState": values(
		PrivateCallStateUnavailable, PrivateCallStateRinging, PrivateCallStateAccepted,
		PrivateCallStateActive, PrivateCallStateDeclined, PrivateCallStateCancelled,
		PrivateCallStateMissed, PrivateCallStateEnded, PrivateCallStateFailed,
	),
	"PrivateCallReason": values(
		PrivateCallReasonHangup, PrivateCallReasonGone,
		PrivateCallReasonJoinTimeout, PrivateCallReasonServerRestart,
	),
	"PrivateCallRole": values(PrivateCallRoleCaller, PrivateCallRoleCallee),

	// Chat message translation (issue #2835, docs/design/chat-translation.md
	// §4.5). Language tags are not a closed list (the provider's list is the
	// server's), so they are checked by ValidLanguageTag below instead.
	"TranslationMode":        values(TranslationModeAuto, TranslationModeExplicit),
	"TranslationMessageKind": values(TranslationMessageChannel, TranslationMessageDM),
	"TranslationState": values(
		TranslationStateTranslated, TranslationStateSameLanguage, TranslationStateUncertain,
		TranslationStateNoText, TranslationStateNotTranslatable, TranslationStateUnsupportedLanguage,
		TranslationStatePending, TranslationStateFailed, TranslationStateTranslationOff,
		TranslationStateRemoteNotAllowed, TranslationStateRateLimited, TranslationStateLimitReached,
		TranslationStateNotFound,
	),
	"TranslationReason": values(
		TranslationReasonMarkupLost, TranslationReasonProviderUnavailable, TranslationReasonProviderRedirect,
		TranslationReasonProviderTimeout, TranslationReasonProviderError, TranslationReasonQueueFull,
	),
	"TranslationLocality": values(TranslationLocalitySelfHosted, TranslationLocalityHosted),
	"TranslationPartKind": values(
		TranslationPartText, TranslationPartLink, TranslationPartMention, TranslationPartEmoji,
		TranslationPartCode, TranslationPartCodeBlock, TranslationPartSpoiler,
	),
	"TranslationResetScope":  values(TranslationResetServer, TranslationResetChannel, TranslationResetDM),
	"TranslationResetReason": values(TranslationResetProviderChanged, TranslationResetOff),

	// Server chatbots (issue #2924, docs/design/server-chatbots.md §2.1,
	// §2.5).
	"BotProviderAdapter":  values(BotAdapterOllama, BotAdapterOpenAICompatible, BotAdapterAnthropic, BotAdapterGemini),
	"BotProviderLocality": values(BotLocalitySelfHosted, BotLocalityHosted),
	"BotTrigger":          values(BotTriggerMentionOrReply, BotTriggerAll),
	"BotMemory":           values(BotMemoryNone),
	"ChannelBotsPolicy":   values(ChannelBotsOff, ChannelBotsSelfHostedOnly, ChannelBotsAny),
	// Channel notices (issue #3189, design §2.5): what a server-written
	// line in a channel says.
	"ChannelNoticeKind": values(ChannelNoticeBotJoined, ChannelNoticeBotDisclosureChanged, ChannelNoticeBotPolicyChanged, ChannelNoticeBotOptInVoided),

	// Signed desktop updates (ADR-022, issue #2972, design §3.2): what each
	// update document says it is, and the feed's coordinates.
	"UpdateFeedType":           values(UpdateFeedTypeFeed),
	"UpdateFeedSignaturesType": values(UpdateFeedSignaturesTypeList),
	"UpdateManifestType":       values(UpdateManifestTypeManifest),
	"UpdateKeysType":           values(UpdateKeysTypeList),
	"UpdateComponent":          values(UpdateComponentDesktop),
	"UpdateChannel":            values(UpdateChannelAlpha, UpdateChannelBeta, UpdateChannelStable),
	"UpdatePlatform":           values(UpdatePlatformLinuxX64, UpdatePlatformWindowsX64, UpdatePlatformMacOSArm64),

	// Passkeys (ADR-025, passkey.go, issue #3083).
	"SecondFactor": values(SecondFactorTOTP, SecondFactorPasskey),
	"AuthFactor":   values(AuthFactorPassword, AuthFactorTOTP, AuthFactorPasskey),
	"PasskeyRegisteredWith": values(
		PasskeyRegisteredWithSetup, PasskeyRegisteredWithPassword,
		PasskeyRegisteredWithTwoFactor, PasskeyRegisteredWithPasskey,
	),
	"PasskeysLeft":          values(PasskeysLeftNotSelfMade),
	"PasskeyHandoffPurpose": values(PasskeyHandoffSignIn, PasskeyHandoffReauth),
	"PasskeyHandoffReturn":  values(PasskeyHandoffReturnLink, PasskeyHandoffReturnLoopback),
	"PasskeyCredentialType": values(PasskeyCredentialTypePublicKey),
	"PasskeyAttestation":    values(PasskeyAttestationNone),
	"PasskeyUserVerification": values(
		PasskeyUserVerificationRequired, PasskeyUserVerificationPreferred, PasskeyUserVerificationDiscouraged,
	),
	"PasskeyResidentKey": values(
		PasskeyResidentKeyRequired, PasskeyResidentKeyPreferred, PasskeyResidentKeyDiscouraged,
	),
	"PasskeyAuthenticatorAttachment": values(PasskeyAttachmentPlatform, PasskeyAttachmentCrossPlatform),
	"PasskeyHint":                    values(PasskeyHintSecurityKey, PasskeyHintClientDevice, PasskeyHintHybrid),
}

// LanguageTagPattern is the BCP 47 subset Conch accepts as a language tag
// (issue #2835, docs/design/chat-translation.md §4.5): a 2- or 3-letter
// lowercase language, then optionally a title-case 4-letter script, then
// optionally an uppercase 2-letter or 3-digit region, in canonical case:
// "en", "fil", "zh-Hant", "pt-BR", "es-419", "sr-Latn-RS". Variants,
// extensions and private use are refused. The server canonicalizes a
// provider's codes into this form before listing them; the web client reads
// the same pattern as LANGUAGE_TAG_PATTERN.
const LanguageTagPattern = `^[a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?$`

var languageTagRE = regexp.MustCompile(LanguageTagPattern)

// ValidLanguageTag reports whether tag is in the LanguageTagPattern subset.
func ValidLanguageTag(tag string) bool {
	return languageTagRE.MatchString(tag)
}

// values lists a vocabulary by its constants, so an entry above cannot hold a
// value that is not one, nor mix two types' constants.
func values[T ~string](vs ...T) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = string(v)
	}
	return out
}

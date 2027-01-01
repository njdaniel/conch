package schema

// The tables cmd/schema-ts reads to write the web client's wire types,
// web/src/schema/generated.ts, and the list of fixture families its test
// checks, generated.families.ts (issue #348). Everything else comes from the
// Go types themselves: field names from the json tags, and the values of a
// closed vocabulary from Vocabularies; TSVocabularyModes says which of those
// the client tolerates a value it does not know in. Run `go generate
// ./pkg/schema` after changing a table or a type listed in one;
// scripts/schema-ts-check.sh fails while the committed files are stale.

// TSType is a Go struct the web client uses, written as a TypeScript
// interface and a validator.
type TSType struct {
	// Value is a zero value of the struct.
	Value any
	// Name is the TypeScript name, when it is not the Go name: Error would
	// hide JavaScript's own.
	Name string
	// Family is the base name of the struct's golden fixtures in testdata:
	// <family>.json and every <family>-*.json. Empty for a struct that has
	// none of its own.
	Family string
	// Schema is the value every one of these documents carries in its schema
	// field. The generated type allows that value alone, so a document of
	// another schema or version is refused rather than read as this one.
	Schema string
	// Request says that a client sends the document and the server decodes it
	// strictly. A field of it whose type is a tolerant vocabulary (TSTolerant)
	// then takes the known values alone: a client keeps a value it does not
	// know in what it reads, and never sends one.
	Request bool
}

// TSUnion is a Go struct that stands for a union discriminated by one field:
// which other fields it has depends on that field's value. It is written as
// one TypeScript interface per variant and a validator that picks the variant
// by the tag.
type TSUnion struct {
	// Value is a zero value of the struct.
	Value any
	// Tag is the json name of the field that picks the variant. Its Go type
	// is a vocabulary, and every value of it must have a variant.
	Tag string
	// Variants maps each value of the tag to the json names of the fields
	// that variant has besides the tag; each is required in it. Every other
	// field of the struct must be in at least one variant.
	Variants map[string][]string
}

// TSConstant is a scalar of this package the web client must agree with the
// server on: a version string or a bound. It is written as
// `export const <Name> = <value>;` so a page cannot carry its own copy of a
// number the server enforces.
type TSConstant struct {
	// Name is the TypeScript name, in the SCREAMING_SNAKE_CASE of a TypeScript
	// constant.
	Name string
	// Value is the constant: a string or a signed integer.
	Value any
}

// TSConstants is every scalar the web client reads from this package. The
// emoji catalog version and the reaction bounds (issue #953): the browser
// refuses the same keys the server refuses, and cannot ship a catalog of
// another version than the server validates against without
// scripts/schema-ts-check.sh noticing.
var TSConstants = []TSConstant{
	{Name: "MAX_RECOVERY_INSTRUCTIONS_BYTES", Value: MaxRecoveryInstructionsBytes},
	// The permission audit view (issue #3253): its page bounds, the window
	// its activity counts cover, and the agents category's help.
	{Name: "DEFAULT_PERMISSION_AUDIT_LIMIT", Value: DefaultPermissionAuditLimit},
	{Name: "MAX_PERMISSION_AUDIT_LIMIT", Value: MaxPermissionAuditLimit},
	{Name: "PERMISSION_AUDIT_ACTIVITY_WINDOW_SECONDS", Value: PermissionAuditActivityWindowSeconds},
	{Name: "PERMISSION_AUDIT_AGENTS_HELP", Value: PermissionAuditAgentsHelp},
	// The temporary-room settings (issue #3258): the bounds of the grace
	// period the settings form asks for.
	{Name: "MIN_TEMPORARY_ROOM_GRACE_SECONDS", Value: MinTemporaryRoomGraceSeconds},
	{Name: "MAX_TEMPORARY_ROOM_GRACE_SECONDS", Value: MaxTemporaryRoomGraceSeconds},
	// Kept operator sign-ins (ADR-012 and its phone amendment): the
	// declarations a client sends with keep, and the bounds each gets, so a
	// form can say how long the sign-in lasts.
	{Name: "SIGN_IN_CLIENT_DESKTOP", Value: SignInClientDesktop},
	{Name: "SIGN_IN_CLIENT_ANDROID", Value: SignInClientAndroid},
	{Name: "KEPT_OPERATOR_SIGN_IN_HARD_SECONDS", Value: KeptOperatorSignInHardSeconds},
	{Name: "KEPT_OPERATOR_SIGN_IN_IDLE_SECONDS", Value: KeptOperatorSignInIdleSeconds},
	{Name: "KEPT_ANDROID_SIGN_IN_HARD_SECONDS", Value: KeptAndroidSignInHardSeconds},
	{Name: "KEPT_ANDROID_SIGN_IN_IDLE_SECONDS", Value: KeptAndroidSignInIdleSeconds},
	{Name: "EMOJI_VERSION", Value: EmojiVersion},
	{Name: "MAX_REACTION_KEY_BYTES", Value: MaxReactionKeyBytes},
	{Name: "MAX_REACTION_KEY_CODE_POINTS", Value: MaxReactionKeyCodePoints},
	{Name: "MAX_REACTION_BATCH_MESSAGES", Value: MaxReactionBatchMessages},
	{Name: "DEFAULT_REACTOR_LIMIT", Value: DefaultReactorLimit},
	{Name: "MAX_REACTOR_LIMIT", Value: MaxReactorLimit},
	// Message editing (issue #845): the page stops offering Edit when the
	// server would refuse it.
	{Name: "MESSAGE_EDIT_WINDOW_SECONDS", Value: MessageEditWindowSeconds},
	{Name: "MAX_MESSAGE_EDITS", Value: MaxMessageEdits},
	{Name: "MAX_POST_REQUEST_BYTES", Value: MaxPostRequestBytes},
	// A spoiler attachment (issue #1500): presentation only, no shape change.
	{Name: "SPOILER_FILE_PREFIX", Value: SpoilerFilePrefix},
	{Name: "MAX_FILE_NAME_BYTES", Value: MaxFileNameBytes},
	// Personal voice preferences (issue #2630): the page bounds its list and
	// its volumes by the numbers the server refuses at, and turns a volume
	// in percent into a gain by dividing by full volume.
	{Name: "MAX_VOICE_VOLUMES", Value: MaxVoiceVolumes},
	{Name: "MAX_VOICE_VOLUME_PERCENT", Value: MaxVoiceVolumePercent},
	// Profile badges (issue #3789): the page refuses the names the server's
	// form rules refuse, and says how many badges fit.
	{Name: "MAX_PROFILE_BADGES", Value: MaxProfileBadges},
	{Name: "MAX_PROFILE_BADGES_PER_PRINCIPAL", Value: MaxProfileBadgesPerPrincipal},
	{Name: "MAX_PROFILE_BADGE_NAME_LENGTH", Value: MaxProfileBadgeNameLength},
	{Name: "PROFILE_BADGE_NAME_PATTERN", Value: ProfileBadgeNamePattern},

	// The managed voice-helper control protocol, for the desktop owner's
	// supervisor (issue #948, Q10 of #770): the helper's command line, the
	// framing bounds, the owner's timers and the attach line's nonce. desktop/
	// imports them; the browser bundle does not.
	{Name: "VOICE_CONTROL_SUBCOMMAND", Value: VoiceControlSubcommand},
	{Name: "VOICE_CONTROL_MAX_LINE_BYTES", Value: VoiceControlMaxLineBytes},
	{Name: "VOICE_CONTROL_MAX_ID", Value: int64(VoiceControlMaxID)},
	{Name: "VOICE_CONTROL_MAX_IN_FLIGHT", Value: VoiceControlMaxInFlight},
	{Name: "VOICE_CONTROL_MAX_VERSIONS", Value: VoiceControlMaxVersions},
	{Name: "VOICE_CONTROL_MAX_HELPER_VERSION_BYTES", Value: VoiceControlMaxHelperVersionBytes},
	{Name: "VOICE_CONTROL_MAX_SERVER_BYTES", Value: VoiceControlMaxServerBytes},
	{Name: "VOICE_CONTROL_MAX_CHANNEL_BYTES", Value: VoiceControlMaxChannelBytes},
	{Name: "VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS", Value: VoiceControlMaxShareAudioStreams},
	{Name: "VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES", Value: VoiceControlMaxShareAudioWindowBytes},
	{Name: "VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES", Value: VoiceControlMaxShareAudioAppBytes},
	{Name: "VOICE_CONTROL_MAX_SHARE_AUDIO_APPS", Value: VoiceControlMaxShareAudioApps},
	{Name: "VOICE_CONTROL_MAX_SHARE_AUDIO_LABEL_BYTES", Value: VoiceControlMaxShareAudioLabelBytes},
	{Name: "VOICE_CONTROL_MAX_VOLUMES_PER_LINE", Value: VoiceControlMaxVolumesPerLine},
	{Name: "VOICE_CONTROL_MAX_RETRY_IN_MS", Value: VoiceControlMaxRetryInMS},
	{Name: "VOICE_CONTROL_V4_MIN_LEVEL_DB", Value: VoiceControlV4MinLevelDB},
	{Name: "VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS", Value: VoiceControlV4MaxLossBasisPoints},
	{Name: "VOICE_CONTROL_HELLO_TIMEOUT_MS", Value: VoiceControlHelloTimeoutMS},
	{Name: "VOICE_CONTROL_ACK_TIMEOUT_MS", Value: VoiceControlAckTimeoutMS},
	{Name: "VOICE_CONTROL_GATE_SHUT_MS", Value: VoiceControlGateShutMS},
	{Name: "VOICE_CONTROL_CAPTURE_STOP_MS", Value: VoiceControlCaptureStopMS},
	{Name: "VOICE_CONTROL_OWNER_LOSS_EXIT_MS", Value: VoiceControlOwnerLossExitMS},
	{Name: "VOICE_CONTROL_LEAVE_EXIT_MS", Value: VoiceControlLeaveExitMS},
	{Name: "VOICE_CONTROL_STOP_TERM_AFTER_MS", Value: VoiceControlStopTermAfterMS},
	{Name: "VOICE_CONTROL_STOP_KILL_AFTER_MS", Value: VoiceControlStopKillAfterMS},
	{Name: "VOICE_CONTROL_DEVICE_DEFAULT", Value: VoiceControlDeviceDefault},
	{Name: "VOICE_DEVICES_MAX_NAME_BYTES", Value: VoiceDevicesMaxNameBytes},
	{Name: "VOICE_DEVICES_MAX_BYTES", Value: VoiceDevicesMaxBytes},
	{Name: "VOICE_CONTROL_PIPE_FLAG", Value: VoiceControlPipeFlag},
	{Name: "VOICE_CONTROL_PIPE_NONCE_ENV", Value: VoiceControlPipeNonceEnv},
	{Name: "VOICE_CONTROL_PIPE_NONCE_BYTES", Value: VoiceControlPipeNonceBytes},
	{Name: "VOICE_CONTROL_PIPE_NONCE_CHARS", Value: VoiceControlPipeNonceChars},

	// The community model (ADR-013, issue #978): the authors route's batch
	// size, and the default expiry the link form shows when none is typed.
	{Name: "MAX_CHANNEL_AUTHOR_IDS", Value: MaxChannelAuthorIDs},
	// The channel topic (issue #1503): the page bounds its control by the
	// number the server refuses at.
	{Name: "MAX_CHANNEL_TOPIC_LENGTH", Value: MaxChannelTopicLength},
	{Name: "DEFAULT_MEMBER_LINK_EXPIRY_SECONDS", Value: DefaultMemberLinkExpirySeconds},

	// AI administrators (issue #1326): the bounds of an agent's admin
	// settings, so the console's form refuses what the server refuses, and
	// the reason cap the approval card explains.
	{Name: "DEFAULT_ADMIN_APPROVAL_TTL_SECONDS", Value: DefaultAdminApprovalTTLSeconds},
	{Name: "MIN_ADMIN_APPROVAL_TTL_SECONDS", Value: MinAdminApprovalTTLSeconds},
	{Name: "MAX_ADMIN_APPROVAL_TTL_SECONDS", Value: MaxAdminApprovalTTLSeconds},
	{Name: "DEFAULT_ADMIN_RUN_WINDOW_SECONDS", Value: DefaultAdminRunWindowSeconds},
	{Name: "MIN_ADMIN_RUN_WINDOW_SECONDS", Value: MinAdminRunWindowSeconds},
	{Name: "MAX_ADMIN_RUN_WINDOW_SECONDS", Value: MaxAdminRunWindowSeconds},
	{Name: "DEFAULT_ADMIN_QUORUM", Value: DefaultAdminQuorum},
	{Name: "DEFAULT_ADMIN_MAX_PENDING", Value: DefaultAdminMaxPending},
	{Name: "MAX_ADMIN_MAX_PENDING", Value: MaxAdminMaxPending},
	{Name: "MAX_ADMIN_REASON_CHARS", Value: MaxAdminReasonChars},

	// Local direct messages (issue #2016, ADR-017): the page
	// and nonce bounds a client must not exceed.
	{Name: "DEFAULT_DM_PAGE_SIZE", Value: DefaultDMPageSize},
	{Name: "MAX_DM_PAGE_SIZE", Value: MaxDMPageSize},
	{Name: "MAX_DM_CONVERSATIONS_PAGE", Value: MaxDMConversationsPage},
	{Name: "MAX_DM_SNAPSHOT_CONVERSATIONS", Value: MaxDMSnapshotConversations},
	{Name: "MAX_DM_CLIENT_NONCE_BYTES", Value: MaxDMClientNonceBytes},
	{Name: "DM_CLIENT_NONCE_WINDOW_SECONDS", Value: DMClientNonceWindowSeconds},
	{Name: "MAX_DM_CURSOR_BYTES", Value: MaxDMCursorBytes},

	// Private calls (issue #2029, DRAFT pending ADR-017): the timings a call
	// screen may show, and the bounds a client must not exceed.
	{Name: "PRIVATE_CALL_RING_SECONDS", Value: PrivateCallRingSeconds},
	{Name: "PRIVATE_CALL_JOIN_SECONDS", Value: PrivateCallJoinSeconds},
	{Name: "PRIVATE_CALL_RECONNECT_GRACE_SECONDS", Value: PrivateCallReconnectGraceSeconds},
	{Name: "PRIVATE_CALL_ACTION_WINDOW_SECONDS", Value: PrivateCallActionWindowSeconds},
	{Name: "MIN_PRIVATE_CALL_ID_BYTES", Value: MinPrivateCallIDBytes},
	{Name: "MAX_PRIVATE_CALL_ID_BYTES", Value: MaxPrivateCallIDBytes},
	{Name: "MAX_PRIVATE_CALL_ACTION_ID_BYTES", Value: MaxPrivateCallActionIDBytes},
	{Name: "MAX_PRIVATE_CALL_HISTORY_PAGE", Value: MaxPrivateCallHistoryPage},

	// Avatars (issue #974, docs/design/avatars.md): the page refuses an
	// upload the server would refuse, before the round trip, and knows the
	// size and type of what it fetches.
	{Name: "MAX_AVATAR_UPLOAD_BYTES", Value: MaxAvatarUploadBytes},
	{Name: "MAX_AVATAR_SOURCE_AXIS", Value: MaxAvatarSourceAxis},
	{Name: "MAX_AVATAR_SOURCE_PIXELS", Value: MaxAvatarSourcePixels},
	{Name: "AVATAR_SIZE", Value: AvatarSize},
	{Name: "AVATAR_MEDIA_TYPE", Value: AvatarMediaType},

	// Chat message translation (issue #2835, docs/design/chat-translation.md
	// §3, §4.5, §7): the batch bound, the auto-mode thresholds every client
	// explains its states by, the re-request timing, and the forms of a
	// request id and a language tag.
	{Name: "MAX_TRANSLATE_BATCH", Value: MaxTranslateBatch},
	{Name: "TRANSLATION_AUTO_MIN_CONFIDENCE", Value: TranslationAutoMinConfidence},
	{Name: "TRANSLATION_AUTO_MIN_LETTERS", Value: TranslationAutoMinLetters},
	{Name: "TRANSLATION_AUTO_MAX_ATTEMPTS", Value: TranslationAutoMaxAttempts},
	{Name: "TRANSLATION_RECOVERY_WINDOW_SECONDS", Value: TranslationRecoveryWindowSeconds},
	{Name: "TRANSLATION_REREQUEST_MIN_MS", Value: TranslationRerequestMinMS},
	{Name: "TRANSLATION_REREQUEST_MAX_MS", Value: TranslationRerequestMaxMS},
	{Name: "MAX_TRANSLATION_RETRY_AFTER_MS", Value: int64(MaxTranslationRetryAfterMS)},
	{Name: "MAX_TRANSLATION_REQUEST_ID_BYTES", Value: MaxTranslationRequestIDBytes},
	{Name: "TRANSLATION_REQUEST_ID_PATTERN", Value: TranslationRequestIDPattern},
	{Name: "MAX_TRANSLATION_NEVER_TRANSLATE", Value: MaxTranslationNeverTranslate},
	{Name: "LANGUAGE_TAG_PATTERN", Value: LanguageTagPattern},

	// Server chatbots (issue #2924, docs/design/server-chatbots.md §2.1,
	// §2.5): the profile form's bounds and defaults, and the channel
	// policy's opt-in bound.
	{Name: "MAX_BOT_PERSONA_LENGTH", Value: MaxBotPersonaLength},
	{Name: "MAX_BOT_RETENTION_LENGTH", Value: MaxBotRetentionLength},
	{Name: "MAX_BOT_MODEL_LENGTH", Value: MaxBotModelLength},
	{Name: "MAX_BOT_CONTEXT_MESSAGES", Value: MaxBotContextMessages},
	{Name: "DEFAULT_BOT_CONTEXT_MESSAGES", Value: DefaultBotContextMessages},
	{Name: "DEFAULT_BOT_CONTEXT_MAX_AGE_SECONDS", Value: DefaultBotContextMaxAgeSeconds},
	{Name: "MAX_BOT_CONTEXT_MAX_AGE_SECONDS", Value: MaxBotContextMaxAgeSeconds},
	{Name: "MAX_CHANNEL_BOT_OPT_INS", Value: MaxChannelBotOptIns},

	// Signed desktop updates (ADR-022, issue #2972, design §3.2 and §3.4):
	// the caps the desktop verifier (#2902) refuses at before it verifies or
	// parses anything, and the signing domain. desktop/ imports them; the
	// browser bundle does not.
	{Name: "UPDATE_FEED_VERSION", Value: UpdateFeedVersion},
	{Name: "UPDATE_FEED_MAX_BYTES", Value: UpdateFeedMaxBytes},
	{Name: "UPDATE_FEED_MAX_RELEASES", Value: UpdateFeedMaxReleases},
	{Name: "UPDATE_FEED_MAX_SERVERS", Value: UpdateFeedMaxServers},
	{Name: "UPDATE_ASSET_MAX_BYTES", Value: UpdateAssetMaxBytes},
	{Name: "UPDATE_FEED_SIGNING_DOMAIN", Value: UpdateFeedSigningDomain},
	{Name: "UPDATE_FEED_SIGNATURES_VERSION", Value: UpdateFeedSignaturesVersion},
	{Name: "UPDATE_FEED_SIGNATURES_MAX_BYTES", Value: UpdateFeedSignaturesMaxBytes},
	{Name: "UPDATE_FEED_MAX_SIGNATURES", Value: UpdateFeedMaxSignatures},
	{Name: "UPDATE_KEY_ID_BYTES", Value: UpdateKeyIDBytes},
}

// TSTypes is every struct the web client reads or sends, and the refusal
// body. A struct a listed one contains must be listed too, here or in
// TSUnions.
var TSTypes = []TSType{
	// The caller, and the channels it can see.
	{Value: WhoAmIResponseV1{}, Family: "whoami-response-v1"},
	{Value: WhoAmICapabilitiesV1{}},
	{Value: ChannelV0{}, Family: "channel-v0"},
	{Value: ListChannelsResponse{}, Family: "list-channels-response"},
	// An operator creates a channel from the browser (issue #695).
	{Value: CreateChannelRequest{}, Family: "create-channel-request-v0"},
	{Value: CreateChannelResponse{}, Family: "create-channel-response-v0"},
	// An operator renames one (issue #727); the events socket says so to
	// every open page of it.
	{Value: RenameChannelRequestV1{}, Family: "rename-channel-request-v1"},
	{Value: RenameChannelResponseV1{}, Family: "rename-channel-response-v1"},
	{Value: ChannelDocV1{}, Family: "channel-v1", Schema: ChannelSchemaV1},
	{Value: SetChannelTopicRequestV1{}, Family: "set-channel-topic-request-v1"},
	{Value: SetChannelTopicResponseV1{}, Family: "set-channel-topic-response-v1"},
	{Value: ChannelMemberV1{}, Family: "channel-member-v1"},
	{Value: ListChannelMembersResponseV1{}, Family: "list-channel-members-response-v1"},
	{Value: ChannelMembersV1{}, Family: "channel-members-v1", Schema: ChannelMembersSchemaV1},
	{Value: PutChannelMemberRequestV1{}, Family: "put-channel-member-request-v1"},
	{Value: AddChannelMemberRequestV1{}, Family: "add-channel-member-request-v1"},
	// The channel's ban list (issue #849, docs/design/moderation.md §6).
	{Value: ChannelBanV1{}, Family: "channel-ban-v1"},
	{Value: ListChannelBansResponseV1{}, Family: "list-channel-bans-response-v1"},
	// The channel's voice mutes (issue #3606, moderation.md §12.6).
	{Value: ChannelVoiceMuteV1{}, Family: "channel-voice-mute-v1"},
	{Value: ListChannelVoiceMutesResponseV1{}, Family: "list-channel-voice-mutes-response-v1"},

	// Messages, and the ticket that opens the socket that streams them.
	{Value: Payload{}},
	{Value: MessageV2{}, Family: "message-v2", Schema: MessageSchemaV2},
	{Value: PostMessageRequestV2{}, Family: "post-message-request-v2"},
	{Value: PostMessageResponseV2{}, Family: "post-message-response-v2"},
	{Value: ListMessagesResponseV2{}, Family: "list-messages-response-v2"},
	{Value: SearchMessagesResponseV2{}, Family: "search-messages-response-v2"},
	{Value: WSTicketV1{}, Family: "ws-ticket-v1"},
	// The author edits their own recent text (issue #845); the events socket
	// says so with a frame of its own.
	{Value: EditMessageRequestV1{}, Family: "edit-message-request-v1"},
	{Value: EditMessageResponseV1{}, Family: "edit-message-response-v1"},
	{Value: MessageRevisionV1{}, Family: "message-revision-v1"},
	{Value: ListMessageRevisionsResponseV1{}, Family: "list-message-revisions-response-v1"},
	{Value: MessageEditedV1{}, Family: "message-edited-v1", Schema: MessageEditedSchemaV1},
	// A moderator removes a message (issue #849); the events socket says so
	// with a frame of its own, carrying the tombstone.
	{Value: MessageRemovedV1{}, Family: "message-removed-v1", Schema: MessageRemovedSchemaV1},

	// An approval, as a message carries it in its payload.
	{Value: Option{}, Family: "approval-option-v1"},
	{Value: ApprovalV1{}, Family: "conch-approval-v1"},
	// Deciding an admin-action approval from its card (issue #1334).
	{Value: CastDecisionRequestV1{}, Family: "cast-decision-request-v1"},
	// The open approvals, which the conversation reads to draw an AI
	// administrator's request as a card (issue #1334).
	{Value: ListApprovalsResponseV1{}, Family: "list-approvals-response-v1"},
	// One approval by id with its resolution once terminal, which the
	// conversation reads to draw a decided card from the server's record
	// (issue #2688). No wire change: the Go types and fixtures already exist.
	{Value: Decision{}, Family: "approval-decision-v1"},
	{Value: ApprovalResolutionV1{}, Family: "approval-resolution-v1"},
	{Value: GetApprovalResponseV1{}, Family: "get-approval-response-v1"},

	// Files (issue #23): the metadata the upload and metadata routes answer,
	// and the payload a message attaches them with (issue #762).
	{Value: FileV1{}, Family: "file-v1", Schema: FileSchemaV1},
	{Value: FileAttachmentV1{}, Family: "file-attachment-v1"},

	// Nets.
	{Value: NetMember{}},
	{Value: NetV1{}, Family: "net-v1"},
	{Value: ListNetsResponseV1{}, Family: "list-nets-response-v1"},

	// Agent presence: sessions, runs, activity and interventions.
	{Value: SessionV1{}, Family: "session-v1", Schema: SessionSchemaV1},
	{Value: SessionRosterV1{}, Family: "session-roster-v1", Schema: SessionRosterSchemaV1},
	{Value: HeartbeatV1{}, Family: "heartbeat-v1", Schema: HeartbeatSchemaV1},
	{Value: CreateSessionRequestV1{}, Family: "create-session-request-v1"},
	{Value: RunV1{}, Family: "run-v1", Schema: RunSchemaV1},
	{Value: ListRunsResponseV1{}, Family: "list-runs-response-v1"},
	{Value: AgentActivityV1{}, Family: "agent-activity-v1", Schema: AgentActivitySchemaV1},
	{Value: ListActivityResponseV1{}, Family: "list-activity-response-v1"},
	{Value: InterventionV1{}, Family: "intervention-v1", Schema: InterventionSchemaV1},
	{Value: CreateInterventionRequestV1{}, Family: "create-intervention-request-v1"},
	{Value: ListInterventionsResponseV1{}, Family: "list-interventions-response-v1"},

	// Read state: the person's mark in each channel and the unread counts.
	{Value: ReadStateV1{}, Family: "read-state-v1", Schema: ReadStateSchemaV1},
	{Value: MarkReadRequestV1{}, Family: "mark-read-request-v1"},
	{Value: ListReadStateResponseV1{}, Family: "list-read-state-response-v1"},
	// The channel-list signal (issue #1027): re-read GET /v1/channels.
	{Value: ChannelsChangedV1{}, Family: "channels-changed-v1", Schema: ChannelsChangedSchemaV1},

	// Browser voice (issue #442): the session that admits the page to a room,
	// the presence snapshot its socket streams, and the transmit report.
	{Value: VoiceRoomGrant{}},
	// The request's optional body names the join it is for (issue #3879).
	{Value: VoiceSessionRequestV1{}, Family: "voice-session-request-v1"},
	{Value: VoiceSessionResponseV1{}, Family: "voice-session-response-v1"},
	// The quality a sharer declared (issue #1483, design §3.2): on their
	// participant in presence, in the claim's body and in its answer.
	{Value: VoiceShareQuality{}},
	{Value: VoiceParticipant{}},
	{Value: VoicePresenceRoom{}},
	// Why the reader's own share ended (issue #487), in their presence alone.
	{Value: VoiceShareEnded{}},
	// Why the reader's own camera ended (ADR-015, issue #1238), likewise.
	{Value: VoiceCameraEnded{}},
	{Value: VoicePresenceV1{}, Family: "voice-presence-v1", Schema: VoicePresenceSchemaV1},
	// Presence v2 (issue #1483, design §2.2): v1 without the one-share rule,
	// which the page asks for with ?schema=conch.voice_presence.v2. Its
	// participant carries the share's start and quality; v1's is closed and
	// gains nothing (object() refuses an unknown key).
	{Value: VoiceParticipantV2{}},
	{Value: VoicePresenceRoomV2{}},
	{Value: VoicePresenceV2{}, Family: "voice-presence-v2", Schema: VoicePresenceSchemaV2},
	{Value: VoiceShareQualityV3{}},
	{Value: VoiceParticipantV3{}},
	{Value: VoicePresenceRoomV3{}},
	{Value: VoicePresenceV3{}, Family: "voice-presence-v3", Schema: VoicePresenceSchemaV3},
	{Value: VoiceTransmitReportV1{}, Family: "voice-transmit-report-v1"},
	{Value: VoicePresenceStateV1{}, Family: "voice-presence-state-v1"},
	// Companion and viewer participants (issue #933).
	{Value: VoiceCompanionRequestV1{}, Family: "voice-companion-request-v1"},
	{Value: VoiceCompanionResponseV1{}, Family: "voice-companion-response-v1"},
	// The companion's share audio (issue #898): the holder's consent, by
	// scope, and the answer naming the share it belongs to.
	{Value: VoiceCompanionAudioRequestV1{}, Family: "voice-companion-audio-request-v1"},
	{Value: VoiceCompanionAudioV1{}, Family: "voice-companion-audio-v1"},
	// Screen share (issue #443): the claim the page is given when it may
	// share. Presence says who shares (VoiceParticipant above). The claim's
	// optional body declares the quality (issue #1483, design §3.1), and a
	// claim that declared one is answered with the v2 claim, which echoes it.
	{Value: VoiceShareRequestV1{}, Family: "voice-share-request-v1"},
	{Value: VoiceShareV1{}, Family: "voice-share-v1"},
	{Value: VoiceShareV2{}, Family: "voice-share-v2"},
	{Value: VoiceShareRequestV2{}, Family: "voice-share-request-v2"},
	{Value: VoiceShareV3{}, Family: "voice-share-v3"},
	// The camera claim (ADR-015, issue #1238): the page may publish a camera
	// while conchd holds it. Presence says who has one (VoiceParticipant).
	{Value: VoiceCameraV1{}, Family: "voice-camera-v1"},
	// Voice occupancy (issue #596): how many are in each channel's voice,
	// streamed on a socket of its own so the channel list can show it.
	{Value: VoiceChannelOccupancy{}},
	{Value: VoiceOccupancyV1{}, Family: "voice-occupancy-v1", Schema: VoiceOccupancySchemaV1},
	// Personal voice preferences (issue #2630): how loud each other
	// participant plays for the caller, zero being a mute; the body of GET
	// and PUT /v1/voice/preferences.
	{Value: VoiceVolumeV1{}},
	{Value: VoicePreferencesV1{}, Family: "voice-preferences-v1"},
	// The managed voice-helper control protocol (issue #948, Q10 of #770):
	// what the desktop owner writes to conch-voice and reads back, v1 to v3,
	// and the attach line of its events endpoint. Their fixtures are in
	// testdata/voice-control*/, a directory per version, so the rows name no
	// family; desktop/tests/unit/voice-protocol.test.ts checks every one of
	// them against these validators. The browser bundle does not import them.
	{Value: VoiceControlStartV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlSetMuteV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlSetDeafenV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlGetStateV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlLeaveV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlHelloV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlAckV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlStateV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlProtocolErrorV1{}, Schema: VoiceControlSchemaV1},
	{Value: VoiceControlStartV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlSetMuteV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlSetDeafenV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlGetStateV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlLeaveV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlSetDevicesV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlSetTalkModeV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlAckV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlStateV2{}, Schema: VoiceControlSchemaV2},
	{Value: VoiceControlProtocolErrorV2{}, Schema: VoiceControlSchemaV2},
	// v3 (issue #1851, docs/design/linux-share-audio.md §7): v2 and the
	// sound of a screen share. Its fixtures are in testdata/voice-control-v3/.
	{Value: VoiceControlStartV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetMuteV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetDeafenV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlGetStateV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlLeaveV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetDevicesV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetTalkModeV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetShareAudioV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlSetShareAudioMuteV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlAckV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlShareAudioStreamV3{}},
	{Value: VoiceControlStateV3{}, Schema: VoiceControlSchemaV3},
	{Value: VoiceControlProtocolErrorV3{}, Schema: VoiceControlSchemaV3},
	// v4 (issues #2039 and #2085): a start that names a channel or a private
	// call, microphone diagnostics and call quality. Its fixtures are in
	// testdata/voice-control-v4/.
	{Value: VoiceControlStartV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetMuteV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetDeafenV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlGetStateV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlLeaveV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetDevicesV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetTalkModeV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetShareAudioV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetShareAudioMuteV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlSetDiagnosticsV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlGetCallQualityV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlAckV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlProcessingV4{}},
	{Value: VoiceControlStateV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlProtocolErrorV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlLevelsV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlGateEventV4{}, Schema: VoiceControlSchemaV4},
	{Value: VoiceControlCallQualityV4{}, Schema: VoiceControlSchemaV4},
	// v5 (issue #2557, docs/design/linux-share-audio.md §19): v4 with the
	// share's sound matched to the picked window or chosen by the person.
	// Every other v5 message is v4's under v5's name. Its fixtures are in
	// testdata/voice-control-v5/.
	{Value: VoiceControlSetShareAudioV5{}, Schema: VoiceControlSchemaV5},
	{Value: VoiceControlStateV5{}, Schema: VoiceControlSchemaV5},
	// v6 (issue #3576): v5 and set_volumes, how loud each person's voice is
	// played. Every other v6 message is v5's under v6's name. Its fixtures are
	// in testdata/voice-control-v6/.
	{Value: VoiceControlVolumeV6{}},
	{Value: VoiceControlSetVolumesV6{}, Schema: VoiceControlSchemaV6},
	{Value: VoiceControlPipeAttachedV1{}, Schema: VoiceControlPipeSchemaV1},
	// The device list `conch-voice devices --json` writes (issue #1378, D3-7
	// of #771): the desktop owner reads it from a one-shot run. Its fixtures
	// are in testdata/voice-devices/, so the rows name no family;
	// desktop/tests/unit/voice-oneshot.test.ts checks every one of them and
	// every case of cases.json against this validator.
	{Value: VoiceDevice{}},
	{Value: VoiceDevicesV1{}, Schema: VoiceDevicesSchemaV1},
	{Value: MuteKeyEventV1{}, Schema: MuteKeyEventSchemaV1, Family: "mute-key-event-v1"},
	// Invites: the way in (ADR-008 §4). The code is in the create response
	// alone; the new principal is in the redeem response.
	{Value: PrincipalV0{}, Family: "principal-v0"},
	{Value: CredentialV1{}, Family: "credential-v1"},
	{Value: InviteChannelV1{}},
	{Value: InviteV1{}, Family: "invite-v1"},
	{Value: CreateInviteRequestV1{}, Family: "create-invite-request-v1"},
	{Value: CreateInviteResponseV1{}, Family: "create-invite-response-v1"},
	{Value: InvitePreviewRequestV1{}, Family: "invite-preview-request-v1"},
	{Value: InvitePreviewV1{}, Family: "invite-preview-v1"},
	{Value: RedeemInviteRequestV1{}, Family: "redeem-invite-request-v1"},
	{Value: RedeemInviteResponseV1{}, Family: "redeem-invite-response-v1"},
	{Value: ListInvitesResponseV1{}, Family: "list-invites-response-v1"},
	// Operator administration of invites (issue #438).
	{Value: InviteJoinerV1{}},
	{Value: InviteJoinersResponseV1{}, Family: "invite-joiners-response-v1"},
	{Value: DisableJoinersRequestV1{}, Family: "disable-joiners-request-v1"},
	{Value: DisableJoinersResponseV1{}, Family: "disable-joiners-response-v1"},
	{Value: DisableInviteesRequestV1{}, Family: "disable-invitees-request-v1"},
	{Value: InvitePermissionRequestV1{}, Family: "invite-permission-request-v1"},
	{Value: InviteSettingsV1{}, Family: "invite-settings-v1"},
	// Sign-in links (issue #493): the landing page of a link an operator made
	// asks whose account it opens, then uses it. The page never makes one.
	{Value: SignInLinkPreviewRequestV1{}, Family: "sign-in-link-preview-request-v1"},
	{Value: SignInLinkPreviewV1{}, Family: "sign-in-link-preview-v1"},
	{Value: RedeemSignInLinkRequestV1{}, Family: "redeem-sign-in-link-request-v1"},
	{Value: RedeemSignInLinkResponseV1{}, Family: "redeem-sign-in-link-response-v1"},
	// How the browser suite's operator makes one, as `conch admin principal
	// sign-in-link` does.
	{Value: SignInLinkV1{}, Family: "sign-in-link-v1"},
	{Value: CreateSignInLinkRequestV1{}, Family: "create-sign-in-link-request-v1"},
	{Value: CreateSignInLinkResponseV1{}, Family: "create-sign-in-link-response-v1"},
	// Signing out everywhere (issue #439): the page revokes every credential
	// of its own principal. Signing out of one credential has no body.
	{Value: RevokeAllCredentialsResponseV1{}, Family: "revoke-all-credentials-response-v1"},
	// Your sign-ins (issue #496): the page lists the person's own live
	// credentials and ends one by id. Ending one has no body.
	{Value: OwnCredentialV1{}, Family: "own-credential-v1"},
	{Value: ListOwnCredentialsResponseV1{}, Family: "list-own-credentials-response-v1"},
	// How the browser suite's operator sets up a person of its own to sign
	// out everywhere (issue #439). The page itself never sends these.
	{Value: CreatePrincipalRequest{}, Family: "create-principal-request-v0"},
	{Value: CreatePrincipalResponse{}, Family: "create-principal-response-v0"},
	{Value: CreateCredentialRequestV1{}, Family: "create-credential-request-v1"},
	{Value: RenewCredentialRequestV1{}, Family: "renew-credential-request-v1"},
	{Value: CreateCredentialResponseV1{}, Family: "create-credential-response-v1"},
	// Binding a hook to a person (POST /v1/hooks), which the console's member
	// menu does as acting as that person (issue #1020).
	{Value: CreateHookRequest{}, Family: "create-hook-request-v1"},
	{Value: CreateHookResponse{}, Family: "create-hook-response-v1"},
	// Changing your name (issue #441).
	{Value: RenamePrincipalRequestV1{}, Family: "rename-principal-request-v1"},
	{Value: RenamePrincipalResponseV1{}, Family: "rename-principal-response-v1"},
	// Operator administration of principals (issue #445): the list, and
	// hiding one or many.
	{Value: UploadStorageV1{}},
	{Value: PrincipalAdminV1{}, Family: "principal-admin-v1"},
	{Value: ListPrincipalsResponseV1{}, Family: "list-principals-response-v1"},
	{Value: HidePrincipalResponseV1{}, Family: "hide-principal-response-v1"},
	{Value: HidePrincipalsRequestV1{}, Family: "hide-principals-request-v1"},
	{Value: HiddenPrincipalV1{}},
	{Value: HidePrincipalsResponseV1{}, Family: "hide-principals-response-v1"},
	{Value: RoleChangeRequestV1{}, Family: "role-change-request-v1"},
	{Value: RoleChangeResponseV1{}, Family: "role-change-response-v1"},

	// Temporary guests and joining (ADR-009, issue #704): the front door,
	// a visit and how it is rendered, conversion, and the operator's
	// policy and guest list.
	{Value: GuestAttributionV1{}, Family: "guest-attribution-v1"},
	{Value: GuestV1{}, Family: "guest-v1"},
	{Value: GuestAdminV1{}, Family: "guest-admin-v1"},
	{Value: ListGuestsResponseV1{}, Family: "list-guests-response-v1"},
	{Value: EndGuestResponseV1{}, Family: "end-guest-response-v1"},
	{Value: EndVisitResponseV1{}, Family: "end-visit-response-v1"},
	{Value: EndGuestsRequestV1{}, Family: "end-guests-request-v1"},
	{Value: GuestRefV1{}},
	{Value: EndGuestsResponseV1{}, Family: "end-guests-response-v1"},
	{Value: JoinOptionsV1{}},
	{Value: JoinInfoV1{}, Family: "join-info-v1"},
	{Value: JoinSettingsV1{}, Family: "join-settings-v1"},
	{Value: PutJoinSettingsRequestV1{}, Family: "put-join-settings-request-v1"},
	{Value: JoinSettingsResponseV1{}, Family: "join-settings-response-v1"},
	{Value: JoinGuestRequestV1{}, Family: "join-guest-request-v1"},
	{Value: JoinGuestResponseV1{}, Family: "join-guest-response-v1"},
	{Value: JoinAccountRequestV1{}, Family: "join-account-request-v1"},
	{Value: JoinAccountResponseV1{}, Family: "join-account-response-v1"},
	{Value: ConvertGuestRequestV1{}, Family: "convert-guest-request-v1"},
	{Value: ConvertGuestResponseV1{}, Family: "convert-guest-response-v1"},
	{Value: CreateConversionPermitRequestV1{}, Family: "create-conversion-permit-request-v1"},
	// Invites that admit guests, and account redemption with a password.
	{Value: RedeemInviteRequestV2{}, Family: "redeem-invite-request-v2"},
	{Value: RedeemInviteGuestRequestV1{}, Family: "redeem-invite-guest-request-v1"},

	// Passwords and sign-in (ADR-009 §5–6, issue #704): sign-in and its
	// TOTP step, setting, changing and resetting a password,
	// re-authentication, TOTP enrolment, the setup token, and the
	// member's own device links.
	{Value: LoginRequestV1{}, Family: "login-request-v1"},
	{Value: TOTPLoginRequestV1{}, Family: "totp-login-request-v1"},
	{Value: SetPasswordRequestV1{}, Family: "set-password-request-v1"},
	{Value: ChangePasswordRequestV1{}, Family: "change-password-request-v1"},
	{Value: ResetPasswordRequestV1{}, Family: "reset-password-request-v1"},
	{Value: PasswordUpdatedResponseV1{}, Family: "password-updated-response-v1"},
	{Value: ReauthRequestV1{}, Family: "reauth-request-v1"},
	{Value: ReauthResponseV1{}, Family: "reauth-response-v1"},
	{Value: AuthStateV1{}, Family: "auth-state-v1"},
	{Value: TOTPEnrollmentV1{}, Family: "totp-enrollment-v1"},
	{Value: ConfirmTOTPRequestV1{}, Family: "confirm-totp-request-v1"},
	{Value: RemoveTOTPRequestV1{}, Family: "remove-totp-request-v1"},
	{Value: RemoveTOTPResponseV1{}, Family: "remove-totp-response-v1"},
	{Value: RedeemSetupTokenRequestV1{}, Family: "redeem-setup-token-request-v1"},
	{Value: RedeemSetupTokenResponseV1{}, Family: "redeem-setup-token-response-v1"},
	{Value: CreateDeviceLinkRequestV1{}, Family: "create-device-link-request-v1"},
	{Value: ListOwnSignInLinksResponseV1{}, Family: "list-own-sign-in-links-response-v1"},
	// Account notices (issue #2042): the member's own, dismissible.
	{Value: AccountNoticeV1{}, Family: "account-notice-v1"},
	{Value: ListAccountNoticesResponseV1{}, Family: "list-account-notices-response-v1"},
	{Value: RequestPasswordRecoveryV1{}, Family: "request-password-recovery-v1"},
	{Value: RequestPasswordRecoveryResponseV1{}, Family: "request-password-recovery-response-v1"},
	{Value: RecoveryInstructionsV1{}, Family: "recovery-instructions-v1"},
	{Value: PutRecoveryInstructionsRequestV1{}, Family: "put-recovery-instructions-request-v1"},
	{Value: RecoveryRequestV1{}, Family: "recovery-request-v1"},
	{Value: RecoveryResetHandoffV1{}, Family: "recovery-reset-handoff-v1"},
	{Value: RecoveryCodeSetV1{}, Family: "recovery-code-set-v1"},
	{Value: RecoveryCodeStatusV1{}, Family: "recovery-code-status-v1"},
	{Value: RedeemRecoveryCodeRequestV1{}, Family: "redeem-recovery-code-request-v1"},
	{Value: ListRecoveryRequestsResponseV1{}, Family: "list-recovery-requests-response-v1"},

	// Passkeys (ADR-025 decision 9, docs/design/passkeys.md §9, issue
	// #3083): Your passkeys, the WebAuthn options and credentials in their
	// JSON forms, beginning and finishing a ceremony, the second-factor
	// and recovery-reset steps, the desktop hand-off, and what a password
	// change or sign-out everywhere removed.
	{Value: PasskeyV1{}, Family: "passkey-v1"},
	{Value: ListPasskeysResponseV1{}, Family: "list-passkeys-response-v1"},
	{Value: RenamePasskeyRequestV1{}, Family: "rename-passkey-request-v1"},
	{Value: PasskeyRelyingPartyV1{}},
	{Value: PasskeyUserV1{}},
	{Value: PasskeyCredentialParameterV1{}},
	{Value: PasskeyCredentialDescriptorV1{}},
	{Value: PasskeyAuthenticatorSelectionV1{}},
	{Value: PasskeyCreationOptionsV1{}, Family: "passkey-creation-options-v1"},
	{Value: PasskeyRequestOptionsV1{}, Family: "passkey-request-options-v1"},
	{Value: PasskeyAttestationResponseV1{}},
	{Value: PasskeyRegistrationV1{}, Family: "passkey-registration-v1"},
	{Value: PasskeyAssertionResponseV1{}},
	{Value: PasskeyAssertionV1{}, Family: "passkey-assertion-v1"},
	{Value: BeginPasskeyResponseV1{}, Family: "begin-passkey-response-v1"},
	{Value: FinishPasskeyRegistrationRequestV1{}, Family: "finish-passkey-registration-request-v1"},
	{Value: PasskeyLoginRequestV1{}, Family: "passkey-login-request-v1"},
	{Value: PasskeySecondFactorRequestV1{}, Family: "passkey-second-factor-request-v1"},
	{Value: FinishRecoveryCodeResetRequestV1{}, Family: "finish-recovery-code-reset-request-v1"},
	{Value: PasskeyHandoffRequestV1{}, Family: "passkey-handoff-request-v1"},
	{Value: PasskeyHandoffV1{}, Family: "passkey-handoff-v1"},
	{Value: RedeemPasskeyHandoffRequestV1{}, Family: "redeem-passkey-handoff-request-v1"},
	{Value: BeginPasskeyHandoffCeremonyRequestV1{}, Family: "begin-passkey-handoff-ceremony-request-v1"},
	{Value: BeginPasskeyHandoffCeremonyResponseV1{}, Family: "begin-passkey-handoff-ceremony-response-v1"},
	{Value: FinishPasskeyHandoffCeremonyRequestV1{}, Family: "finish-passkey-handoff-ceremony-request-v1"},
	{Value: FinishPasskeyHandoffCeremonyResponseV1{}, Family: "finish-passkey-handoff-ceremony-response-v1"},
	{Value: PasskeysRemovedV1{}, Family: "passkeys-removed-v1"},
	{Value: RevokeAllCredentialsRequestV1{}, Family: "revoke-all-credentials-request-v1"},

	// The server's health, which carries its version (the sign-in page shows
	// it). Not a versioned payload, so it has no fixture family.
	{Value: Health{}},

	// Reporting a problem (issue #446): what the page sends, and the id it
	// gets back; and, for operators (issue #1029), the list, one report as
	// read, and marking one filed.
	{Value: ProblemReportClientV1{}},
	{Value: DiagnosticEventV1{}},
	{Value: CreateProblemReportRequestV1{}, Family: "create-problem-report-request-v1"},
	{Value: CreateProblemReportResponseV1{}, Family: "create-problem-report-response-v1"},
	{Value: ServerRequestTraceV1{}},
	{Value: ServerSocketCloseV1{}},
	{Value: ProblemReportServerV1{}},
	{Value: ProblemReportRedactionV1{}},
	{Value: ProblemReportV1{}, Family: "problem-report-v1"},
	{Value: ProblemReportSummaryV1{}},
	{Value: ListProblemReportsResponseV1{}, Family: "list-problem-reports-response-v1"},
	{Value: UpdateProblemReportRequestV1{}, Family: "update-problem-report-request-v1"},

	// Message reactions (issue #953, docs/design/message-reactions.md §5):
	// a message's summary, which the events socket also sends, the batch
	// read, and one page of the principals holding one emoji.
	{Value: ReactionCountV1{}},
	{Value: ReactionSummaryV1{}, Family: "reaction-summary-v1", Schema: ReactionSummarySchemaV1},
	{Value: ReactionSummariesResponseV1{}, Family: "reaction-summaries-response-v1"},
	{Value: ReactionV1{}, Family: "reaction-v1"},
	{Value: ListReactorsResponseV1{}, Family: "list-reactors-response-v1"},

	// Roles and permissions (ADR-014, issue #1012,
	// docs/design/admin-roles.md §8): the document an operator reads and
	// the owner changes, a cell patch or a preset, and the content-free
	// signal that says to re-read whoami. The caller's own permissions are
	// in WhoAmIResponseV1.
	{Value: PermissionRowV1{}},
	{Value: PermissionPresetV1{}},
	{Value: IssuedByOperatorV1{}},
	// The limits block (Permissions V2 B6, issue #3156): one limit of the
	// document, and one set or clear of a PUT.
	{Value: PermissionLimitV1{}},
	{Value: PermissionLimitChangeV1{}},
	// Member profiles (Permissions V2 B6, issue #3159): one profile as the
	// server defines it, in the answer and in a PUT's profile_values.
	{Value: MemberProfileV1{}},
	{Value: PermissionsResponseV1{}, Family: "permissions-response-v1"},
	{Value: PermissionChangeV1{}},
	{Value: PutPermissionsRequestV1{}, Family: "put-permissions-request-v1"},
	{Value: PermissionsChangedV1{}, Family: "permissions-changed-v1", Schema: PermissionsChangedSchemaV1},
	// The owner's one-time setup choice (Permissions V2 B1, design §4.1);
	// the answer is PermissionsResponseV1, whose setup_choice says whether
	// to ask.
	{Value: PermissionsSetupRequestV1{}, Family: "permissions-setup-request-v1"},
	// Who can, and why (Permissions V2 B7a-2, issue #3251): whether a
	// person or an agent may do one action now, and the chain behind it.
	{Value: PermissionWhyLinkV1{}},
	{Value: PermissionWhyResponseV1{}, Family: "permission-why-response-v1"},
	// The permission audit view (Permissions V2 B7a-4, issue #3253): one
	// page of the audit trail narrowed to a category, newest first, with the
	// activity counts; its rows are the export's own.
	{Value: AuditEventV1{}, Family: "audit-event-v1", Schema: AuditEventSchemaV1},
	{Value: PermissionAuditActivityV1{}},
	{Value: PermissionAuditPageV1{}, Family: "permission-audit-page-v1"},
	// Dry runs of permission writes (Permissions V2 B7a, issue #3250): the
	// consequences, the dry run of PUT /v1/permissions and of the two brake
	// routes.
	{Value: PermissionPersonV1{}},
	{Value: PermissionPeopleV1{}},
	{Value: PermissionLinksConsequenceV1{}},
	{Value: PermissionGrantsConsequenceV1{}},
	{Value: PermissionProfileChangeV1{}},
	{Value: PermissionLimitConsequenceV1{}},
	{Value: PermissionConsequencesV1{}},
	{Value: PermissionsDryRunResponseV1{}, Family: "permissions-dry-run-response-v1"},
	{Value: PrincipalBrakeDryRunResponseV1{}, Family: "principal-brake-dry-run-response-v1"},

	// Preview as member (issue #1007, docs/design/permission-preview.md
	// §6.1): the entry read's answer, the previewed member's standing and
	// effective permissions, which the page feeds to the same controls it
	// keys on whoami. The other preview reads answer existing shapes.
	// The agent block of an agent target's answer (issue #3252,
	// permissions-v2 03 §5.6, D-B7-5).
	{Value: PreviewAgentBrakesV1{}},
	{Value: PreviewSponsorV1{}},
	{Value: PreviewAgentV1{}},
	{Value: PreviewResponseV1{}, Family: "preview-response-v1"},
	// What an operator issued to others, on disable and on the owner's
	// revoke-all of it (issue #1024, ADR-014 O13); the demotion answer is
	// RoleChangeResponseV1 above, with the same optional list.
	{Value: DisablePrincipalResponseV1{}, Family: "disable-principal-response-v1"},
	{Value: RevokeIssuedResponseV1{}, Family: "revoke-issued-response-v1"},

	// The community model (ADR-013, issue #978,
	// docs/design/community-model.md §3): channels a member creates and
	// operators set, the channel directory and self-join, member links (v2
	// invites), the member directory and its signal, a channel's authors,
	// and the per-person voice switch. ChannelV0, ChannelDocV1,
	// PrincipalAdminV1 and the joining settings above carry the additive
	// fields.
	{Value: CreateChannelRequestV1{}, Family: "create-channel-request-v1"},
	{Value: CreateChannelResponseV1{}, Family: "create-channel-response-v1"},
	{Value: ChannelListingV1{}, Family: "channel-listing-v1"},
	{Value: ChannelDirectoryResponseV1{}, Family: "channel-directory-response-v1"},
	{Value: JoinChannelRequestV1{}, Family: "join-channel-request-v1"},
	{Value: JoinChannelResponseV1{}, Family: "join-channel-response-v1"},
	{Value: ChannelSettingsRequestV1{}, Family: "channel-settings-request-v1"},
	{Value: ChannelSettingsResponseV1{}, Family: "channel-settings-response-v1"},
	// Temporary voice rooms (Permissions V2 B3, issue #3231): the settings,
	// the lobby template, and the writes of a room and its owner.
	{Value: TemporaryRoomSettingsV1{}, Family: "temporary-room-settings-v1"},
	{Value: PutTemporaryRoomSettingsRequestV1{}, Family: "put-temporary-room-settings-request-v1"},
	{Value: TemporaryRoomTemplateV1{}, Family: "temporary-room-template-v1"},
	{Value: CreateTemporaryRoomRequestV1{}, Family: "create-temporary-room-request-v1"},
	{Value: PutTemporaryRoomRequestV1{}, Family: "put-temporary-room-request-v1"},
	{Value: PutTemporaryRoomOwnerRequestV1{}, Family: "put-temporary-room-owner-request-v1"},
	{Value: InviteV2{}, Family: "invite-v2"},
	{Value: CreateInviteRequestV2{}, Family: "create-invite-request-v2"},
	{Value: CreateInviteResponseV2{}, Family: "create-invite-response-v2"},
	{Value: ListInvitesResponseV2{}, Family: "list-invites-response-v2"},
	{Value: InvitePreviewV2{}, Family: "invite-preview-v2"},
	// Member link requests (Permissions V2 B2b, issue #2949): the request
	// form and the requester's status of a request.
	{Value: CreateMemberLinkRequestRequestV1{}, Family: "create-member-link-request-request-v1"},
	{Value: MemberLinkRequestV1{}, Family: "member-link-request-v1"},
	{Value: MemberLinkRequestListV1{}, Family: "member-link-request-list-v1"},
	{Value: ClaimMemberLinkRequestResponseV1{}, Family: "claim-member-link-request-response-v1"},
	{Value: ServerMemberV1{}, Family: "server-member-v1"},
	{Value: ServerMembersResponseV1{}, Family: "server-members-response-v1"},
	{Value: DirectoryChangedV1{}, Family: "directory-changed-v1", Schema: DirectoryChangedSchemaV1},
	{Value: ChannelAuthorV1{}, Family: "channel-author-v1"},
	{Value: ChannelAuthorsResponseV1{}, Family: "channel-authors-response-v1"},
	// Profile badges (issue #3789, docs/design/profile-badges.md §8): a badge
	// as a member row carries it, the list an operator manages, and the body
	// that makes or changes one.
	{Value: ProfileBadgeV1{}, Family: "profile-badge-v1"},
	{Value: ProfileBadgeEntryV1{}, Family: "profile-badge-entry-v1"},
	{Value: ListProfileBadgesResponseV1{}, Family: "list-profile-badges-response-v1"},
	{Value: ProfileBadgeRequestV1{}, Family: "profile-badge-request-v1", Request: true},
	// The body of PUT /v1/principals/{id}/avatar (issue #974).
	{Value: PrincipalAvatarV1{}, Family: "principal-avatar-v1"},
	// The families are named for the route, PUT /v1/principals/{id}/voice-
	// permission, not "voice-…": the voice client's test claims every
	// voice-* fixture, and this switch is administration, not the client's.
	{Value: VoicePermissionRequestV1{}, Family: "principal-voice-permission-request-v1"},
	{Value: VoicePermissionResponseV1{}, Family: "principal-voice-permission-response-v1"},

	// AI administrators (issue #1326, docs/design/ai-administrators.md §3.4
	// to §3.6): the catalog as it applies to the caller, with an agent's
	// admin settings; what an action names; the submit body; and the payload
	// a gated action's approval carries, which the inbox renders as a card.
	// The result is a union by status (TSUnions). The manifest shapes that
	// carry the grant are not generated: no page reads a manifest yet.
	{Value: AgentAdminV1{}},
	{Value: AdminCatalogEntryV1{}},
	{Value: AdminCatalogResponseV1{}, Family: "admin-catalog-response-v1"},
	{Value: AdminTargetV1{}},
	{Value: SubmitAdminActionRequestV1{}, Family: "submit-admin-action-request-v1"},
	{Value: AdminActionV1{}, Family: "admin-action-v1"},
	{Value: ChannelGrant{}},
	{Value: RateLimit{}},
	{Value: AgentManifestV1{}, Family: "agent-manifest-v1", Schema: AgentManifestSchemaV1},
	{Value: PutAgentManifestRequestV1{}, Family: "put-agent-manifest-request-v1"},
	// Agent sponsors and the grant ceiling (Permissions V2 B5, issue #3146):
	// a grant the ceiling suspends, which the manifest answer below lists,
	// and after it the owner's reassignment body and its answer, which
	// carries the PrincipalAdminV1 listed above. ChannelMemberV1,
	// PrincipalAdminV1 and AccountNoticeV1 above carry the phase's other
	// additive fields and values.
	{Value: SuspendedGrantV1{}, Family: "suspended-grant-v1"},
	{Value: GetAgentManifestResponseV1{}, Family: "get-agent-manifest-response-v1"},
	{Value: PutAgentSponsorRequestV1{}, Family: "put-agent-sponsor-request-v1"},
	{Value: PutAgentSponsorResponseV1{}, Family: "put-agent-sponsor-response-v1"},
	// Agent scope re-approval (Permissions V2 B5g, issue #3151): a held
	// widening, the list of them, and the agent settings that name the
	// channel they are raised in, after the manifest write's answer, whose
	// additive scope_request a held write's 202 carries.
	{Value: PutAgentManifestResponseV1{}, Family: "put-agent-manifest-response-v1"},
	{Value: AgentScopeRequestV1{}, Family: "agent-scope-request-v1"},
	{Value: AgentScopeRequestListV1{}, Family: "agent-scope-request-list-v1"},
	{Value: AgentSettingsV1{}, Family: "agent-settings-v1"},
	{Value: PutAgentSettingsRequestV1{}, Family: "put-agent-settings-request-v1"},

	// Phone push and notification preferences (issue #1712,
	// docs/design/mobile-notifications.md §9.1): the wake, a credential's
	// registrations and the server's transports, then the preferences and
	// the pending feed. OwnCredentialV1 above carries the additive push
	// field. The mention rule (Mentions) is not a type: the web client's own
	// matcher is checked against testdata/rules/mentions.json.
	{Value: PushWakeV1{}, Family: "push-wake-v1", Schema: PushWakeSchemaV1},
	{Value: PushRegistrationV1{}, Family: "push-registration-v1"},
	{Value: CreatePushRegistrationRequestV1{}, Family: "create-push-registration-request-v1"},
	{Value: UpdatePushRegistrationRequestV1{}, Family: "update-push-registration-request-v1"},
	{Value: ListOwnPushRegistrationsResponseV1{}, Family: "list-own-push-registrations-response-v1"},
	{Value: PushConfigV1{}, Family: "push-config-v1"},
	{Value: NotificationPreferencesV1{}, Family: "notification-preferences-v1"},
	{Value: PutNotificationPreferencesRequestV1{}, Family: "put-notification-preferences-request-v1"},
	{Value: NotificationSummaryV1{}, Family: "notification-summary-v1", Schema: NotificationSummarySchemaV1},
	{Value: ListPendingNotificationsResponseV1{}, Family: "list-pending-notifications-response-v1"},

	// Local direct messages (issue #2016, ADR-017): the
	// conversation, its messages, read mark, files and preferences, the
	// per-person stream's frames and snapshot, and version 2 of the pending
	// feed, whose summaries say whether a message was said in a channel or
	// a conversation (MessageContext, in TSUnions).
	{Value: DMConversationV1{}, Family: "dm-conversation-v1", Schema: DMConversationSchemaV1},
	{Value: OpenDMRequestV1{}, Family: "open-dm-request-v1"},
	{Value: OpenDMResponseV1{}, Family: "open-dm-response-v1"},
	{Value: ListDMConversationsResponseV1{}, Family: "list-dm-conversations-response-v1"},
	{Value: DMMessageV1{}, Family: "dm-message-v1", Schema: DMMessageSchemaV1},
	{Value: PostDMMessageRequestV1{}, Family: "post-dm-message-request-v1"},
	{Value: PostDMMessageResponseV1{}, Family: "post-dm-message-response-v1"},
	{Value: ListDMMessagesResponseV1{}, Family: "list-dm-messages-response-v1"},
	{Value: ListDMChangesResponseV1{}, Family: "list-dm-changes-response-v1"},
	{Value: SearchDMMessagesResponseV1{}, Family: "search-dm-messages-response-v1"},
	{Value: DMReadStateV1{}, Family: "dm-read-state-v1", Schema: DMReadStateSchemaV1},
	{Value: SetDMStateRequestV1{}, Family: "set-dm-state-request-v1"},
	{Value: DMPreferencesV1{}, Family: "dm-preferences-v1"},
	{Value: EditDMMessageRequestV1{}, Family: "edit-dm-message-request-v1"},
	{Value: EditDMMessageResponseV1{}, Family: "edit-dm-message-response-v1"},
	{Value: DMMessageEditedV1{}, Family: "dm-message-edited-v1", Schema: DMMessageEditedSchemaV1},
	{Value: DMMessageRemovedV1{}, Family: "dm-message-removed-v1", Schema: DMMessageRemovedSchemaV1},
	{Value: DMServerSettingsV1{}, Family: "dm-server-settings-v1"},
	{Value: DMPermissionRequestV1{}, Family: "dm-permission-request-v1"},
	{Value: DMPermissionResponseV1{}, Family: "dm-permission-response-v1"},
	{Value: DMFileV1{}, Family: "dm-file-v1", Schema: DMFileSchemaV1},
	{Value: DMChangedV1{}, Family: "dm-changed-v1", Schema: DMChangedSchemaV1},
	{Value: DMSettingsChangedV1{}, Family: "dm-settings-changed-v1", Schema: DMSettingsChangedSchemaV1},
	{Value: DMSnapshotV1{}, Family: "dm-snapshot-v1", Schema: DMSnapshotSchemaV1},
	{Value: PersonStreamHelloV1{}, Family: "person-stream-hello-v1", Schema: PersonStreamHelloSchemaV1},
	{Value: NotificationSummaryV2{}, Family: "notification-summary-v2", Schema: NotificationSummarySchemaV2},
	{Value: ListPendingNotificationsResponseV2{}, Family: "list-pending-notifications-response-v2"},
	// Missed calls in the v2 feed (issue #2240): an optional list beside
	// the summaries.
	{Value: MissedCallNotificationV1{}, Family: "missed-call-notification-v1", Schema: MissedCallNotificationSchemaV1},
	// Personal blocks (issue #1832, docs/design/blocks.md): one entry, the
	// caller's list, and the events signal that their list changed.
	{Value: BlockV1{}, Family: "block-v1"},
	{Value: ListBlocksResponseV1{}, Family: "list-blocks-response-v1"},
	{Value: BlocksChangedV1{}, Family: "blocks-changed-v1", Schema: BlocksChangedSchemaV1},
	// Typing indicators (issue #1829): the signal a composer sends and the
	// frame each person in its audience gets.
	{Value: TypingRequestV1{}, Family: "typing-request-v1"},
	{Value: TypingV1{}, Family: "typing-v1", Schema: TypingSchemaV1},
	// Channel notification settings (issue #1831): a level per channel and
	// a mute that ends on its own, beside the preferences and never in them.
	// The rule (ChannelNotificationAlerts) is not a type: the web client's
	// own is checked against testdata/rules/notification-levels.json.
	{Value: ChannelNotificationsV1{}, Family: "channel-notifications-v1"},
	{Value: PatchChannelNotificationsRequestV1{}, Family: "patch-channel-notifications-request-v1"},
	{Value: ListChannelNotificationsResponseV1{}, Family: "list-channel-notifications-response-v1"},

	// Private calls (issue #2029, DRAFT pending ADR-017): the attempt, the
	// invite and action bodies, the answers, the stream's frames and
	// snapshot, the history page and the media-join grant, the one shape that
	// carries a room and a token.
	{Value: PrivateCallV1{}, Family: "private-call-v1", Schema: PrivateCallSchemaV1},
	{Value: InvitePrivateCallRequestV1{}, Family: "invite-private-call-request-v1"},
	{Value: PrivateCallActionRequestV1{}, Family: "private-call-action-request-v1"},
	{Value: PrivateCallResponseV1{}, Family: "private-call-response-v1"},
	{Value: PrivateCallConflictV1{}, Family: "private-call-conflict-v1"},
	{Value: PrivateCallSessionV1{}, Family: "private-call-session-v1", Schema: PrivateCallSessionSchemaV1},
	{Value: PrivateCallRingingV1{}, Family: "private-call-ringing-v1", Schema: PrivateCallRingingSchemaV1},
	{Value: PrivateCallStopRingingV1{}, Family: "private-call-stop-ringing-v1", Schema: PrivateCallStopRingingSchemaV1},
	{Value: PrivateCallStateV1{}, Family: "private-call-state-v1", Schema: PrivateCallStateSchemaV1},
	{Value: PrivateCallSnapshotV1{}, Family: "private-call-snapshot-v1", Schema: PrivateCallSnapshotSchemaV1},
	{Value: ListPrivateCallsResponseV1{}, Family: "list-private-calls-response-v1"},

	// Chat message translation (issue #2835, docs/design/chat-translation.md
	// §4.5): the translate request and its answer, one message's outcome and
	// its parts, the person's preference, the server's settings and their
	// PUT form, and the per-person socket's two frames.
	{Value: TranslateMessagesRequestV1{}, Family: "translate-messages-request-v1"},
	{Value: TranslateMessagesResponseV1{}, Family: "translate-messages-response-v1"},
	{Value: MessageTranslationV1{}, Family: "message-translation-v1"},
	{Value: TranslationProviderV1{}},
	{Value: TranslationSpoilerPartV1{}},
	{Value: TranslationPreferencesV1{}, Family: "translation-preferences-v1"},
	{Value: TranslationLanguageV1{}},
	{Value: TranslationSettingsV1{}, Family: "translation-settings-v1"},
	{Value: PutTranslationSettingsRequestV1{}, Family: "put-translation-settings-request-v1"},
	{Value: TranslationReadyV1{}, Family: "translation-ready-v1", Schema: TranslationReadySchemaV1},
	{Value: TranslationResetV1{}, Family: "translation-reset-v1", Schema: TranslationResetSchemaV1},

	// Server chatbots (issue #2924, docs/design/server-chatbots.md §2.1,
	// §2.5): the profile (the disclosure card and the admin form) and the
	// channel bot policy with its PUT form and answer. The worker-only
	// shapes (bots/me, the context route, the cancel-only intervention) are
	// not read by any page.
	{Value: BotProfileV1{}, Family: "bot-profile-v1", Schema: BotProfileSchemaV1},
	{Value: PutBotProfileRequestV1{}, Family: "put-bot-profile-request-v1"},
	{Value: ChannelBotPolicyV1{}, Family: "channel-bot-policy-v1", Schema: ChannelBotPolicySchemaV1},
	{Value: BotHostedOptInV1{}},
	{Value: PutChannelBotPolicyRequestV1{}, Family: "put-channel-bot-policy-request-v1"},
	{Value: PutChannelBotPolicyResponseV1{}, Family: "put-channel-bot-policy-response-v1"},
	// Channel notices (issue #3189, design §2.5): the server-written lines
	// the message list shows, from GET /v1/channels/{c}/notices and the
	// events socket.
	{Value: ChannelNoticeV1{}, Family: "channel-notice-v1", Schema: ChannelNoticeSchemaV1},
	{Value: ListChannelNoticesResponseV1{}, Family: "list-channel-notices-response-v1"},

	// Signed desktop updates (ADR-022, issue #2972): the feed and the
	// signature list beside it, for the desktop verifier (#2902). The shape
	// validators check keys and types only; the rules between fields are
	// UpdateFeedV1.Validate's, which the verifier implements in TypeScript.
	// update-feed-v1.json.sigs is not a .json file, so the list has no
	// fixture family here. The key list is internal/updatekeys/keys.json,
	// which the desktop build reads. The release manifest is read by Go and
	// jq only.
	{Value: UpdateFeedV1{}, Family: "update-feed-v1"},
	{Value: UpdateFeedReleaseV1{}},
	{Value: UpdateFeedSignaturesV1{}},
	{Value: UpdateFeedSignatureV1{}},
	{Value: UpdateKeysV1{}, Family: "update-keys-v1"},
	{Value: UpdateKeyV1{}},

	// The body of every refusal.
	{Value: Error{}, Name: "ErrorV0", Family: "error"},
}

// TSUnions is every struct in TSTypes' fields that is a union.
var TSUnions = []TSUnion{
	// Where a message was said: a channel, or a direct conversation (issue
	// #2016), so the two ids are never read as each other.
	{
		Value: MessageContext{},
		Tag:   "kind",
		Variants: map[string][]string{
			string(MessageContextChannel): {"channel_id", "channel_name"},
			string(MessageContextDirect):  {"conversation_id"},
		},
	},
	// One part of a translation (issue #2835, design §4.2): text or an
	// original span carries text; a spoiler carries its own parts.
	{
		Value: TranslationPartV1{},
		Tag:   "kind",
		Variants: map[string][]string{
			string(TranslationPartText):      {"text"},
			string(TranslationPartLink):      {"text"},
			string(TranslationPartMention):   {"text"},
			string(TranslationPartEmoji):     {"text"},
			string(TranslationPartCode):      {"text"},
			string(TranslationPartCodeBlock): {"text"},
			string(TranslationPartSpoiler):   {"parts"},
		},
	},
	// A message's audience: a net, or a list of principals (ADR-005).
	{
		Value: Audience{},
		Tag:   "kind",
		Variants: map[string][]string{
			string(AudienceKindNet):        {"net_id"},
			string(AudienceKindPrincipals): {"principal_ids"},
		},
	},
	// Who an approval escalates to: a principal, or an ntfy topic, never
	// both (EscalationTarget.Validate).
	{
		Value: EscalationTarget{},
		Tag:   "kind",
		Variants: map[string][]string{
			string(EscalationTargetPrincipal): {"principal_id"},
			string(EscalationTargetNtfyTopic): {"topic"},
		},
	},
	// What a sign-in answers: a credential, a challenge for the TOTP step,
	// or a challenge with the passkey step's options (LoginResponseV1.Validate).
	{
		Value: LoginResponseV1{},
		Tag:   "next",
		Variants: map[string][]string{
			string(LoginNextSignedIn):     {"principal", "credential", "token"},
			string(LoginNextTOTP):         {"challenge", "challenge_expires_at"},
			string(LoginNextSecondFactor): {"challenge", "challenge_expires_at", "factors", "passkey_options"},
		},
	},
	// What the admin door answers: the dispatched route's answer, or the
	// approval it raised instead (AdminActionResultV1.Validate, issue #1326).
	{
		Value: AdminActionResultV1{},
		Tag:   "status",
		Variants: map[string][]string{
			string(AdminActionRan):             {"http_status", "result"},
			string(AdminActionPendingApproval): {"approval_id", "approval", "deadline"},
		},
	},
}

// TSVocabularyMode is what a vocabulary's generated validator does with a
// value it does not know (issue #1051). Every vocabulary is closed on the
// server, which refuses an unknown value; the modes differ in what a client
// built before a value shipped does with a document that carries it.
type TSVocabularyMode int

const (
	// TSStrict: the validator refuses the value, as Go's Valid() does, so the
	// whole document is refused and the page says so, rather than acting on
	// a state, kind or reason it cannot act on. The TypeScript type is the
	// union of the known values. Adding a value to a strict vocabulary is a
	// change an older client refuses: the type's own contract decides whether
	// that is an addition or a new version.
	TSStrict TSVocabularyMode = iota
	// TSTolerant: the validator keeps the value, so a bundle built before it
	// shipped still reads the document, and the page shows the value by its
	// name. Only for a type whose own contract says that a client does so,
	// and never for a union's tag, which picks a variant. The TypeScript
	// type is the known values' union or any other string, and the generated
	// Known<Name> is the known values alone, for a page's labels.
	TSTolerant
)

// TSVocabularyModes classifies every vocabulary in Vocabularies, with the
// reason, so a value added to a tolerant one is an addition an older client
// reads (ADR-013 §3.3, ADR-014 decision 7), and one added to a strict one is
// refused by every older client, as Go refuses it. cmd/schema-ts refuses a
// vocabulary that is not here; ts_test.go fails on one that is here and not
// in Vocabularies. A new vocabulary is strict unless its type's contract
// says a client shows a value it does not know by its name.
var TSVocabularyModes = map[string]TSVocabularyMode{
	// Tolerant: the Go type's contract says a client shows a value it does
	// not know by its name, so the vocabulary grows without a version bump.
	// Roles and permissions (permission.go, ADR-014 decision 7): a twelfth
	// permission, a guest column, a later preset, warning or issued kind.
	"Permission":         TSTolerant,
	"PermissionRole":     TSTolerant,
	"PermissionPreset":   TSTolerant,
	"PermissionsWarning": TSTolerant,
	"IssuedKind":         TSTolerant,
	// A hook's body format (hook.go, issue #3036): a later vendor format,
	// which a hook list shows by name.
	"HookFormat": TSTolerant,
	// The setup choice (permission.go, Permissions V2 B1): a later way a
	// server began, which the page shows by name; it asks only on pending.
	"SetupChoice": TSTolerant,
	// The limits block (permission_limits.go, Permissions V2 B6): a later
	// limit (the lifetime channel cap, the temporary-room quotas), which the
	// page lists by name.
	"PermissionLimit": TSTolerant,
	// Temporary voice rooms (temporary_room.go, Permissions V2 B3): a later
	// access, owner-change or close reason, which a client shows by name.
	"TemporaryRoomAccess":            TSTolerant,
	"TemporaryRoomOwnerChangeReason": TSTolerant,
	"TemporaryRoomCloseReason":       TSTolerant,
	// Member profiles (member_profile.go, Permissions V2 B6): a later
	// profile, which the page shows by name.
	"MemberProfile": TSTolerant,
	// Who can, and why (permission_why.go, Permissions V2 B7a-2): a later
	// action or link kind, which the page shows by name.
	"PermissionWhyAction":   TSTolerant,
	"PermissionWhyLinkKind": TSTolerant,
	// The permission audit view (audit_permissions.go, Permissions V2
	// B7a-4): a later category (temporary_rooms filling, a later phase's
	// own), which the page lists by name.
	"PermissionAuditCategory": TSTolerant,
	// Profile badges (profile_badge.go, issue #3789): a later icon, which a
	// client draws as a dot, or colour, for which it uses the text colour.
	// What a client sends is strict (TSType.Request).
	"ProfileBadgeIcon":   TSTolerant,
	"ProfileBadgeColour": TSTolerant,
	// Account notices (account_notice.go): a later kind of notice.
	"AccountNoticeKind": TSTolerant,
	// Joining and the community model (guest.go, invite_v2.go, ADR-013):
	// a later warning, link kind or directory scope.
	"JoinWarning":    TSTolerant,
	"InviteKindV2":   TSTolerant,
	"DirectoryScope": TSTolerant,
	// Member link requests (member_link_request.go, issue #2949): a later
	// state of a request, which the page shows by its value.
	"MemberLinkRequestState": TSTolerant,
	// Agent sponsors and the grant ceiling (channel_member.go,
	// agent_sponsor.go; Permissions V2 B5, issue #3146): a later way a
	// membership is made, and a later reason a grant is suspended, each of
	// which the page shows by name. The page decides nothing by either.
	"ChannelMembershipVia": TSTolerant,
	"SuspendedGrantReason": TSTolerant,
	// Agent scope re-approval (agent_scope_request.go, issue #3151): a
	// later state of a request, or a later reason one was voided, which the
	// page shows by its value.
	"AgentScopeRequestState": TSTolerant,
	"AgentScopeVoidReason":   TSTolerant,
	// AI administrators (admin_action.go, issue #1326): a later catalog row,
	// and a later kind of thing one acts on, which the page shows by name.
	"AdminAction":     TSTolerant,
	"AdminTargetKind": TSTolerant,
	// The pending feed (notification.go, issue #1712): a later reason for a
	// message to be in it. A phone still renders the summary.
	"NotificationKind": TSTolerant,
	// Local direct messages (issue #2016): a later hint at what changed in
	// a conversation; the client re-reads it whatever the kind.
	"DMChangeKind": TSTolerant,
	// Passkeys (passkey.go, issue #3083): a later second factor, which a
	// client passes over and offers the ones it knows; a later mint
	// factor, registration proof or reason passkeys were left, which a
	// page shows by name.
	"SecondFactor":          TSTolerant,
	"AuthFactor":            TSTolerant,
	"PasskeyRegisteredWith": TSTolerant,
	"PasskeysLeft":          TSTolerant,

	// Strict: a union's tag. tagged() picks the variant by it and has no
	// shape for a value it does not know.
	"AudienceKind":         TSStrict,
	"EscalationTargetKind": TSStrict,
	"LoginNext":            TSStrict,
	"AdminActionStatus":    TSStrict,
	"MessageContextKind":   TSStrict,
	// Chat message translation (issue #2835): a part's kind picks the
	// variant.
	"TranslationPartKind": TSStrict,
	// Strict: the page switches on an action's gate class to say whether a
	// person will be asked.
	"AdminGate": TSStrict,
	// Strict: the page switches on it to pick the preview banner (design
	// §8); a simulation it does not know it cannot label honestly, and must
	// never show as a person's view.
	"PreviewSimulation": TSStrict,

	// Strict: a state, kind, mode, role, outcome or reason the page switches
	// on to decide what to show or offer. A value it does not know it cannot
	// act on, so the document is refused and the page says so, rather than
	// read as some known value. PrincipalRole in particular: ADR-010 refused
	// a third value because every client switches on it.
	"ActivityKind":      TSStrict,
	"ApprovalState":     TSStrict,
	"ChannelVisibility": TSStrict,
	"ChannelPosting":    TSStrict,
	"DMAcceptPolicy":    TSStrict,
	"DMState":           TSStrict,
	"DMOrder":           TSStrict,
	// Private calls (issue #2029): the state and role are closed, so a client
	// never reads a state it does not know as live; a reason it does not know
	// is shown by its name.
	"PrivateCallState":      TSStrict,
	"PrivateCallRole":       TSStrict,
	"PrivateCallReason":     TSTolerant,
	"CredentialScope":       TSStrict,
	"GuestEndReason":        TSStrict,
	"GuestOrigin":           TSStrict,
	"GuestState":            TSStrict,
	"HealthVoice":           TSStrict,
	"IdentityClass":         TSStrict,
	"InterventionKind":      TSStrict,
	"InterventionState":     TSStrict,
	"InviteJoinMode":        TSStrict,
	"InviteKind":            TSStrict,
	"InviteeDepth":          TSStrict,
	"NetRole":               TSStrict,
	"OpenJoiningMode":       TSStrict,
	"OptionKind":            TSStrict,
	"Outcome":               TSStrict,
	"PrincipalKind":         TSStrict,
	"PrincipalRole":         TSStrict,
	"PrincipalState":        TSStrict,
	"ProblemReportOften":    TSStrict,
	"ProblemReportState":    TSStrict,
	"RunState":              TSStrict,
	"ServerMode":            TSStrict,
	"SessionState":          TSStrict,
	"SessionStatus":         TSStrict,
	"SignInLinkPurpose":     TSStrict,
	"SocketCloseReason":     TSStrict,
	"VoiceCompanionPublish": TSStrict,
	// Strict: a consent the desktop writes (issue #898); it sends only a
	// scope it knows, and a value it does not know it cannot have asked for.
	"VoiceShareAudioScope":     TSStrict,
	"VoiceShareAudioPublisher": TSStrict,
	// A new share end reason is a new version of presence, by its contract
	// (voice.go; webcam-video.md §10 keeps the camera's reasons the same way).
	"VoiceShareEndReason":  TSStrict,
	"VoiceCameraEndReason": TSStrict,
	// Strict: the sharer's declared resolution (issue #1483, design §3.2) is
	// the picker's closed vocabulary; a new value is a new version of
	// presence, as a new end reason is, and the page sends only what its
	// picker offers.
	"VoiceShareResolution":   TSStrict,
	"VoiceShareResolutionV3": TSStrict,
	"VoiceTransmitState":     TSStrict,

	// Strict: written by the page itself in a problem report (issue #446);
	// the server validates what it is sent, and the page sends only what it
	// knows.
	"DiagnosticEventKind":      TSStrict,
	"DiagnosticSocket":         TSStrict,
	"DiagnosticVoiceStateName": TSStrict,

	// Strict: the managed voice-helper control protocol (issue #948). The
	// desktop owner and the conch-voice it bundles ship together, the
	// protocol is versioned by its schema name, and a value either side does
	// not know is a protocol error, not something to show.
	"VoiceControlBlock":       TSStrict,
	"VoiceControlCapture":     TSStrict,
	"VoiceControlCommandKind": TSStrict,
	"VoiceControlCredential":  TSStrict,
	"VoiceControlErrorCode":   TSStrict,
	"VoiceControlEventKind":   TSStrict,
	"VoiceControlPipeKind":    TSStrict,
	"VoiceControlPlayback":    TSStrict,
	"VoiceControlPhase":       TSStrict,
	"VoiceControlPTT":         TSStrict,
	"VoiceControlPTTProblem":  TSStrict,
	"VoiceControlReason":      TSStrict,
	"VoiceControlTalkMode":    TSStrict,
	"VoiceDevicesConfig":      TSStrict,
	"VoiceDevicesPipeWire":    TSStrict,

	// Strict, for the same reason: the v3 share-audio and v4 diagnostics
	// vocabularies and their versioned command and event kinds.
	"VoiceControlCommandKindV3":          TSStrict,
	"VoiceControlCommandKindV4":          TSStrict,
	"VoiceControlCommandKindV6":          TSStrict,
	"VoiceControlEventKindV4":            TSStrict,
	"VoiceControlGateWhyV4":              TSStrict,
	"VoiceControlShareAudio":             TSStrict,
	"VoiceControlShareAudioProblem":      TSStrict,
	"VoiceControlShareAudioSelectionV5":  TSStrict,
	"VoiceControlShareAudioStreamReason": TSStrict,

	// Phone push and notification preferences (issue #1712). Strict: the
	// policy and the platform, which a client writes itself, and the end
	// reason, an audit detail that no generated type carries. Tolerant: the
	// transport and the provider, which a client also reads in
	// PushConfigV1, so that a later server offering a new one (the relay,
	// #1716) costs an older client only that one entry, not the whole
	// config.
	"NotificationPolicy": TSStrict,
	// Channel notification settings (issue #1831). Strict: the client
	// writes both itself.
	"NotificationLevel":         TSStrict,
	"NotificationMute":          TSStrict,
	"PushPlatform":              TSStrict,
	"PushProvider":              TSTolerant,
	"PushRegistrationEndReason": TSStrict,
	"PushTransport":             TSTolerant,

	// Strict: agent manifests and the Leviathan payload, which no generated
	// client reads today. Strict is the default; a vocabulary becomes
	// tolerant when a client reads it and its contract says so.
	"AgentTier":         TSStrict,
	"Capability":        TSStrict,
	"ChannelPermission": TSStrict,
	"TradeSide":         TSStrict,

	// Chat message translation (issue #2835, design §4.5). Strict: the
	// state, the mode the client writes, the message kind it matches on and
	// the locality it discloses. Tolerant: a failure's reason, which a page
	// shows as a generic failure, and a reset's reason, since a client
	// resets whatever the reason says.
	"TranslationState":       TSStrict,
	"TranslationMode":        TSStrict,
	"TranslationMessageKind": TSStrict,
	"TranslationLocality":    TSStrict,
	"TranslationResetScope":  TSStrict,
	"TranslationReason":      TSTolerant,
	"TranslationResetReason": TSTolerant,

	// Server chatbots (issue #2924, docs/design/server-chatbots.md §2.1,
	// §2.5). Tolerant: the provider adapter, which the disclosure card shows
	// by name, so a later adapter is an addition. Strict: the locality the
	// card discloses (a page must not guess whether text leaves the server),
	// and the trigger, memory and channel policy a settings page switches on.
	"BotProviderAdapter":  TSTolerant,
	"BotProviderLocality": TSStrict,
	"BotTrigger":          TSStrict,
	"BotMemory":           TSStrict,
	"ChannelBotsPolicy":   TSStrict,
	// Channel notices (channel_notice.go, issue #3189): a later kind of
	// notice, which a page shows by its body.
	"ChannelNoticeKind": TSTolerant,

	// Passkeys (passkey.go, issue #3083). Strict: the hand-off's purpose
	// and return, which the desktop writes itself, and the WebAuthn
	// enumerations of the options the server writes and the browser
	// parses: a value parseCreationOptionsFromJSON does not know is not
	// one to pass it.
	"PasskeyHandoffPurpose":          TSStrict,
	"PasskeyHandoffReturn":           TSStrict,
	"PasskeyCredentialType":          TSStrict,
	"PasskeyAttestation":             TSStrict,
	"PasskeyUserVerification":        TSStrict,
	"PasskeyResidentKey":             TSStrict,
	"PasskeyAuthenticatorAttachment": TSStrict,
	"PasskeyHint":                    TSStrict,

	// Signed desktop updates (ADR-022, issue #2972). Strict, every one: the
	// update documents are decoded strictly
	// (pkg/updateschema/update_strict.go), and a value an app does not know
	// is a feed it refuses, never one it half reads.
	"UpdateFeedType":           TSStrict,
	"UpdateFeedSignaturesType": TSStrict,
	"UpdateManifestType":       TSStrict,
	"UpdateKeysType":           TSStrict,
	"UpdateComponent":          TSStrict,
	"UpdateChannel":            TSStrict,
	"UpdatePlatform":           TSStrict,
}

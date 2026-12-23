package main

// Stable error codes for the RPC errors that the user sees
// (specs/features/LOCALIZATION.md, "Server error codes").
//
// The rule: an RPC error that the client shows is an upper-case token. The
// client maps the token to a message in the UI language. The server log gets
// the detail. A token never changes after a release: an old client knows it.
//
// The gRPC code of each error stays the code that the RPC used before the
// token. errSFUUnavailable (sfu_entitlement.go) follows the same rule.
//
// An error that a correct client never causes (a bad payload, a missing
// session, a storage failure) gets one shared token: BAD_REQUEST or INTERNAL.

import "github.com/heroiclabs/nakama-common/runtime"

// rpcFail writes the detail of a failed RPC to the log and returns the token.
// The client gets the token only.
func rpcFail(logger runtime.Logger, token *runtime.Error, format string, args ...any) error {
	logger.Warn("rpc error %s: "+format, append([]any{token.Message}, args...)...)
	return token
}

// Shared tokens.
var (
	// errBadRequest is a payload that a correct client never sends.
	errBadRequest = runtime.NewError("BAD_REQUEST", 3)
	// errNoSession is an RPC without a user session. Code 16 is UNAUTHENTICATED.
	errNoSession = runtime.NewError("BAD_REQUEST", 16)
	// errInternal is a server failure. The detail is in the log.
	errInternal = runtime.NewError("INTERNAL", 13)
	// errMediaOff is a server without a media bucket. Code 9 is FAILED_PRECONDITION.
	errMediaOff = runtime.NewError("INTERNAL", 9)
)

// Crew gifts (crew_gifts.go).
var (
	errGiftLocked           = runtime.NewError("GIFT_LOCKED", 9)
	errOwnerOnly            = runtime.NewError("OWNER_ONLY", 7)
	errNotAMember           = runtime.NewError("NOT_A_MEMBER", 7)
	errBannerNotJPEG        = runtime.NewError("BANNER_NOT_JPEG", 3)
	errBannerTooLarge       = runtime.NewError("BANNER_TOO_LARGE", 3)
	errNameNotAllowed       = runtime.NewError("NAME_NOT_ALLOWED", 3)
	errNameTaken            = runtime.NewError("NAME_TAKEN", 6)
	errImageTypeUnsupported = runtime.NewError("IMAGE_TYPE_UNSUPPORTED", 3)
	errEmojiTooLarge        = runtime.NewError("EMOJI_TOO_LARGE", 3)
	errNoFreeEmojiSlot      = runtime.NewError("NO_FREE_EMOJI_SLOT", 9)
	errEmojiNameInvalid     = runtime.NewError("EMOJI_NAME_INVALID", 3)
	errEmojiRemoveForbidden = runtime.NewError("EMOJI_REMOVE_FORBIDDEN", 7)
	errEmojiNotFound        = runtime.NewError("EMOJI_NOT_FOUND", 5)
	errBannerNotFound       = runtime.NewError("BANNER_NOT_FOUND", 5)
)

// Voice channels (voice_state.go, guest_sessions.go).
var (
	// errChannelNotFound is a voice join with a channel ID that is not a
	// channel of the crew (specs/13-VOICE-CHANNELS.md section 8). A channel
	// of another crew gets the same answer as an ID that no crew has.
	errChannelNotFound = runtime.NewError("CHANNEL_NOT_FOUND", 5)
)

// Looking to play (looking_to_play_rpc.go).
var (
	errAskNotFound   = runtime.NewError("ASK_NOT_FOUND", 5)
	errAskClosed     = runtime.NewError("ASK_CLOSED", 9)
	errAskNotAsker   = runtime.NewError("ASK_NOT_ASKER", 7)
	errAskHasOpen    = runtime.NewError("ASK_HAS_OPEN", 9)
	errAskTooSoon    = runtime.NewError("ASK_TOO_SOON", 9)
	errAskNobodyWait = runtime.NewError("ASK_NOBODY_WAIT", 9)
)

// The Riot link (riot.go).
var (
	errRiotNotConfigured = runtime.NewError("RIOT_NOT_CONFIGURED", 9)
	errRiotIDFormat      = runtime.NewError("RIOT_ID_FORMAT", 3)
	errRiotRegionInvalid = runtime.NewError("RIOT_REGION_INVALID", 3)
	errRiotUnreachable   = runtime.NewError("RIOT_UNREACHABLE", 14)
	errRiotIDNotFound    = runtime.NewError("RIOT_ID_NOT_FOUND", 5)
	errRiotRateLimited   = runtime.NewError("RIOT_RATE_LIMITED", 8)
	errRiotAPIError      = runtime.NewError("RIOT_API_ERROR", 13)
)

// Moderation (moderation_reports.go, moderation_blocks.go, crews.go).
var (
	// errReportTargetNotFound is a report of a person, a message, a clip or
	// a crew image that the crew does not have.
	errReportTargetNotFound = runtime.NewError("REPORT_TARGET_NOT_FOUND", 5)
	// errReportRateLimited is a report over the limit of the reporter.
	// Code 8 is RESOURCE_EXHAUSTED.
	errReportRateLimited = runtime.NewError("REPORT_RATE_LIMITED", 8)
	// errUserNotFound is a block of a user id that has no account.
	errUserNotFound = runtime.NewError("USER_NOT_FOUND", 5)
	// errAdminOnly is a call that only the owner or an admin of the crew
	// may make.
	errAdminOnly = runtime.NewError("ADMIN_ONLY", 7)
	// errNotBanned is an unban of a user the crew did not ban.
	errNotBanned = runtime.NewError("NOT_BANNED", 5)
	// errPublicCrewWord is a listed word in the name or the description of
	// an open crew (public_crew_words.go). The client can ask the member to
	// change the text or to make the crew invite only.
	errPublicCrewWord = runtime.NewError("PUBLIC_CREW_WORD", 3)
)

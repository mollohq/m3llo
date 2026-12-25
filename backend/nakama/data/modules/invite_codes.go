package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand"
	"strings"

	"github.com/heroiclabs/nakama-common/runtime"
)

const (
	InviteCodeCollection = "invite_codes"
	InviteCodeLength     = 8

	maxCodeAttempts = 5
)

// GenerateInviteCode creates a short, human-readable invite code for a crew
// and stores it in Nakama storage. Returns the code. The write is create-only:
// a key that exists, a code or a custom name, keeps its crew, and the new code
// gets another key.
func GenerateInviteCode(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger, crewID, inviterUserID string) (string, error) {
	value, _ := json.Marshal(inviteCodeObject{CrewID: crewID, InviterUserID: inviterUserID, Strong: true})

	for attempt := 0; attempt < maxCodeAttempts; attempt++ {
		code, err := randomInviteCode()
		if err != nil {
			return "", err
		}
		_, err = nk.StorageWrite(ctx, []*runtime.StorageWrite{
			{
				Collection:      InviteCodeCollection,
				Key:             code,
				UserID:          SystemUserID,
				Value:           string(value),
				Version:         "*",
				PermissionRead:  2,
				PermissionWrite: 0,
			},
		})
		if err == nil {
			return code, nil
		}
		if !errors.Is(err, runtime.ErrStorageRejectedVersion) {
			return "", fmt.Errorf("failed to store invite code: %w", err)
		}
	}
	return "", fmt.Errorf("failed to generate unique code after %d attempts", maxCodeAttempts)
}

// randomInviteCode makes a code in the form XXXX-XXXX from the secure random
// source of the system. The alphabet has 32 characters, so the low five bits
// of a byte pick each one with the same chance.
func randomInviteCode() (string, error) {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no I/O/0/1 to avoid confusion

	var random [InviteCodeLength]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("random source failed: %w", err)
	}
	var b strings.Builder
	for i, r := range random {
		if i == 4 {
			b.WriteByte('-')
		}
		b.WriteByte(chars[int(r)%len(chars)])
	}
	return b.String(), nil
}

type JoinByInviteCodeRequest struct {
	Code string `json:"code"`
}

type JoinByInviteCodeResponse struct {
	CrewID string `json:"crew_id"`
	Name   string `json:"name"`
}

// normalizeInviteCode trims and upper-cases a user-supplied code so lookups
// match how GenerateInviteCode stored it.
func normalizeInviteCode(code string) string {
	return strings.TrimSpace(strings.ToUpper(code))
}

// lookupInviteCode resolves an invite code to its crew and the member who
// created it. Returns a NOT_FOUND error for unknown or malformed codes, and
// errInviteTooManyTries over the limit of invite_code_limit.go.
func lookupInviteCode(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, code string) (crewID, inviterUserID string, err error) {
	if code == "" {
		return "", "", runtime.NewError("invite code required", 3)
	}

	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	guess, ok := inviteGuesses.take(userID)
	if !ok {
		return "", "", errInviteTooManyTries
	}
	objects, readErr := nk.StorageRead(ctx, []*runtime.StorageRead{
		{Collection: InviteCodeCollection, Key: code, UserID: SystemUserID},
	})
	if readErr == nil && len(objects) == 0 {
		if !guess.shared {
			return "", "", inviteGuesses.refuseShared(logger)
		}
		return "", "", runtime.NewError("invalid invite code", 5)
	}
	inviteGuesses.giveBack(guess)
	if readErr != nil {
		return "", "", runtime.NewError("invalid invite code", 5)
	}

	var data inviteCodeObject
	if jsonErr := json.Unmarshal([]byte(objects[0].GetValue()), &data); jsonErr != nil || data.CrewID == "" {
		return "", "", runtime.NewError("invalid invite code", 5)
	}
	if !data.Strong && !guess.shared {
		return "", "", inviteGuesses.refuseShared(logger)
	}
	return data.CrewID, data.InviterUserID, nil
}

// Typed errors returned by JoinByInviteCodeRPC. The client maps each gRPC code
// to its own message, so keep the code for each case stable.
var (
	errInviteJoinBanned   = runtime.NewError("you cannot join this crew", 7)
	errInviteJoinCrewFull = runtime.NewError("crew is full", 8)
	errInviteJoinCrewGone = runtime.NewError("crew no longer exists", 5)
	errInviteJoinFailed   = runtime.NewError("failed to join crew", 13)
)

// Nakama group_edge states.
const (
	groupStateSuperadmin  = 0
	groupStateAdmin       = 1
	groupStateMember      = 2
	groupStateJoinRequest = 3
	groupStateBanned      = 4
)

// inviteJoinPrecheck decides from the caller's current state in the crew
// whether the RPC must add the caller. state is nil when the caller has no
// relationship with the crew.
//
// For a banned user, GroupUsersAdd returns nil without adding them, so the RPC
// must refuse before it calls GroupUsersAdd. An existing member skips the add.
func inviteJoinPrecheck(state *int) (alreadyMember bool, err error) {
	if state == nil {
		return false, nil
	}
	switch *state {
	case groupStateSuperadmin, groupStateAdmin, groupStateMember:
		return true, nil
	case groupStateJoinRequest:
		// A pending request is not a membership. GroupUsersAdd accepts it.
		return false, nil
	case groupStateBanned:
		return false, errInviteJoinBanned
	}
	return false, nil
}

// inviteJoinError maps a GroupUsersAdd error to a typed RPC error.
func inviteJoinError(err error) error {
	switch {
	case errors.Is(err, runtime.ErrGroupFull):
		return errInviteJoinCrewFull
	case errors.Is(err, runtime.ErrGroupNotFound):
		return errInviteJoinCrewGone
	}
	return errInviteJoinFailed
}

// callerCrewState returns the caller's group_edge state in the crew, or nil
// when the caller has none. A user is in at most MaxCrewsPerUser crews, so
// one page covers them all.
func callerCrewState(ctx context.Context, nk runtime.NakamaModule, userID, crewID string) (*int, error) {
	groups, _, err := nk.UserGroupsList(ctx, userID, MaxCrewsPerUser, nil, "")
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.GetGroup().GetId() == crewID {
			state := int(g.GetState().GetValue())
			return &state, nil
		}
	}
	return nil, nil
}

// crewBanned reports whether the crew banned the user. Nakama keeps a ban
// as one row from the crew to the user: the list of the crews of the user
// (callerCrewState) does not show it, and GroupUsersAdd and the join of an
// open crew answer success and add nothing. So the banned rows of the crew
// are read.
func crewBanned(ctx context.Context, nk runtime.NakamaModule, crewID, userID string) (bool, error) {
	state := groupStateBanned
	cursor := ""
	for {
		rows, next, err := nk.GroupUsersList(ctx, crewID, 100, &state, cursor)
		if err != nil {
			return false, err
		}
		for _, m := range rows {
			if m.GetUser().GetId() == userID && m.GetState().GetValue() == groupStateBanned {
				return true, nil
			}
		}
		if next == "" || len(rows) == 0 {
			return false, nil
		}
		cursor = next
	}
}

// JoinByInviteCodeRPC resolves an invite code to a crew and joins the caller.
func JoinByInviteCodeRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req JoinByInviteCodeRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}

	code := normalizeInviteCode(req.Code)
	crewID, inviterID, err := lookupInviteCode(ctx, logger, nk, code)
	if err != nil {
		return "", err
	}

	state, err := callerCrewState(ctx, nk, userID, crewID)
	if err != nil {
		logger.Error("join_by_invite_code: UserGroupsList failed for user %s: %v", userID, err)
		return "", errInviteJoinFailed
	}
	alreadyMember, err := inviteJoinPrecheck(state)
	if err != nil {
		logger.Warn("join_by_invite_code: user %s refused for crew %s: %v", userID, crewID, err)
		return "", err
	}

	if !alreadyMember {
		banned, err := crewBanned(ctx, nk, crewID, userID)
		if err != nil {
			logger.Error("join_by_invite_code: ban read failed for user %s crew %s: %v", userID, crewID, err)
			return "", errInviteJoinFailed
		}
		if banned {
			logger.Warn("join_by_invite_code: user %s refused for crew %s: banned", userID, crewID)
			return "", errInviteJoinBanned
		}
	}

	if alreadyMember {
		logger.Info("join_by_invite_code: user %s is already in crew %s", userID, crewID)
	} else {
		// The invite code is the authorization, so add the caller with system
		// authority (empty caller ID). GroupUserJoin cannot do this: for a
		// closed crew it only files a join request, and new crews are closed.
		// GroupUsersAdd also accepts a pending join request.
		if err := nk.GroupUsersAdd(ctx, "", crewID, []string{userID}); err != nil {
			logger.Error("join_by_invite_code: GroupUsersAdd failed for user %s crew %s: %v", userID, crewID, err)
			return "", inviteJoinError(err)
		}
		logger.Info("User %s joined crew %s via invite code %s", userID, crewID, code)
		// GroupUsersAdd runs no after-join hook, so the ledger event and the
		// push are written here. The event names the member who invited.
		recordMemberJoined(ctx, logger, nk, crewID, userID, inviterID)
		queueCrewJoinPush(ctx, logger, nk, crewID, userID)
	}

	// Fetch group name for the response
	groups, err := nk.GroupsGetId(ctx, []string{crewID})
	name := ""
	if err == nil && len(groups) > 0 {
		name = groups[0].GetName()
	}

	respJSON, _ := json.Marshal(JoinByInviteCodeResponse{CrewID: crewID, Name: name})
	return string(respJSON), nil
}

// CreateInviteCodeRPC generates a fresh invite code for a crew, tagged with the caller's user ID.
func CreateInviteCodeRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req struct {
		CrewID string `json:"crew_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	if req.CrewID == "" {
		return "", runtime.NewError("crew_id required", 3)
	}

	// Check membership and enforce invite_policy. A pending join request is
	// not a membership: it gets no code.
	state, err := callerCrewState(ctx, nk, userID, req.CrewID)
	if err != nil {
		return "", runtime.NewError("failed to check permissions", 13)
	}
	if state == nil || !isMemberState(int32(*state)) {
		return "", runtime.NewError("not a crew member", 7)
	}
	callerRole := *state

	// Check invite_policy from group metadata
	groups, err := nk.GroupsGetId(ctx, []string{req.CrewID})
	if err == nil && len(groups) > 0 {
		meta := groups[0].GetMetadata()
		if meta != "" {
			var metaMap map[string]interface{}
			if json.Unmarshal([]byte(meta), &metaMap) == nil {
				if policy, ok := metaMap["invite_policy"].(string); ok && policy == "admins" {
					if callerRole > 1 {
						return "", runtime.NewError("only admins can create invites for this crew", 7)
					}
				}
			}
		}
	}

	code, err := GenerateInviteCode(ctx, nk, logger, req.CrewID, userID)
	if err != nil {
		logger.Error("create_invite_code: failed for user %s crew %s: %v", userID, req.CrewID, err)
		return "", runtime.NewError("failed to generate invite code", 13)
	}

	logger.Info("User %s created invite code %s for crew %s", userID, code, req.CrewID)
	resp, _ := json.Marshal(map[string]string{"code": code})
	return string(resp), nil
}

type ResolveCrewInviteRequest struct {
	Code string `json:"code"`
}

type InviteMemberPreview struct {
	DisplayName string `json:"display_name"`
	AvatarSeed  string `json:"avatar_seed"`
}

type InviteClipPreview struct {
	ClipType        string  `json:"clip_type"`
	ClipperName     string  `json:"clipper_name"`
	DurationSeconds float64 `json:"duration_seconds"`
	Game            string  `json:"game,omitempty"`
	MediaURL        string  `json:"media_url,omitempty"`
}

type ResolveCrewInviteResponse struct {
	CrewName           string                `json:"crew_name"`
	AvatarSeed         string                `json:"avatar_seed"`
	CrewID             string                `json:"crew_id"`
	Highlight          string                `json:"highlight,omitempty"`
	MemberCount        int                   `json:"member_count"`
	Members            []InviteMemberPreview `json:"members,omitempty"`
	TopGame            string                `json:"top_game,omitempty"`
	LongestSessionMin  int                   `json:"longest_session_min,omitempty"`
	MostActive         string                `json:"most_active,omitempty"`
	InviterDisplayName string                `json:"inviter_display_name,omitempty"`
	InviterAvatarSeed  string                `json:"inviter_avatar_seed,omitempty"`
	RecentClips        []InviteClipPreview   `json:"recent_clips,omitempty"`
	SessionSnapshots   []string              `json:"session_snapshots,omitempty"`
	// BannerURL is the crew banner for the join page and the link card;
	// BannerVersion changes on every save, for their cache keys.
	BannerURL     string `json:"banner_url,omitempty"`
	BannerVersion int64  `json:"banner_version,omitempty"`
}

// ResolveCrewInviteRPC returns public crew info for a given invite code.
// Callable with server key (no auth) or with a user session. It names the
// inviter of the code only while that user is a member of the crew.
func ResolveCrewInviteRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	var req ResolveCrewInviteRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}

	crewID, inviterUserID, err := lookupInviteCode(ctx, logger, nk, normalizeInviteCode(req.Code))
	if err != nil {
		return "", err
	}
	data := struct {
		CrewID        string
		InviterUserID string
	}{CrewID: crewID, InviterUserID: inviterUserID}

	groups, err := nk.GroupsGetId(ctx, []string{data.CrewID})
	if err != nil || len(groups) == 0 {
		return "", runtime.NewError("crew not found", 5)
	}
	group := groups[0]

	highlight, recap, ledger := buildRecapHighlightWithData(ctx, nk, logger, data.CrewID)

	resp := ResolveCrewInviteResponse{
		CrewName:    group.GetName(),
		AvatarSeed:  group.GetName(),
		CrewID:      data.CrewID,
		Highlight:   highlight,
		MemberCount: int(group.GetEdgeCount()),
	}

	if recap != nil {
		resp.TopGame = recap.TopGame
		resp.LongestSessionMin = recap.LongestSessionMin
		resp.MostActive = recap.MostActive
	}

	members, nextMembers, err := nk.GroupUsersList(ctx, data.CrewID, 100, nil, "")
	wholeList := err == nil && nextMembers == ""
	if err != nil {
		members = nil
	}
	members = onlyMembers(members)
	if len(members) > 0 {
		previews := make([]InviteMemberPreview, 0, len(members))
		for _, m := range members {
			u := m.GetUser()
			name := u.GetDisplayName()
			if name == "" {
				name = u.GetUsername()
			}
			previews = append(previews, InviteMemberPreview{
				DisplayName: name,
				AvatarSeed:  name,
			})
		}
		mathrand.Shuffle(len(previews), func(i, j int) {
			previews[i], previews[j] = previews[j], previews[i]
		})
		if len(previews) > 5 {
			previews = previews[:5]
		}
		resp.Members = previews
	}

	// The answer names the inviter only while the inviter is the owner, an
	// admin or a member of the crew: the rule of the inviter block of
	// guest_crew_feed (guest_inviter.go). A link holder reads this name before
	// the join, on the link preview and in the client. For a member who left,
	// the answer is the one of a code with no inviter. The join itself still
	// records who made the code (join_by_invite_code).
	if data.InviterUserID != "" {
		if name, isMember := inviterMemberName(ctx, nk, data.CrewID, data.InviterUserID, members, wholeList); isMember {
			resp.InviterDisplayName = name
			resp.InviterAvatarSeed = name
		}
	}

	// Extract recent clips and session snapshots from ledger
	if ledger != nil {
		clips := make([]InviteClipPreview, 0, 4)
		snapshots := make([]string, 0, 8)

		for i := len(ledger.Events) - 1; i >= 0; i-- {
			e := ledger.Events[i]
			if e.Type == "clip" && len(clips) < 4 {
				dataBytes, _ := json.Marshal(e.Data)
				var cd ClipData
				if json.Unmarshal(dataBytes, &cd) == nil && cd.MediaURL != "" {
					clips = append(clips, InviteClipPreview{
						ClipType:        cd.ClipType,
						ClipperName:     cd.ClipperName,
						DurationSeconds: cd.DurationSeconds,
						Game:            cd.Game,
						MediaURL:        cd.MediaURL,
					})
				}
			}
			if e.Type == "stream_session" && len(snapshots) < 8 {
				dataBytes, _ := json.Marshal(e.Data)
				var sd StreamSessionData
				if json.Unmarshal(dataBytes, &sd) == nil && len(sd.SnapshotURLs) > 0 {
					for _, url := range sd.SnapshotURLs {
						if len(snapshots) >= 8 {
							break
						}
						snapshots = append(snapshots, url)
					}
				}
			}
			if len(clips) >= 4 && len(snapshots) >= 8 {
				break
			}
		}

		resp.RecentClips = clips
		resp.SessionSnapshots = snapshots
	}

	if p, _ := readCrewProfile(ctx, nk, data.CrewID); p.Banner != nil {
		resp.BannerURL = p.Banner.URL
		resp.BannerVersion = p.Banner.Version
	}
	respJSON, _ := json.Marshal(resp)
	return string(respJSON), nil
}

func buildRecapHighlight(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger, crewID string) string {
	hl, _, _ := buildRecapHighlightWithData(ctx, nk, logger, crewID)
	return hl
}

func buildRecapHighlightWithData(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger, crewID string) (string, *WeeklyRecapData, *CrewEventLedger) {
	ledger, _ := readLedger(ctx, nk, crewID)

	var latest *WeeklyRecapData
	for i := len(ledger.Events) - 1; i >= 0; i-- {
		if ledger.Events[i].Type != "weekly_recap" {
			continue
		}
		dataBytes, err := json.Marshal(ledger.Events[i].Data)
		if err != nil {
			continue
		}
		var recap WeeklyRecapData
		if err := json.Unmarshal(dataBytes, &recap); err != nil {
			continue
		}
		latest = &recap
		break
	}

	if latest == nil {
		return "", nil, ledger
	}
	return formatRecapHighlight(latest), latest, ledger
}

func formatRecapHighlight(recap *WeeklyRecapData) string {
	if recap.TotalHangoutMin == 0 && recap.ClipCount == 0 {
		return ""
	}

	var parts []string
	if recap.TotalHangoutMin >= 60 {
		parts = append(parts, fmt.Sprintf("%dh hangout", recap.TotalHangoutMin/60))
	} else if recap.TotalHangoutMin > 0 {
		parts = append(parts, fmt.Sprintf("%dm hangout", recap.TotalHangoutMin))
	}
	if recap.ClipCount > 0 {
		parts = append(parts, fmt.Sprintf("%d clips", recap.ClipCount))
	}
	if recap.TopGame != "" {
		parts = append(parts, recap.TopGame)
	}

	return strings.Join(parts, " · ")
}

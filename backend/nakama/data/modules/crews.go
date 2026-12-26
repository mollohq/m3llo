package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

const (
	MaxCrewMembers  = 10000
	MaxCrewsPerUser = 100
	// groupUsersPage is the most members that Nakama lists for one
	// GroupUsersList call: it refuses a limit outside 1 to 100.
	groupUsersPage = 100
)

const (
	CrewAvatarCollection = "crew_avatars"
)

type CreateCrewRequest struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	InviteOnly    bool     `json:"invite_only"`
	Avatar        string   `json:"avatar,omitempty"`
	InviteUserIDs []string `json:"invite_user_ids,omitempty"`
}

type CreateCrewResponse struct {
	CrewID     string `json:"crew_id"`
	Name       string `json:"name"`
	InviteCode string `json:"invite_code,omitempty"`
}

// DiscoverCrewsRPC lists open crews. Callable without auth via http_key (guest
// onboarding) or with a session; when authenticated it excludes crews the caller
// is already in. Accepts optional {"cursor":"..."} for pagination.
//
// The admin curation (discover_curation.go) applies to every call. Featured
// crews come first, on the first page only, in the admin's order. Hidden crews
// never show.
func DiscoverCrewsRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	var req struct {
		Cursor string `json:"cursor"`
	}
	if payload != "" {
		_ = json.Unmarshal([]byte(payload), &req)
	}

	// When called with a session (post-onboarding discover), exclude crews the
	// caller is already in. Guest/onboarding calls (http_key) carry no user id.
	joined := map[string]bool{}
	if userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string); ok && userID != "" {
		if userGroups, _, err := nk.UserGroupsList(ctx, userID, 100, nil, ""); err != nil {
			logger.Warn("discover_crews: UserGroupsList failed for %s: %v", userID, err)
		} else {
			for _, ug := range userGroups {
				joined[ug.GetGroup().GetId()] = true
			}
		}
	}

	// Fail closed: without the curation a hidden crew would show.
	curation, _, err := readDiscoverCuration(ctx, nk)
	if err != nil {
		logger.Error("discover_crews: curation read failed: %v", err)
		return "", runtime.NewError("failed to list crews", 13)
	}
	hidden := make(map[string]bool, len(curation.Hidden))
	for _, id := range curation.Hidden {
		hidden[id] = true
	}
	featured := make(map[string]bool, len(curation.Featured))
	for _, id := range curation.Featured {
		featured[id] = true
	}

	// Non-nil so an empty result marshals to [] (not null), which clients expect.
	result := make([]discoverCrewEntry, 0)

	// Featured crews lead the first page. A featured crew that is now invite
	// only, deleted, or already joined does not show: featured never overrides
	// the owner's choice or the membership filter.
	if req.Cursor == "" && len(curation.Featured) > 0 {
		groups, err := groupsByID(ctx, nk, curation.Featured)
		if err != nil {
			logger.Error("discover_crews: GroupsGetId failed: %v", err)
			return "", runtime.NewError("failed to list crews", 13)
		}
		for _, id := range curation.Featured {
			g, ok := groups[id]
			if !ok || !g.GetOpen().GetValue() || joined[id] || hidden[id] {
				continue
			}
			result = append(result, newDiscoverCrewEntry(g))
		}
	}

	// Filter to open crews at the DB level so closed crews don't consume page
	// slots (one indexed query per page). The post-filters are membership,
	// hidden crews, and featured crews, which page 1 already carries.
	limit := 50
	openOnly := true
	groups, nextCursor, err := nk.GroupsList(ctx, "", "", nil, &openOnly, limit, req.Cursor)
	if err != nil {
		logger.Error("discover_crews: GroupsList failed: %v", err)
		return "", runtime.NewError("failed to list crews", 13)
	}
	for _, g := range groups {
		id := g.GetId()
		if joined[id] || hidden[id] || featured[id] {
			continue
		}
		result = append(result, newDiscoverCrewEntry(g))
	}

	respMap := map[string]interface{}{"crews": result}
	if nextCursor != "" {
		respMap["cursor"] = nextCursor
	}
	resp, _ := json.Marshal(respMap)
	return string(resp), nil
}

// newCrewMetadata builds the group metadata stored on a newly created crew.
//
// sfu_enabled is the operator kill switch that sfuEnabledForCrew reads
// (sfu_entitlement.go). The default is on; a new crew states it explicitly.
func newCrewMetadata(userID string, inviteOnly bool) map[string]interface{} {
	return map[string]interface{}{
		"max_members":    MaxCrewMembers,
		"invite_only":    inviteOnly,
		"created_by":     userID,
		"stream_enabled": true,
		"sfu_enabled":    true,
	}
}

// crewNameFrom returns the crew name to store, from the name in a request.
// stored is the present name on the update path and "" on create. The name
// is cleaned (text_rules.go) and must have CrewNameMinChars to
// CrewNameMaxChars characters. A name equal to the stored name passes at any
// length: crews made under the old 32-byte limit can have up to 32
// characters.
func crewNameFrom(raw, stored string) (string, error) {
	if stored != "" && raw == stored {
		return stored, nil
	}
	name, err := cleanName(raw)
	if err != nil {
		return "", runtime.NewError(err.Error(), 3)
	}
	if stored != "" && name == stored {
		return stored, nil
	}
	if n := nameLength(name); n < CrewNameMinChars || n > CrewNameMaxChars {
		return "", runtime.NewError(fmt.Sprintf("name must be %d-%d characters", CrewNameMinChars, CrewNameMaxChars), 3)
	}
	return name, nil
}

func CreateCrewRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req CreateCrewRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}

	name, err := crewNameFrom(req.Name, "")
	if err != nil {
		return "", err
	}
	req.Name = name
	if err := checkPublicCrewText(!req.InviteOnly, false, req.Name, "", req.Description, ""); err != nil {
		return "", err
	}

	groups, _, err := nk.UserGroupsList(ctx, userID, 100, nil, "")
	if err != nil {
		return "", runtime.NewError("failed to check user groups", 13)
	}
	if len(groups) >= MaxCrewsPerUser {
		return "", runtime.NewError("maximum crews reached", 9)
	}

	metadata := newCrewMetadata(userID, req.InviteOnly)

	logger.Info("Creating crew name=%q avatar_len=%d invite_count=%d by user=%s", req.Name, len(req.Avatar), len(req.InviteUserIDs), userID)

	group, err := nk.GroupCreate(ctx, userID, req.Name, userID, "en", req.Description, "", !req.InviteOnly, metadata, MaxCrewMembers)
	if err != nil {
		logger.Error("failed to create crew: %v", err)
		return "", runtime.NewError("failed to create crew", 13)
	}
	logger.Info("Created crew group_id=%s name=%q", group.Id, group.Name)

	// The quest record of the new crew: crew made is its first step.
	questsCreate(ctx, logger, nk, group.Id, userID)

	// Store avatar in Nakama storage and set avatar_url on the group
	if req.Avatar != "" {
		avatarValue, _ := json.Marshal(map[string]string{"data": req.Avatar})
		logger.Info("Storing avatar for crew %s (%d bytes base64)", group.Id, len(req.Avatar))
		_, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{
			{
				Collection:      CrewAvatarCollection,
				Key:             group.Id,
				UserID:          SystemUserID,
				Value:           string(avatarValue),
				PermissionRead:  2,
				PermissionWrite: 0,
			},
		})
		if err != nil {
			logger.Error("Failed to store avatar for crew %s: %v", group.Id, err)
		} else {
			avatarURL := fmt.Sprintf("/v2/storage/%s/%s/%s", CrewAvatarCollection, SystemUserID, group.Id)
			if err := nk.GroupUpdate(ctx, group.Id, userID, "", "", "", "", avatarURL, !req.InviteOnly, nil, 0); err != nil {
				logger.Error("Failed to set avatar_url for crew %s: %v", group.Id, err)
			} else {
				logger.Info("Set avatar_url=%s for crew %s", avatarURL, group.Id)
			}
		}
	}

	// Create the default voice channel for this crew
	if err := InitDefaultChannel(ctx, nk, group.Id); err != nil {
		logger.Warn("Failed to create default voice channel for crew %s: %v", group.Id, err)
	}

	// Generate an invite code for the crew
	inviteCode := ""
	if code, err := GenerateInviteCode(ctx, nk, logger, group.Id, userID); err != nil {
		logger.Warn("Failed to generate invite code for crew %s: %v", group.Id, err)
	} else {
		inviteCode = code
	}

	// Send crew invite notifications to requested users. Only a user who
	// shares a crew with the caller gets one, so the name of the new crew
	// goes to nobody else.
	if len(req.InviteUserIDs) > 0 {
		mates, err := crewMates(ctx, nk, userID)
		if err != nil {
			logger.Warn("create_crew: crew mates of %s not read, no invite notification is sent: %v", userID, err)
		}
		content := map[string]interface{}{
			"crew_id":   group.Id,
			"crew_name": group.Name,
		}
		for _, targetID := range req.InviteUserIDs {
			if targetID == userID || !mates[targetID] {
				continue
			}
			// No invite between users with a block in either direction
			// (specs/features/MODERATION.md section 3).
			if blockedEither(ctx, logger, userID, targetID) {
				continue
			}
			if err := nk.NotificationSend(ctx, targetID, "crew_invite", content, 200, "", false); err != nil {
				logger.Warn("Failed to send invite notification to %s for crew %s: %v", targetID, group.Id, err)
			}
		}
	}

	resp := CreateCrewResponse{
		CrewID:     group.Id,
		Name:       group.Name,
		InviteCode: inviteCode,
	}
	respJSON, _ := json.Marshal(resp)

	logger.Info("User %s created crew %s (%s) invite_code=%s invited=%d", userID, group.Name, group.Id, inviteCode, len(req.InviteUserIDs))
	return string(respJSON), nil
}

func UpdateCrewRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req struct {
		CrewID       string  `json:"crew_id"`
		Name         string  `json:"name,omitempty"`
		Description  string  `json:"description,omitempty"`
		Avatar       string  `json:"avatar,omitempty"`
		Open         *bool   `json:"open,omitempty"`
		InvitePolicy *string `json:"invite_policy,omitempty"`
		GuestPolicy  *string `json:"guest_policy,omitempty"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	if req.CrewID == "" {
		return "", runtime.NewError("crew_id required", 3)
	}

	if !canManageChannels(ctx, nk, req.CrewID, userID) {
		return "", runtime.NewError("not authorized to update crew", 7)
	}

	// Resolve current group state so we can preserve fields we're not changing
	groups, err := nk.GroupsGetId(ctx, []string{req.CrewID})
	if err != nil || len(groups) == 0 {
		return "", runtime.NewError("crew not found", 5)
	}
	group := groups[0]

	// A request without a name gives GroupUpdate an empty name.
	name := ""
	if req.Name != "" {
		name, err = crewNameFrom(req.Name, group.GetName())
		if err != nil {
			return "", err
		}
	}
	description := req.Description
	avatarURL := group.GetAvatarUrl()
	open := group.GetOpen().GetValue()
	if req.Open != nil {
		open = *req.Open
	}
	// An open crew has no listed word in its name or its description. An
	// empty name or description in the request keeps the stored one.
	newName, newDescription := group.GetName(), group.GetDescription()
	if name != "" {
		newName = name
	}
	if description != "" {
		newDescription = description
	}
	if err := checkPublicCrewText(open, group.GetOpen().GetValue(), newName, group.GetName(), newDescription, group.GetDescription()); err != nil {
		return "", err
	}

	// Store new avatar if provided
	if req.Avatar != "" {
		avatarValue, _ := json.Marshal(map[string]string{"data": req.Avatar})
		_, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{
			{
				Collection:      CrewAvatarCollection,
				Key:             req.CrewID,
				UserID:          SystemUserID,
				Value:           string(avatarValue),
				PermissionRead:  2,
				PermissionWrite: 0,
			},
		})
		if err != nil {
			logger.Error("Failed to store avatar for crew %s: %v", req.CrewID, err)
			return "", runtime.NewError("failed to store avatar", 13)
		}
		avatarURL = fmt.Sprintf("/v2/storage/%s/%s/%s", CrewAvatarCollection, SystemUserID, req.CrewID)
	}

	// Update metadata if a policy changed. Load the existing metadata once so
	// setting one policy never drops the other.
	var metadata map[string]interface{}
	loadMetadata := func() {
		if metadata != nil {
			return
		}
		metadata = map[string]interface{}{}
		if group.GetMetadata() != "" {
			_ = json.Unmarshal([]byte(group.GetMetadata()), &metadata)
		}
	}
	if req.InvitePolicy != nil {
		p := *req.InvitePolicy
		if p != "admins" && p != "everyone" {
			return "", runtime.NewError("invite_policy must be 'admins' or 'everyone'", 3)
		}
		loadMetadata()
		metadata["invite_policy"] = p
	}
	if req.GuestPolicy != nil {
		p := *req.GuestPolicy
		if p != GuestPolicyOpen && p != GuestPolicyOff {
			return "", runtime.NewError("guest_policy must be 'open' or 'off'", 3)
		}
		loadMetadata()
		metadata["guest_policy"] = p
	}

	if err := nk.GroupUpdate(ctx, req.CrewID, userID, name, "", "", description, avatarURL, open, metadata, 0); err != nil {
		logger.Error("Failed to update crew %s: %v", req.CrewID, err)
		return "", runtime.NewError("failed to update crew", 13)
	}

	InvalidateCrewState(req.CrewID)

	logger.Info("User %s updated crew %s name=%q", userID, req.CrewID, name)
	return `{"success":true}`, nil
}

func DeleteCrewRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req struct {
		CrewID string `json:"crew_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || req.CrewID == "" {
		return "", runtime.NewError("invalid request", 3)
	}

	// Only superadmin (state 0) can delete
	members, _, err := nk.GroupUsersList(ctx, req.CrewID, 100, nil, "")
	if err != nil {
		return "", runtime.NewError("failed to check permissions", 13)
	}
	isSuperadmin := false
	for _, m := range members {
		if m.GetUser().GetId() == userID && m.GetState().GetValue() == 0 {
			isSuperadmin = true
			break
		}
	}
	if !isSuperadmin {
		return "", runtime.NewError("only the crew owner can delete", 7)
	}

	// The crew is gone also when its purge has no record. That is in the log.
	if _, err := removeCrew(ctx, logger, nk, req.CrewID); err != nil {
		return "", err
	}

	logger.Info("User %s deleted crew %s", userID, req.CrewID)
	return `{"success":true}`, nil
}

// removeCrew deletes a crew for its owner and for the operator. The caller has
// checked the rights. purged is false when the crew is gone and nothing will
// delete its data.
func removeCrew(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string) (purged bool, err error) {
	if err := nk.GroupDelete(ctx, crewID); err != nil {
		logger.Error("Failed to delete crew %s: %v", crewID, err)
		return false, runtime.NewError("failed to delete crew", 13)
	}
	InvalidateCrewState(crewID)
	// Everything of the crew goes with it (specs/16-CREW-EVENT-LEDGER.md section 10).
	return startCrewPurge(ctx, logger, nk, crewID) == nil, nil
}

// endCrewLive ends the voice, the stream and the pushes of a crew that is
// gone. Voice goes by the rooms and not by the members: a web guest is no
// member.
func endCrewLive(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string) {
	for _, userID := range crewVoiceUsers(crewID) {
		voiceLeaveInternal(ctx, logger, nk, userID)
		forgetGuestSession(userID)
	}
	if meta := readStreamMeta(ctx, nk, crewID); meta != nil {
		endStreamOnCrewExit(ctx, logger, nk, meta.StreamerID, crewID)
	}
	// Last: the members get the ends above as pushes.
	for _, sub := range getSubscribersForCrew(crewID) {
		dropCrewSubscription(sub.UserID, crewID)
	}
}

func ChangeCrewRoleRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req struct {
		CrewID  string `json:"crew_id"`
		UserID  string `json:"user_id"`
		NewRole int    `json:"new_role"` // 1=admin, 2=member
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	if req.CrewID == "" || req.UserID == "" {
		return "", runtime.NewError("crew_id and user_id required", 3)
	}
	if req.NewRole < 1 || req.NewRole > 2 {
		return "", runtime.NewError("new_role must be 1 (admin) or 2 (member)", 3)
	}
	if req.UserID == callerID {
		return "", runtime.NewError("cannot change your own role", 3)
	}

	// Only superadmin (state 0) can change roles
	members, _, err := nk.GroupUsersList(ctx, req.CrewID, 100, nil, "")
	if err != nil {
		return "", runtime.NewError("failed to check permissions", 13)
	}
	callerRole := -1
	targetRole := -1
	for _, m := range members {
		uid := m.GetUser().GetId()
		if uid == callerID {
			callerRole = int(m.GetState().GetValue())
		}
		if uid == req.UserID {
			targetRole = int(m.GetState().GetValue())
		}
	}
	if callerRole != 0 {
		return "", runtime.NewError("only the crew owner can change roles", 7)
	}
	if targetRole < 0 {
		return "", runtime.NewError("user is not a crew member", 5)
	}
	if targetRole == 0 {
		return "", runtime.NewError("cannot change the owner's role", 3)
	}

	if req.NewRole < targetRole {
		// Promote: e.g. 2 -> 1
		if err := nk.GroupUsersPromote(ctx, callerID, req.CrewID, []string{req.UserID}); err != nil {
			logger.Error("Failed to promote user %s in crew %s: %v", req.UserID, req.CrewID, err)
			return "", runtime.NewError("failed to promote user", 13)
		}
	} else if req.NewRole > targetRole {
		// Demote: e.g. 1 -> 2
		if err := nk.GroupUsersDemote(ctx, callerID, req.CrewID, []string{req.UserID}); err != nil {
			logger.Error("Failed to demote user %s in crew %s: %v", req.UserID, req.CrewID, err)
			return "", runtime.NewError("failed to demote user", 13)
		}
	}

	InvalidateCrewState(req.CrewID)

	logger.Info("User %s changed role of %s to %d in crew %s", callerID, req.UserID, req.NewRole, req.CrewID)
	return `{"success":true}`, nil
}

func KickCrewMemberRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok {
		return "", runtime.NewError("authentication required", 16)
	}

	var req struct {
		CrewID string `json:"crew_id"`
		UserID string `json:"user_id"`
		// Ban also keeps the user out: no rejoin by an invite code or by the
		// join of an open crew (specs/features/MODERATION.md section 4).
		Ban bool `json:"ban"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	if req.CrewID == "" || req.UserID == "" {
		return "", runtime.NewError("crew_id and user_id required", 3)
	}
	if req.UserID == callerID {
		return "", runtime.NewError("cannot kick yourself", 3)
	}

	members, _, err := nk.GroupUsersList(ctx, req.CrewID, 100, nil, "")
	if err != nil {
		return "", runtime.NewError("failed to check permissions", 13)
	}
	callerRole := -1
	targetRole := -1
	for _, m := range members {
		uid := m.GetUser().GetId()
		if uid == callerID {
			callerRole = int(m.GetState().GetValue())
		}
		if uid == req.UserID {
			targetRole = int(m.GetState().GetValue())
		}
	}
	if callerRole < 0 || callerRole > 1 {
		return "", runtime.NewError("only admins can kick members", 7)
	}
	if targetRole < 0 {
		return "", runtime.NewError("user is not a crew member", 5)
	}
	if targetRole == 0 {
		return "", runtime.NewError("cannot kick the owner", 3)
	}
	// Admins can only kick members, not other admins
	if callerRole == 1 && targetRole <= 1 {
		return "", runtime.NewError("admins cannot kick other admins", 7)
	}

	if err := removeCrewMember(ctx, logger, nk, callerID, req.CrewID, req.UserID, req.Ban); err != nil {
		return "", err
	}

	logger.Info("User %s kicked %s from crew %s (ban=%v)", callerID, req.UserID, req.CrewID, req.Ban)
	return `{"success":true}`, nil
}

// removeCrewMember is the work that a kick by a crew admin and a kick by the
// operator share. The caller has checked the rights. An empty callerID is the
// operator.
func removeCrewMember(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, callerID, crewID, userID string, ban bool) error {
	// A ban removes the membership as a kick does and sets the state banned
	// (4) on the edge, which the joins refuse.
	if ban {
		if err := nk.GroupUsersBan(ctx, callerID, crewID, []string{userID}); err != nil {
			logger.Error("Failed to ban user %s from crew %s: %v", userID, crewID, err)
			return runtime.NewError("failed to kick user", 13)
		}
	} else if err := nk.GroupUsersKick(ctx, callerID, crewID, []string{userID}); err != nil {
		logger.Error("Failed to kick user %s from crew %s: %v", userID, crewID, err)
		return runtime.NewError("failed to kick user", 13)
	}

	// Remove the kicked user from voice if they were in this crew's voice.
	cleanupVoiceOnCrewExit(ctx, logger, nk, userID, crewID)
	// A stream that the kicked user hosts in this crew ends.
	endStreamOnCrewExit(ctx, logger, nk, userID, crewID)
	// The pushes of the crew end with the membership.
	dropCrewSubscription(userID, crewID)

	// A kick writes the same member_left event as a leave. GroupUsersKick of
	// the runtime runs no hook, so it is written here.
	recordMemberLeft(ctx, logger, nk, crewID, userID)

	InvalidateCrewState(crewID)
	return nil
}

func GetCrewAvatarRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	var req struct {
		CrewID string `json:"crew_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || req.CrewID == "" {
		return "", runtime.NewError("invalid request", 3)
	}

	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{
		{Collection: CrewAvatarCollection, Key: req.CrewID, UserID: SystemUserID},
	})
	if err != nil || len(objects) == 0 {
		return "", runtime.NewError("avatar not found", 5)
	}

	return objects[0].GetValue(), nil
}

func AfterJoinCrew(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.JoinGroupRequest) error {
	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	crewID := in.GetGroupId()
	logger.Info("User %s joined crew %s", userID, crewID)

	recordMemberJoined(ctx, logger, nk, crewID, userID, "")
	queueCrewJoinPush(ctx, logger, nk, crewID, userID)

	return nil
}

// recordMemberJoined writes the member_joined event of the crew ledger. Every
// way into a crew calls it: the join hook, and the invite code RPC, which adds
// the caller with system authority and so runs no hook. inviterID is the member
// whose invite code was used, or "" when there is none.
func recordMemberJoined(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID, userID, inviterID string) {
	displayName := resolveUsername(ctx, nk, userID)
	data := MemberJoinedData{Username: displayName, DisplayName: displayName}
	if inviterID != "" && inviterID != userID {
		data.InvitedBy = inviterID
		data.InvitedByName = resolveUsername(ctx, nk, inviterID)
	}
	event := CrewEvent{
		ID:        generateEventID(),
		CrewID:    crewID,
		Type:      "member_joined",
		ActorID:   userID,
		Timestamp: time.Now().UnixMilli(),
		Score:     15,
		Data:      data,
	}
	if err := AppendCrewEvent(ctx, nk, crewID, event); err != nil {
		logger.Warn("Failed to write member_joined event for crew %s: %v", crewID, err)
	}
	questsMarkFriend(ctx, logger, nk, crewID, QuestFriend{
		UserID:        userID,
		Name:          displayName,
		InvitedBy:     data.InvitedBy,
		InvitedByName: data.InvitedByName,
	})
	PushCrewEvent(ctx, logger, nk, crewID, "member_joined", memberJoinedPayload(userID))
}

// memberJoinedPayload is the data of the member_joined crew event (code 111).
// The desktop client plays the new member sound on it. Ids only.
func memberJoinedPayload(userID string) map[string]interface{} {
	return map[string]interface{}{"user_id": userID}
}

func AfterLeaveCrew(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.LeaveGroupRequest) error {
	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	crewID := in.GetGroupId()
	logger.Info("User %s left crew %s", userID, crewID)

	// Two last members can leave at the same moment. The leave of the second
	// then deletes the crew in Nakama, with no after hook of a delete.
	if groups, err := nk.GroupsGetId(ctx, []string{crewID}); err == nil && len(groups) == 0 {
		logger.Info("Crew %s is gone with its last member %s", crewID, userID)
		cleanupVoiceOnCrewExit(ctx, logger, nk, userID, crewID)
		endStreamOnCrewExit(ctx, logger, nk, userID, crewID)
		dropCrewSubscription(userID, crewID)
		return AfterDeleteCrew(ctx, logger, db, nk, &api.DeleteGroupRequest{GroupId: crewID})
	}

	// Remove the departing user from voice if they were in this crew's voice.
	cleanupVoiceOnCrewExit(ctx, logger, nk, userID, crewID)
	// A stream that the departing user hosts in this crew ends.
	endStreamOnCrewExit(ctx, logger, nk, userID, crewID)
	// The pushes of the crew end with the membership.
	dropCrewSubscription(userID, crewID)

	recordMemberLeft(ctx, logger, nk, crewID, userID)

	return nil
}

// kickPending holds the members a kick through the group API of Nakama named,
// from the before hook to the after hook of the same request. Key: crew id,
// a zero byte, user id. Value: the time of the before hook.
var kickPending sync.Map

// kickPendingMaxAge is the life of an entry. A kick that Nakama refused runs
// no after hook, so its entries are dropped by age.
const kickPendingMaxAge = time.Minute

func kickPendingKey(crewID, userID string) string { return crewID + "\x00" + userID }

// crewMembersAmong returns which of the user ids are members of the crew now:
// owner, admin or member. A user with an open join request is not a member.
func crewMembersAmong(ctx context.Context, nk runtime.NakamaModule, crewID string, userIDs []string) (map[string]bool, error) {
	want := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		if id != "" {
			want[id] = true
		}
	}
	found := map[string]bool{}
	cursor := ""
	for len(found) < len(want) {
		members, next, err := nk.GroupUsersList(ctx, crewID, 100, nil, cursor)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			id := m.GetUser().GetId()
			if want[id] && m.GetState().GetValue() <= 2 {
				found[id] = true
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return found, nil
}

// BeforeKickCrewMembers runs before a kick through the group API of Nakama.
// It notes which of the named users are members, for AfterKickCrewMembers.
// It never changes or refuses the request.
func BeforeKickCrewMembers(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.KickGroupUsersRequest) (*api.KickGroupUsersRequest, error) {
	crewID := in.GetGroupId()
	now := time.Now()
	kickPending.Range(func(key, at interface{}) bool {
		if t, ok := at.(time.Time); !ok || now.Sub(t) > kickPendingMaxAge {
			kickPending.Delete(key)
		}
		return true
	})
	members, err := crewMembersAmong(ctx, nk, crewID, in.GetUserIds())
	if err != nil {
		logger.Warn("kick hook: member read failed for crew %s: %v. No member_left event is written", crewID, err)
		return in, nil
	}
	for id := range members {
		kickPending.Store(kickPendingKey(crewID, id), now)
	}
	return in, nil
}

// AfterKickCrewMembers runs when a client kicks through the group API of
// Nakama and not through kick_crew_member. It does what the RPC does after
// the kick, and only for a user that the kick removed: a member before the
// request (BeforeKickCrewMembers) who is not a member now. Nakama does not
// kick every id of a request: not the owner, not a user who is no member.
func AfterKickCrewMembers(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.KickGroupUsersRequest) error {
	crewID := in.GetGroupId()
	var were []string
	for _, userID := range in.GetUserIds() {
		if at, ok := kickPending.LoadAndDelete(kickPendingKey(crewID, userID)); ok {
			if t, isTime := at.(time.Time); isTime && time.Since(t) <= kickPendingMaxAge {
				were = append(were, userID)
			}
		}
	}
	if len(were) == 0 {
		return nil
	}
	still, err := crewMembersAmong(ctx, nk, crewID, were)
	if err != nil {
		logger.Warn("kick hook: member read failed for crew %s: %v. No member_left event is written", crewID, err)
		return nil
	}
	kicked := false
	for _, userID := range were {
		if still[userID] {
			continue
		}
		kicked = true
		cleanupVoiceOnCrewExit(ctx, logger, nk, userID, crewID)
		endStreamOnCrewExit(ctx, logger, nk, userID, crewID)
		dropCrewSubscription(userID, crewID)
		recordMemberLeft(ctx, logger, nk, crewID, userID)
	}
	if kicked {
		InvalidateCrewState(crewID)
	}
	return nil
}

// recordMemberLeft writes the member_left event of the crew ledger. A leave
// and a kick both call it. The earlier events of the member stay
// (specs/16-CREW-EVENT-LEDGER.md section 10).
func recordMemberLeft(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID, userID string) {
	displayName := resolveUsername(ctx, nk, userID)
	event := CrewEvent{
		ID:        generateEventID(),
		CrewID:    crewID,
		Type:      "member_left",
		ActorID:   userID,
		Timestamp: time.Now().UnixMilli(),
		Score:     5,
		Data: MemberLeftData{
			Username:    displayName,
			DisplayName: displayName,
		},
	}
	if err := AppendCrewEvent(ctx, nk, crewID, event); err != nil {
		logger.Warn("Failed to write member_left event for crew %s: %v", crewID, err)
	}
}

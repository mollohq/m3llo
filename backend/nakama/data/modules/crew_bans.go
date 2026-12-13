package main

// The bans of a crew (specs/features/MODERATION.md section 4). An owner or an
// admin lists the banned users of the crew and lifts a ban. A ban comes from
// kick_crew_member with ban (crews.go).

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/heroiclabs/nakama-common/runtime"
)

// crewBansMax bounds the list of one crew.
const crewBansMax = 500

// crewBanCaller reads {crew_id, user_id?} and checks that the caller is the
// owner or an admin of the crew.
func crewBanCaller(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, rpc, payload string, needUser bool) (callerID, crewID, userID string, err error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || callerID == "" {
		return "", "", "", errNoSession
	}
	var req struct {
		CrewID string `json:"crew_id"`
		UserID string `json:"user_id"`
	}
	if json.Unmarshal([]byte(payload), &req) != nil || !reportID(req.CrewID) || (needUser && !reportID(req.UserID)) {
		return "", "", "", rpcFail(logger, errBadRequest, "%s: bad request from %s", rpc, callerID)
	}
	state, err := callerCrewState(ctx, nk, callerID, req.CrewID)
	if err != nil {
		return "", "", "", rpcFail(logger, errInternal, "%s: crew state: %v", rpc, err)
	}
	if state == nil || !isMemberState(int32(*state)) {
		return "", "", "", errNotAMember
	}
	if *state > groupStateAdmin {
		return "", "", "", errAdminOnly
	}
	return callerID, req.CrewID, req.UserID, nil
}

// CrewBansRPC lists the banned users of a crew. Owner or admin.
// {crew_id} -> {users: [{user_id, display_name, avatar_url}]}.
func CrewBansRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	_, crewID, _, err := crewBanCaller(ctx, logger, nk, "crew_bans", payload, false)
	if err != nil {
		return "", err
	}
	state := groupStateBanned
	users := []BlockedUser{}
	cursor := ""
	for len(users) < crewBansMax {
		rows, next, err := nk.GroupUsersList(ctx, crewID, 100, &state, cursor)
		if err != nil {
			return "", rpcFail(logger, errInternal, "crew_bans: %v", err)
		}
		for _, m := range rows {
			u := m.GetUser()
			if u == nil || m.GetState().GetValue() != groupStateBanned {
				continue
			}
			users = append(users, BlockedUser{
				UserID:      u.GetId(),
				DisplayName: displayNameOrUsername(u.GetDisplayName(), u.GetUsername()),
				AvatarURL:   u.GetAvatarUrl(),
			})
		}
		if next == "" || len(rows) == 0 {
			break
		}
		cursor = next
	}
	out, _ := json.Marshal(map[string]interface{}{"users": users})
	return string(out), nil
}

// UnbanCrewMemberRPC lifts the ban of a user from a crew. Owner or admin.
// The user can join again by an invite code, or by the join of an open crew.
// {crew_id, user_id} -> {"success": true}. A user with no ban gets
// NOT_FOUND (5).
func UnbanCrewMemberRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, crewID, userID, err := crewBanCaller(ctx, logger, nk, "unban_crew_member", payload, true)
	if err != nil {
		return "", err
	}
	banned, err := crewBanned(ctx, nk, crewID, userID)
	if err != nil {
		return "", rpcFail(logger, errInternal, "unban_crew_member: ban read: %v", err)
	}
	if !banned {
		return "", errNotBanned
	}
	// A kick of Nakama deletes the ban row: an owner and an admin may delete
	// a row with a state above member. A ban is no membership, so the member
	// count and the ledger do not change.
	if err := nk.GroupUsersKick(ctx, callerID, crewID, []string{userID}); err != nil {
		return "", rpcFail(logger, errInternal, "unban_crew_member: %v", err)
	}
	if still, err := crewBanned(ctx, nk, crewID, userID); err != nil || still {
		return "", rpcFail(logger, errInternal, "unban_crew_member: the ban of %s in %s stays (%v)", userID, crewID, err)
	}
	logger.Info("unban_crew_member: %s lifted the ban of %s in crew %s", callerID, userID, crewID)
	return `{"success":true}`, nil
}

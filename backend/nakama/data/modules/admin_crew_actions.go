package main

import (
	"context"
	"database/sql"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The crew actions of the operator (specs/04-BACKEND.md section 4.9): the
// members of a crew, the kick of one, and the removal of a crew. A kick and a
// removal do the work of kick_crew_member and delete_crew.

// adminCrewMembersMax is the most members that one answer has. The total
// counts all of them.
const adminCrewMembersMax = 500

// AdminCrewMember is one member of a crew, with the role in it.
type AdminCrewMember struct {
	AdminUserRow
	Role string `json:"role"`
}

// AdminCrewMembers is the answer of admin_crew_members.
type AdminCrewMembers struct {
	Members []AdminCrewMember `json:"members"`
	Total   int               `json:"total"`
}

func checkCrewID(crewID string) error {
	if !builtinUUID.MatchString(crewID) {
		return runtime.NewError("crew_id must be a crew id", 3) // INVALID_ARGUMENT
	}
	return nil
}

// AdminCrewMembersRPC gives the members of one crew: the owner, the admins,
// then the others with the oldest account first. {crew_id}. A crew that is
// not there has no members.
func AdminCrewMembersRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_crew_members"); err != nil {
		return "", err
	}
	var req struct {
		CrewID string `json:"crew_id"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if err := checkCrewID(req.CrewID); err != nil {
		return "", err
	}
	out, err := adminCrewMembers(ctx, db, nk, req.CrewID)
	if err != nil {
		return "", adminReadFailed(logger, "admin_crew_members", err)
	}
	return adminReadAnswer(out)
}

// The states 0 to 2 are the memberships. A join request and a ban are rows of
// the same table.
const adminCrewMembersFrom = `FROM group_edge ge JOIN users u ON u.id = ge.destination_id
		WHERE ge.source_id = $1::UUID AND ge.state BETWEEN 0 AND 2`

func adminCrewMembers(ctx context.Context, db *sql.DB, nk runtime.NakamaModule, crewID string) (*AdminCrewMembers, error) {
	out := &AdminCrewMembers{Members: []AdminCrewMember{}}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) `+adminCrewMembersFrom, crewID).Scan(&out.Total); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT `+adminUserColumns+`, ge.state
		`+adminCrewMembersFrom+`
		ORDER BY ge.state, u.create_time, u.id
		LIMIT $2`, crewID, adminCrewMembersMax,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []AdminUserRow
	var roles []string
	for rows.Next() {
		var state int32
		u, err := scanAdminUser(rows, &state)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
		roles = append(roles, adminRoleName(state))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := markOnline(ctx, nk, users); err != nil {
		return nil, err
	}
	for i, u := range users {
		out.Members = append(out.Members, AdminCrewMember{AdminUserRow: u, Role: roles[i]})
	}
	return out, nil
}

// AdminKickCrewMemberRPC takes one member out of a crew. {crew_id, user_id,
// reason, actor} -> {"success":true}. The person can come back with an invite.
func AdminKickCrewMemberRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_kick_crew_member"); err != nil {
		return "", err
	}
	var req struct {
		operatorAction
		CrewID string `json:"crew_id"`
		UserID string `json:"user_id"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if err := req.clean(); err != nil {
		return "", err
	}
	if err := checkCrewID(req.CrewID); err != nil {
		return "", err
	}
	if !builtinUUID.MatchString(req.UserID) {
		return "", runtime.NewError("user_id must be a user id", 3) // INVALID_ARGUMENT
	}
	crews, err := adminUserCrews(ctx, nk, req.UserID)
	if err != nil {
		return "", adminReadFailed(logger, "admin_kick_crew_member", err)
	}
	role := ""
	for _, c := range crews {
		if c.ID == req.CrewID {
			role = c.Role
		}
	}
	switch role {
	case "admin", "member":
	case "owner":
		return "", runtime.NewError("the owner of a crew cannot be kicked", 9) // FAILED_PRECONDITION
	default:
		return "", runtime.NewError("user is not a crew member", 5) // NOT_FOUND
	}
	if err := removeCrewMember(ctx, logger, nk, "", req.CrewID, req.UserID, false); err != nil {
		return "", err
	}
	logger.Info("admin_kick_crew_member: user=%s crew=%s actor=%s", req.UserID, req.CrewID, req.Actor)
	return `{"success":true}`, nil
}

// AdminDeleteCrewRPC removes a crew for good. {crew_id, name, reason, actor}
// -> {"success":true}. The name must be the one of the crew: the operator
// typed it.
func AdminDeleteCrewRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_delete_crew"); err != nil {
		return "", err
	}
	var req struct {
		operatorAction
		CrewID string `json:"crew_id"`
		Name   string `json:"name"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if err := req.clean(); err != nil {
		return "", err
	}
	if err := checkCrewID(req.CrewID); err != nil {
		return "", err
	}
	groups, err := nk.GroupsGetId(ctx, []string{req.CrewID})
	if err != nil {
		return "", adminReadFailed(logger, "admin_delete_crew", err)
	}
	if len(groups) == 0 {
		return "", runtime.NewError("crew not found", 5) // NOT_FOUND
	}
	if req.Name != groups[0].GetName() {
		return "", runtime.NewError("the name is not the one of the crew", 9) // FAILED_PRECONDITION
	}
	purged, err := removeCrew(ctx, logger, nk, req.CrewID)
	if err != nil {
		return "", err
	}
	if !purged {
		logger.Error("admin_delete_crew: crew=%s actor=%s: the crew is gone, its data is not", req.CrewID, req.Actor)
		return "", runtime.NewError("the crew is gone, but its data is not deleted: run admin_purge_crew", 13) // INTERNAL
	}
	logger.Info("admin_delete_crew: crew=%s actor=%s", req.CrewID, req.Actor)
	return `{"success":true}`, nil
}

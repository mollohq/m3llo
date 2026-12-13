package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// banNk adds the ban of Nakama to the kick fake: the row stays with the
// state banned (4).
type banNk struct {
	*delNk
	banCaller string
}

func (n *banNk) GroupUsersBan(_ context.Context, callerID, groupID string, userIDs []string) error {
	n.banCaller = callerID
	for _, id := range userIDs {
		for _, m := range n.members[groupID] {
			if m.GetUser().GetId() == id {
				m.State = wrapperspb.Int32(groupStateBanned)
			}
		}
	}
	return nil
}

// ChannelMessagesList gives an empty chat: the crew state reads the last
// messages.
func (n *banNk) ChannelMessagesList(context.Context, string, int, bool, string) ([]*api.ChannelMessage, string, string, error) {
	return nil, "", "", nil
}

// UserGroupsList is the list of the crews of a user, as Nakama gives it: a
// ban is a row from the crew to the user only, so the list does not show it.
func (n *banNk) UserGroupsList(ctx context.Context, userID string, limit int, state *int, cursor string) ([]*api.UserGroupList_UserGroup, string, error) {
	rows, next, err := n.delNk.UserGroupsList(ctx, userID, limit, state, cursor)
	out := rows[:0:0]
	for _, r := range rows {
		if r.GetState().GetValue() != groupStateBanned {
			out = append(out, r)
		}
	}
	return out, next, err
}

// GroupUsersAdd adds the users as members, as Nakama does for users with
// no row.
func (n *banNk) GroupUsersAdd(_ context.Context, _, groupID string, userIDs []string) error {
	for _, id := range userIDs {
		n.addMemberAs(groupID, id, id, groupStateMember)
	}
	return nil
}

const banCrew = "33333333-3333-3333-3333-333333333333"

// banFixture is an open crew with the owner and the member u2, and an
// invite code of the owner.
func banFixture(t *testing.T) (*banNk, string) {
	t.Helper()
	nk := &banNk{delNk: newDelNk()}
	nk.groups[banCrew] = &api.Group{Id: banCrew, Name: "Open Crew", Open: wrapperspb.Bool(true)}
	nk.addMemberAs(banCrew, "owner", "Owner", groupStateSuperadmin)
	nk.addMemberAs(banCrew, "u2", "Kim", groupStateMember)
	code, err := GenerateInviteCode(context.Background(), nk, testLogger(), banCrew, "owner")
	if err != nil {
		t.Fatal(err)
	}
	return nk, code
}

func TestKickWithBanRefusesTheRejoin(t *testing.T) {
	nk, code := banFixture(t)
	if _, err := KickCrewMemberRPC(ctxWithUser("owner"), testLogger(), nil, nk,
		`{"crew_id":"`+banCrew+`","user_id":"u2","ban":true}`); err != nil {
		t.Fatal(err)
	}
	if nk.banCaller != "owner" {
		t.Fatalf("ban caller = %q, want the owner", nk.banCaller)
	}
	if isCrewMember(context.Background(), nk, banCrew, "u2") {
		t.Fatal("the banned user is still a member")
	}
	// The ban writes the member_left event, as a kick does.
	ledger, _ := readLedger(context.Background(), nk, banCrew)
	if n := len(ledger.Events); n != 1 || ledger.Events[0].Type != "member_left" {
		t.Fatalf("ledger = %+v", ledger.Events)
	}
	// No rejoin by the invite code.
	body, _ := json.Marshal(JoinByInviteCodeRequest{Code: code})
	if _, err := JoinByInviteCodeRPC(ctxWithUser("u2"), testLogger(), nil, nk, string(body)); err != errInviteJoinBanned {
		t.Fatalf("join by code: %v, want the ban refusal", err)
	}
	// No rejoin by the join of the open crew.
	if _, err := BeforeJoinGroup(ctxWithUser("u2"), testLogger(), nil, nk, &api.JoinGroupRequest{GroupId: banCrew}); err != errInviteJoinBanned {
		t.Fatalf("open join: %v, want the ban refusal", err)
	}
}

func TestKickWithoutBanLetsTheUserRejoin(t *testing.T) {
	nk, _ := banFixture(t)
	if _, err := KickCrewMemberRPC(ctxWithUser("owner"), testLogger(), nil, nk,
		`{"crew_id":"`+banCrew+`","user_id":"u2"}`); err != nil {
		t.Fatal(err)
	}
	if nk.banCaller != "" {
		t.Fatal("a kick with no ban flag banned the user")
	}
	if _, err := BeforeJoinGroup(ctxWithUser("u2"), testLogger(), nil, nk, &api.JoinGroupRequest{GroupId: banCrew}); err != nil {
		t.Fatalf("open join after a kick: %v", err)
	}
}

func TestABannedUserIsNoMemberInTheCrewState(t *testing.T) {
	nk, _ := banFixture(t)
	nk.addMemberAs(banCrew, "gone", "Gone", groupStateBanned)
	members := crewMemberSet(context.Background(), nk, banCrew)
	if members["gone"] || !members["u2"] {
		t.Fatalf("members = %v", members)
	}
	state, err := ComputeCrewState(context.Background(), testLogger(), nk, banCrew, true, "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range state.Members {
		if m.UserID == "gone" {
			t.Fatalf("the crew state lists the banned user: %+v", m)
		}
	}
	if len(state.Members) != 2 {
		t.Fatalf("crew state members = %d, want 2", len(state.Members))
	}
}

func TestUnbanLetsTheUserJoinAgain(t *testing.T) {
	nk, code := banFixture(t)
	nk.addMemberAs(banCrew, "adm", "Adm", groupStateAdmin)
	if _, err := KickCrewMemberRPC(ctxWithUser("owner"), testLogger(), nil, nk,
		`{"crew_id":"`+banCrew+`","user_id":"u2","ban":true}`); err != nil {
		t.Fatal(err)
	}
	// The owner and an admin see the ban. A member does not.
	out, err := rpcT(t, CrewBansRPC, nk, "adm", `{"crew_id":"`+banCrew+`"}`)
	if err != nil || out != `{"users":[{"user_id":"u2","display_name":"Kim","avatar_url":""}]}` {
		t.Fatalf("crew_bans = %s %v", out, err)
	}
	nk.addMemberAs(banCrew, "mem", "Mem", groupStateMember)
	_, err = rpcT(t, CrewBansRPC, nk, "mem", `{"crew_id":"`+banCrew+`"}`)
	expectToken(t, "a member lists the bans", err, "ADMIN_ONLY", 7)
	_, err = rpcT(t, UnbanCrewMemberRPC, nk, "mem", `{"crew_id":"`+banCrew+`","user_id":"u2"}`)
	expectToken(t, "a member unbans", err, "ADMIN_ONLY", 7)
	_, err = rpcT(t, UnbanCrewMemberRPC, nk, "eve", `{"crew_id":"`+banCrew+`","user_id":"u2"}`)
	expectToken(t, "a stranger unbans", err, "NOT_A_MEMBER", 7)
	_, err = rpcT(t, UnbanCrewMemberRPC, nk, "adm", `{"crew_id":"`+banCrew+`","user_id":"mem"}`)
	expectToken(t, "an unban of a user with no ban", err, "NOT_BANNED", 5)

	if _, err := rpcT(t, UnbanCrewMemberRPC, nk, "adm", `{"crew_id":"`+banCrew+`","user_id":"u2"}`); err != nil {
		t.Fatal(err)
	}
	if banned, _ := crewBanned(context.Background(), nk, banCrew, "u2"); banned {
		t.Fatal("the ban stays")
	}
	if out, _ := rpcT(t, CrewBansRPC, nk, "owner", `{"crew_id":"`+banCrew+`"}`); out != `{"users":[]}` {
		t.Fatalf("crew_bans after the unban = %s", out)
	}
	body, _ := json.Marshal(JoinByInviteCodeRequest{Code: code})
	if _, err := JoinByInviteCodeRPC(ctxWithUser("u2"), testLogger(), nil, nk, string(body)); err != nil {
		t.Fatalf("join by code after the unban: %v", err)
	}
	if !isCrewMember(context.Background(), nk, banCrew, "u2") {
		t.Fatal("u2 is no member after the rejoin")
	}
}

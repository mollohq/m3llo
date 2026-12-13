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

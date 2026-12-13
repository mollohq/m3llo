package main

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// blockEdges is the user_edge table of Nakama for the block tests:
// edges[source][destination] = state. It does what Nakama 3.21 does
// (server/core_friend.go): a block deletes the edge back unless that edge is
// a block too, and a delete removes the edge of the caller and the edge back
// unless that one is a block.
type blockEdges map[string]map[string]int

func (e blockEdges) set(from, to string, state int) {
	if e[from] == nil {
		e[from] = map[string]int{}
	}
	e[from][to] = state
}

// BlockedWith is the blockStore of the tests.
func (e blockEdges) BlockedWith(_ context.Context, userID string, others []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range others {
		if e[userID][id] == friendStateBlocked || e[id][userID] == friendStateBlocked {
			out[id] = true
		}
	}
	return out, nil
}

// blockNk is the fake module with the friend calls of the block RPCs.
type blockNk struct {
	*fakeGuestNk
	edges blockEdges
}

func (n *blockNk) FriendsBlock(_ context.Context, userID, _ string, ids, _ []string) error {
	for _, id := range ids {
		n.edges.set(userID, id, friendStateBlocked)
		if n.edges[id][userID] != friendStateBlocked {
			delete(n.edges[id], userID)
		}
	}
	return nil
}

func (n *blockNk) FriendsDelete(_ context.Context, userID, _ string, ids, _ []string) error {
	for _, id := range ids {
		delete(n.edges[userID], id)
		if n.edges[id][userID] != friendStateBlocked {
			delete(n.edges[id], userID)
		}
	}
	return nil
}

func (n *blockNk) FriendsList(_ context.Context, userID string, _ int, state *int, _ string) ([]*api.Friend, string, error) {
	var ids []string
	for id, s := range n.edges[userID] {
		if state == nil || *state == s {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	var out []*api.Friend
	for _, id := range ids {
		u := n.users[id]
		if u == nil {
			u = &api.User{Id: id}
		}
		out = append(out, &api.Friend{User: u, State: wrapperspb.Int32(int32(n.edges[userID][id]))})
	}
	return out, "", nil
}

// newBlockNk is a crew c1 with the members u1 to u5, and the edge table as
// the block store.
func newBlockNk(t *testing.T) *blockNk {
	t.Helper()
	n := &blockNk{fakeGuestNk: messageCrew(5), edges: blockEdges{}}
	old := blocks
	blocks = func() blockStore { return n.edges }
	t.Cleanup(func() { blocks = old })
	return n
}

func blockedListOf(t *testing.T, nk runtime.NakamaModule, user string) []BlockedUser {
	t.Helper()
	out, err := rpcT(t, BlockedListRPC, nk, user, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Users []BlockedUser `json:"users"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Users
}

func TestBlockUserBlocksAndTellsTheOperator(t *testing.T) {
	nk := newBlockNk(t)
	nk.users["u2"].AvatarUrl = "/v2/storage/avatars/current/u2"
	for i := 0; i < 2; i++ {
		if out, err := rpcT(t, BlockUserRPC, nk, "u1", `{"user_id":"u2"}`); err != nil || out != `{"success":true}` {
			t.Fatalf("block %d: %s %v", i, out, err)
		}
	}
	got := blockedListOf(t, nk, "u1")
	want := []BlockedUser{{UserID: "u2", DisplayName: "user2", AvatarURL: "/v2/storage/avatars/current/u2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked list = %+v, want %+v", got, want)
	}
	// The blocked user sees nothing in their own list.
	if got := blockedListOf(t, nk, "u2"); len(got) != 0 {
		t.Fatalf("list of the blocked user = %+v", got)
	}
	// One report row of kind block, also after the second block.
	all, _ := listMediaReports(context.Background(), nk)
	if len(all) != 1 || all[0].Kind != "block" || all[0].ReporterID != "u1" || all[0].TargetUserID != "u2" ||
		all[0].Status != "" || all[0].Excerpt != "user2" {
		t.Fatalf("reports = %+v", all)
	}
}

func TestBlockUserRefusesABadTarget(t *testing.T) {
	nk := newBlockNk(t)
	_, err := rpcT(t, BlockUserRPC, nk, "u1", `{"user_id":"u1"}`)
	expectToken(t, "a block of yourself", err, "BAD_REQUEST", 3)
	_, err = rpcT(t, BlockUserRPC, nk, "u1", `{}`)
	expectToken(t, "no user", err, "BAD_REQUEST", 3)
	_, err = rpcT(t, BlockUserRPC, nk, "u1", `{"user_id":"ghost"}`)
	expectToken(t, "an unknown user", err, "USER_NOT_FOUND", 5)
	_, err = BlockUserRPC(context.Background(), testLogger(), nil, nk, `{"user_id":"u2"}`)
	expectToken(t, "no session", err, "BAD_REQUEST", 16)
}

func TestUnblockKeepsTheBlockOfTheOtherUser(t *testing.T) {
	nk := newBlockNk(t)
	for _, pair := range [][2]string{{"u1", "u2"}, {"u2", "u1"}} {
		if _, err := rpcT(t, BlockUserRPC, nk, pair[0], `{"user_id":"`+pair[1]+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rpcT(t, UnblockUserRPC, nk, "u1", `{"user_id":"u2"}`); err != nil {
		t.Fatal(err)
	}
	if got := blockedListOf(t, nk, "u1"); len(got) != 0 {
		t.Fatalf("u1 still blocks %+v", got)
	}
	if got := blockedListOf(t, nk, "u2"); len(got) != 1 {
		t.Fatalf("u2 lost its block: %+v", got)
	}
	if !blockedEither(context.Background(), testLogger(), "u1", "u2") {
		t.Fatal("the pushes between u1 and u2 must still stop")
	}
}

func TestAMessagePushSkipsUsersWithABlock(t *testing.T) {
	r := newMessageRig(t)
	nk := newBlockNk(t)
	// u3 blocked the sender u1. u1 blocked u4. u2 and u5 get the push.
	nk.edges.set("u3", "u1", friendStateBlocked)
	nk.edges.set("u1", "u4", friendStateBlocked)
	deliverMessagePushes(ctxWithUser("u1"), testLogger(), nk, "u1", "user1", "c1", textEnvelope("gg"))
	if want := []string{"u2: user1: gg", "u5: user1: gg"}; !reflect.DeepEqual(r.sent, want) {
		t.Fatalf("sent = %v, want %v", r.sent, want)
	}
}

func TestAMentionPushSkipsUsersWithABlock(t *testing.T) {
	newMessageRig(t)
	nk := newBlockNk(t)
	nk.edges.set("u3", "u1", friendStateBlocked)
	var sent []string
	old := mentionPushes
	mentionPushes = newPushLimiter(time.Minute, "mentions", time.Now, func(time.Duration, func()) {},
		func(userID string, a pushAlert) { sent = append(sent, userID) })
	t.Cleanup(func() { mentionPushes = old })

	deliverMentionPushes(context.Background(), testLogger(), nk, "u1", "user1", "c1", "m1", "<@u2> <@u3>", []string{"u2", "u3"})
	if want := []string{"u2"}; !reflect.DeepEqual(sent, want) {
		t.Fatalf("mention pushes = %v, want %v", sent, want)
	}
}

func TestAJoinPushSkipsMembersWithABlock(t *testing.T) {
	r := newJoinRig(t)
	n := &blockNk{fakeGuestNk: nil, edges: blockEdges{}}
	old := blocks
	blocks = func() blockStore { return n.edges }
	t.Cleanup(func() { blocks = old })
	r.join("u1", "Ann")
	r.join("u2", "Bo")
	r.sent = nil
	// u1 blocked Cy before Cy joins.
	n.edges.set("u1", "u3", friendStateBlocked)
	r.join("u3", "Cy")
	if len(r.sent) != 1 || !strings.HasPrefix(r.sent[0], "u2|") {
		t.Fatalf("sent = %v, want u2 only", r.sent)
	}
}

func TestACrewInviteSkipsAUserWithABlock(t *testing.T) {
	nk := newFakeQuestsNk()
	nk.addMember("old-crew", "own", "Owner")
	nk.addMember("old-crew", "mate", "Mate")
	nk.addMember("old-crew", "foe", "Foe")
	edges := blockEdges{}
	edges.set("foe", "own", friendStateBlocked)
	old := blocks
	blocks = func() blockStore { return edges }
	t.Cleanup(func() { blocks = old })
	clearSentNotes()

	if _, err := CreateCrewRPC(ctxWithUser("own"), testLogger(), nil, nk,
		`{"name":"new_crew_2","invite_user_ids":["mate","foe"]}`); err != nil {
		t.Fatal(err)
	}
	if n := len(crewInvitesTo("mate")); n != 1 {
		t.Fatalf("mate got %d invites, want 1", n)
	}
	if n := len(crewInvitesTo("foe")); n != 0 {
		t.Fatalf("foe blocked the caller and got %d invites", n)
	}
}

func TestALookingToPlayAskSkipsMembersWithABlock(t *testing.T) {
	nk := newBlockNk(t)
	nk.edges.set("u2", "u1", friendStateBlocked)
	a := &ltpAsk{AskID: "a1", CrewID: "c1", AskerID: "u1"}
	members := map[string]bool{"u1": true, "u2": true, "u3": true}
	got := ltpAskRecipients(context.Background(), testLogger(), nk, a, members)
	if want := []string{"u3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recipients = %v, want %v", got, want)
	}
}

func TestSearchLeavesOutUsersWithABlock(t *testing.T) {
	edges := blockEdges{}
	edges.set("me", "a", friendStateBlocked)
	edges.set("b", "me", friendStateBlocked)
	old := blocks
	blocks = func() blockStore { return edges }
	t.Cleanup(func() { blocks = old })
	got := searchWithoutBlocked(context.Background(), testLogger(), "me",
		[]SearchUserEntry{{ID: "a"}, {ID: "b"}, {ID: "c", IsFriend: true}})
	if len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("search = %+v, want c only", got)
	}
}

// failingBlocks is a store that cannot answer.
type failingBlocks struct{}

func (failingBlocks) BlockedWith(context.Context, string, []string) (map[string]bool, error) {
	return nil, context.DeadlineExceeded
}

func TestAFailedBlockReadSendsNoPush(t *testing.T) {
	old := blocks
	blocks = func() blockStore { return failingBlocks{} }
	t.Cleanup(func() { blocks = old })
	if got := withoutBlocked(context.Background(), testLogger(), "u1", []string{"u2"}); len(got) != 0 {
		t.Fatalf("got %v, want nobody", got)
	}
}

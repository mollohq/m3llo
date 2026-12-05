package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// Gift 5, the OG badge, when a write fails. Every member of the crew at the
// moment step 5 is done ends up with the badge, also when the first badge
// write or the member list failed. A member who joins later gets none, and a
// user who has a badge keeps the first one.

// flakyNk fails some calls once: the badge write of a user, and the member
// list of a crew.
type flakyNk struct {
	*fakeQuestsNk
	failBadge   map[string]int // user id -> badge writes left to fail
	failMembers map[string]int // crew id -> member lists left to fail
}

func newFlakyNk(nk *fakeQuestsNk) *flakyNk {
	return &flakyNk{fakeQuestsNk: nk, failBadge: map[string]int{}, failMembers: map[string]int{}}
}

func (f *flakyNk) StorageWrite(ctx context.Context, writes []*runtime.StorageWrite) ([]*api.StorageObjectAck, error) {
	for _, w := range writes {
		if w.Collection == OgBadgeCollection && f.failBadge[w.UserID] > 0 {
			f.failBadge[w.UserID]--
			return nil, errors.New("storage unavailable")
		}
	}
	return f.fakeQuestsNk.StorageWrite(ctx, writes)
}

func (f *flakyNk) GroupUsersList(ctx context.Context, id string, limit int, state *int, cursor string) ([]*api.GroupUserList_GroupUser, string, error) {
	if f.failMembers[id] > 0 {
		f.failMembers[id]--
		return nil, "", errors.New("database unavailable")
	}
	return f.fakeQuestsNk.GroupUsersList(ctx, id, limit, state, cursor)
}

// loadCrew is a crew state load with the members, as a client opens the crew.
func loadCrew(t *testing.T, nk runtime.NakamaModule, crewID, viewer string) *CrewState {
	t.Helper()
	InvalidateCrewState(crewID)
	st, err := ComputeCrewState(context.Background(), testLogger(), nk, crewID, true, viewer)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A badge write that fails at step 5 is written at the next crew load, with
// the crew and the time of the first grant.
func TestAFailedBadgeWriteIsGivenAtTheNextLoad(t *testing.T) {
	base := giftsCrew(t)
	base.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk := newFlakyNk(base)
	nk.failBadge["ida"] = 1

	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	if ogBadgeT(t, base, "ida") != nil {
		t.Fatal("the failed write left a badge")
	}
	own := ogBadgeT(t, base, "own")
	if own == nil {
		t.Fatal("own has no badge")
	}

	loadCrew(t, nk, "gc", "ida")
	ida := ogBadgeT(t, base, "ida")
	if ida == nil || ida.CrewID != "gc" || ida.AtMs != own.AtMs || ida.Hidden {
		t.Fatalf("ida's badge after the load = %+v, want gc at %d, shown", ida, own.AtMs)
	}
	if st := loadCrew(t, nk, "gc", "ida"); st.MyOGBadge != "shown" {
		t.Fatalf("ida's my_og_badge = %q, want shown", st.MyOGBadge)
	}
}

// When the member list fails at step 5, the members still get the badge.
func TestTheMembersGetTheBadgeWhenTheMemberListFailed(t *testing.T) {
	base := giftsCrew(t)
	base.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk := newFlakyNk(base)
	nk.failMembers["gc"] = 1
	ctx := context.Background()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	// The next session, and a crew load.
	questsMarkSession(ctx, testLogger(), nk, "gc", 2, GameSessionData{GameID: "g"})
	loadCrew(t, nk, "gc", "own")

	for _, u := range []string{"own", "ida"} {
		if b := ogBadgeT(t, base, u); b == nil || b.CrewID != "gc" {
			t.Fatalf("badge of %s = %+v, want one from gc", u, b)
		}
	}
	if q := readQuestsT(t, base, "gc"); q.Steps.Session == nil {
		t.Fatal("step 5 is not done")
	}
}

// A retry changes nothing for a user who has a badge: the crew, the time and
// a hidden badge stay as they are.
func TestARetryKeepsTheBadgeAUserHas(t *testing.T) {
	base := giftsCrew(t)
	base.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk := newFlakyNk(base)
	ctx := context.Background()
	first := OgBadge{CrewID: "old", AtMs: 7, Hidden: true}
	if _, err := base.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: OgBadgeCollection, Key: OgBadgeKey, UserID: "own",
		Value: mustJSON(t, first), Version: "*", PermissionRead: 1,
	}}); err != nil {
		t.Fatal(err)
	}
	nk.failBadge["ida"] = 1

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	loadCrew(t, nk, "gc", "own")
	loadCrew(t, nk, "gc", "own")

	if got := ogBadgeT(t, base, "own"); got == nil || *got != first {
		t.Fatalf("own's badge = %+v, want %+v unchanged", got, first)
	}
	if b := ogBadgeT(t, base, "ida"); b == nil || b.CrewID != "gc" {
		t.Fatalf("ida's badge = %+v, want one from gc", b)
	}
}

// A member who joins after step 5 gets nothing from the retry.
func TestALateMemberGetsNoBadgeFromARetry(t *testing.T) {
	base := giftsCrew(t)
	base.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk := newFlakyNk(base)
	nk.failBadge["ida"] = 1
	ctx := context.Background()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	base.addMember("gc", "late", "Late")
	loadCrew(t, nk, "gc", "late")

	if b := ogBadgeT(t, base, "ida"); b == nil {
		t.Fatal("ida has no badge after the retry")
	}
	if b := ogBadgeT(t, base, "late"); b != nil {
		t.Fatalf("the late member got %+v", b)
	}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A deleted account leaves the list of members still owed the badge: the
// record keeps no id of the user, and no grant is tried for an account that
// is gone.
func TestAccountScrubTakesTheUserOffTheOgDebt(t *testing.T) {
	q := CrewQuests{OgOwed: []string{"u1", "gone", "u3"}}
	out, changed := scrubQuestsForUser(q, scrubWho{UserID: "gone"}, "")
	if !changed || len(out.OgOwed) != 2 || out.OgOwed[0] != "u1" || out.OgOwed[1] != "u3" {
		t.Fatalf("og_owed = %v (changed %v), want [u1 u3]", out.OgOwed, changed)
	}
	if len(q.OgOwed) != 3 {
		t.Fatal("the scrub changed its input")
	}
}

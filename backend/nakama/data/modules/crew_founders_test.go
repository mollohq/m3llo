package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
)

// Gift 5 of the quests: the OG badge. It belongs to the user. Every member of
// a crew at the moment its step 5 is done gets the badge, once, and keeps it
// in every crew, also after leaving that crew. A member who joins later gets
// none from that crew. The tests use the default of crewHistoryGate (off):
// the badge has nothing to do with the inactive m3llo+ grant.

// ogBadgeT is the badge record of a user, or nil.
func ogBadgeT(t *testing.T, nk *fakeQuestsNk, userID string) *OgBadge {
	t.Helper()
	nk.mu.Lock()
	v, ok := nk.storage[fakeStorageKey(OgBadgeCollection, OgBadgeKey, userID)]
	nk.mu.Unlock()
	if !ok {
		return nil
	}
	var b OgBadge
	if err := json.Unmarshal([]byte(v), &b); err != nil {
		t.Fatal(err)
	}
	return &b
}

// ogFlags is the OG flag of each member in the crew state of crewID, as
// viewer sees it.
func ogFlags(t *testing.T, nk *fakeQuestsNk, crewID, viewer string) (map[string]bool, *CrewState) {
	t.Helper()
	InvalidateCrewState(crewID)
	st, err := ComputeCrewState(context.Background(), testLogger(), nk, crewID, true, viewer)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range st.Members {
		out[m.UserID] = m.OG
	}
	return out, st
}

func TestFirstSessionGivesEveryMemberTheBadge(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk.addMember("gc", "asker", "Asker")
	nk.setRole("gc", "asker", 3) // a join request, not a member

	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g", GameName: "CS2", DurationMin: 40, PlayerIDs: []string{"own"}, PlayerNames: []string{"b0bben"}})

	for _, u := range []string{"own", "ida"} {
		b := ogBadgeT(t, nk, u)
		if b == nil || b.CrewID != "gc" || b.AtMs == 0 || b.Hidden {
			t.Fatalf("badge of %s = %+v, want one from gc, shown", u, b)
		}
	}
	if ogBadgeT(t, nk, "asker") != nil {
		t.Fatal("a join request got the badge")
	}
	// The m3llo+ code stays inactive.
	q := readQuestsT(t, nk, "gc")
	if len(q.PlusGranted) != 0 {
		t.Fatalf("plus_granted = %v, want empty", q.PlusGranted)
	}
	for k := range nk.storage {
		if strings.HasPrefix(k, UserPlusCollection+"/") {
			t.Fatalf("a user_plus record was written: %s", k)
		}
	}
	got, st := ogFlags(t, nk, "gc", "own")
	if !got["own"] || !got["ida"] || got["asker"] {
		t.Fatalf("og flags = %v, want own and ida", got)
	}
	if st.MyOGBadge != "shown" {
		t.Fatalf("my_og_badge = %q, want shown", st.MyOGBadge)
	}
}

func TestALaterMemberGetsNoBadgeFromThatCrew(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	ctx := context.Background()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	nk.addMember("gc", "late", "Late")
	questsMarkSession(ctx, testLogger(), nk, "gc", 2, GameSessionData{GameID: "g"})

	if ogBadgeT(t, nk, "late") != nil {
		t.Fatal("a member who joined after step 5 got the badge")
	}
	got, st := ogFlags(t, nk, "gc", "late")
	if !got["own"] || !got["ida"] || got["late"] {
		t.Fatalf("og flags = %v, want own and ida only", got)
	}
	if st.MyOGBadge != "" {
		t.Fatalf("my_og_badge of the late member = %q, want empty", st.MyOGBadge)
	}
}

func TestNoBadgeBeforeStep5(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	got, _ := ogFlags(t, nk, "gc", "own")
	if len(got) != 2 || got["own"] || got["ida"] {
		t.Fatalf("og flags = %v, want two members and no badge", got)
	}
}

// The badge is the user's: it shows in a crew where the user was not there
// at step 5, and it stays after the user leaves the crew it came from.
func TestTheBadgeGoesWithTheUserToEveryCrew(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk.groups["c2"] = &api.Group{Id: "c2", Name: "second"}
	nk.addMember("c2", "mira", "Mira")
	nk.setRole("c2", "mira", 0)
	nk.addMember("c2", "ida", "Ida")
	ctx := context.Background()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	got, st := ogFlags(t, nk, "c2", "ida")
	if !got["ida"] || got["mira"] {
		t.Fatalf("og flags in the second crew = %v, want ida only", got)
	}
	if st.MyOGBadge != "shown" {
		t.Fatalf("ida's own badge in the second crew = %q, want shown", st.MyOGBadge)
	}

	// ida leaves the crew the badge came from.
	var left []*api.GroupUserList_GroupUser
	for _, m := range nk.members["gc"] {
		if m.GetUser().GetId() != "ida" {
			left = append(left, m)
		}
	}
	nk.members["gc"] = left
	if got, _ := ogFlags(t, nk, "c2", "ida"); !got["ida"] {
		t.Fatal("ida lost the badge on leaving the crew it came from")
	}
}

// The badge is written once: step 5 of a second crew changes nothing.
func TestTheBadgeIsWrittenOnce(t *testing.T) {
	nk := giftsCrew(t)
	nk.addMember("c2", "ida", "Ida")
	nk.addMember("c2", "mira", "Mira")
	ctx := context.Background()
	if err := writeCrewQuests(ctx, nk, newCrewQuests("c2", "mira", 5), ""); err != nil {
		t.Fatal(err)
	}

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	first := ogBadgeT(t, nk, "ida")
	questsMarkSession(ctx, testLogger(), nk, "c2", 2, GameSessionData{GameID: "g"})
	again := ogBadgeT(t, nk, "ida")
	if first == nil || again == nil || *again != *first {
		t.Fatalf("ida's badge %+v became %+v, want it unchanged", first, again)
	}
	if b := ogBadgeT(t, nk, "mira"); b == nil || b.CrewID != "c2" {
		t.Fatalf("mira's badge = %+v, want one from c2", b)
	}
}

// The open crew hears that the gifts changed, so the client reloads the
// members and draws the badge at once.
func TestFirstSessionTellsTheOpenCrewOfTheBadge(t *testing.T) {
	nk := giftsCrew(t)
	openCrew("own", "gc")
	t.Cleanup(func() { removeCrewSubscriber("gc", "own") })
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()

	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})

	feedNotesMu.Lock()
	defer feedNotesMu.Unlock()
	for _, n := range feedNotes {
		if n.userID != "own" || n.code != NotifyCrewEvent || n.content["event"] != "crew_gifts" {
			continue
		}
		if d, ok := n.content["data"].(map[string]interface{}); ok && d["gift"] == "og" {
			return
		}
	}
	t.Fatalf("no crew_gifts event for the badge to the owner: %+v", feedNotes)
}

// Gift 4 of the quests: the cursors. A crew opens them for its members once
// step 4 is done. A crew with no quest record (made before quests) has them
// open, as it has the link and the emoji. Crew state says it, so the client
// can unlock the cursors for a user in any crew that has them.

func crewStateT(t *testing.T, nk *fakeQuestsNk, crewID string, members bool) *CrewState {
	t.Helper()
	InvalidateCrewState(crewID)
	st, err := ComputeCrewState(context.Background(), testLogger(), nk, crewID, members, "own")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestCursorsOpenOnceStep4IsDone(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	if st := crewStateT(t, nk, "gc", false); st.Cursors || st.ToSidebar().Cursors {
		t.Fatal("cursors open before step 4")
	}
	markStep(t, nk, "gc", func(q *CrewQuests) { q.Steps.Clip = &QuestClip{DoneMs: 1} })
	st := crewStateT(t, nk, "gc", false)
	if !st.Cursors {
		t.Fatal("cursors closed after step 4")
	}
	if !st.ToSidebar().Cursors {
		t.Fatal("the sidebar state does not carry the cursors")
	}
	if !crewStateT(t, nk, "gc", true).Cursors {
		t.Fatal("the full state with members does not carry the cursors")
	}
}

func TestCursorsOpenForACrewWithNoQuestRecord(t *testing.T) {
	nk := newFakeQuestsNk()
	nk.addMember("old", "own", "b0bben")
	nk.setRole("old", "own", 0)
	nk.groups["old"] = &api.Group{Id: "old", Name: "old crew"}
	if !crewStateT(t, nk, "old", false).Cursors {
		t.Fatal("a crew from before quests has the cursors open")
	}
}

// The first clip tells the open crew, and the cached crew state is new.
func TestFirstClipOpensTheCursorsInCrewStateAtOnce(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	ctx := context.Background()
	openCrew("own", "gc")
	t.Cleanup(func() { removeCrewSubscriber("gc", "own") })
	InvalidateCrewState("gc")
	if st, _ := ComputeCrewState(ctx, testLogger(), nk, "gc", false, "own"); st == nil || st.Cursors {
		t.Fatal("cursors open before step 4")
	}
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()

	questsMarkClip(ctx, testLogger(), nk, "gc", StoredClip{ClipID: "c1", ClipType: "voice", ActorID: "ida", ClipperName: "Ida", Ts: 1})

	// No InvalidateCrewState here: the cache must be new already.
	st, _ := ComputeCrewState(ctx, testLogger(), nk, "gc", false, "own")
	if st == nil || !st.Cursors {
		t.Fatal("the cached crew state still has the cursors closed")
	}
	feedNotesMu.Lock()
	defer feedNotesMu.Unlock()
	for _, n := range feedNotes {
		if n.userID != "own" || n.code != NotifyCrewEvent || n.content["event"] != "crew_gifts" {
			continue
		}
		if d, ok := n.content["data"].(map[string]interface{}); ok && d["gift"] == "cursors" {
			return
		}
	}
	t.Fatalf("no crew_gifts event for the cursors to the owner: %+v", feedNotes)
}

// Hide my badge: the user keeps the badge and does not show it. No crew's
// member payload has it, and the user can show it again.

func setOgHiddenT(t *testing.T, nk *fakeQuestsNk, user string, hidden bool) error {
	t.Helper()
	payload := `{"hidden":false}`
	if hidden {
		payload = `{"hidden":true}`
	}
	_, err := rpcT(t, SetOgBadgeHiddenRPC, nk, user, payload)
	return err
}

func badgeAndSecondCrew(t *testing.T) *fakeQuestsNk {
	t.Helper()
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk.groups["c2"] = &api.Group{Id: "c2", Name: "second"}
	nk.addMember("c2", "mira", "Mira")
	nk.setRole("c2", "mira", 0)
	nk.addMember("c2", "ida", "Ida")
	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	return nk
}

func TestAHiddenBadgeIsInNoCrewPayload(t *testing.T) {
	nk := badgeAndSecondCrew(t)
	if err := setOgHiddenT(t, nk, "ida", true); err != nil {
		t.Fatal(err)
	}
	for _, crew := range []string{"gc", "c2"} {
		got, _ := ogFlags(t, nk, crew, "own")
		if got["ida"] {
			t.Fatalf("crew %s shows ida's hidden badge", crew)
		}
	}
	if got, _ := ogFlags(t, nk, "gc", "own"); !got["own"] {
		t.Fatal("hiding ida's badge hid the owner's")
	}
	if _, st := ogFlags(t, nk, "c2", "ida"); st.MyOGBadge != "hidden" {
		t.Fatalf("ida's own badge = %q, want hidden", st.MyOGBadge)
	}
	if b := ogBadgeT(t, nk, "ida"); b == nil || !b.Hidden || b.CrewID != "gc" {
		t.Fatalf("ida's record = %+v, want the badge kept and hidden", b)
	}

	if err := setOgHiddenT(t, nk, "ida", false); err != nil {
		t.Fatal(err)
	}
	got, st := ogFlags(t, nk, "c2", "ida")
	if !got["ida"] || st.MyOGBadge != "shown" {
		t.Fatalf("after show: flags %v, own %q, want ida shown", got, st.MyOGBadge)
	}
}

func TestHidingWithNoBadgeIsRefused(t *testing.T) {
	nk := badgeAndSecondCrew(t)
	if err := setOgHiddenT(t, nk, "mira", true); err == nil {
		t.Fatal("mira has no badge, the hide is refused")
	}
	if ogBadgeT(t, nk, "mira") != nil {
		t.Fatal("a refused hide wrote a record")
	}
}

// The open crews of the user hear of the change, so the members reload.
func TestHidingTellsTheOpenCrewsOfTheUser(t *testing.T) {
	nk := badgeAndSecondCrew(t)
	openCrew("mira", "c2")
	t.Cleanup(func() { removeCrewSubscriber("c2", "mira") })
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()
	if err := setOgHiddenT(t, nk, "ida", true); err != nil {
		t.Fatal(err)
	}
	feedNotesMu.Lock()
	defer feedNotesMu.Unlock()
	for _, n := range feedNotes {
		if n.userID == "mira" && n.code == NotifyCrewEvent && n.content["crew_id"] == "c2" && n.content["event"] == "crew_gifts" {
			return
		}
	}
	t.Fatalf("no crew_gifts event to mira in c2: %+v", feedNotes)
}

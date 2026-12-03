package main

import (
	"context"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
)

// Gift 5 of the quests: the OG badge. Every member of the crew at the moment
// step 5 is done is a founder of that crew. A member who joins later is not.
// The tests use the default of crewHistoryGate (off): the badge has nothing
// to do with the inactive m3llo+ grant.

func founderFlags(t *testing.T, nk *fakeQuestsNk, crewID string) map[string]bool {
	t.Helper()
	InvalidateCrewState(crewID)
	st, err := ComputeCrewState(context.Background(), testLogger(), nk, crewID, true, "own")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range st.Members {
		out[m.UserID] = m.Founder
	}
	return out
}

func TestFirstSessionMakesEveryMemberAFounder(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	nk.addMember("gc", "asker", "Asker")
	nk.setRole("gc", "asker", 3) // a join request, not a member

	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g", GameName: "CS2", DurationMin: 40, PlayerIDs: []string{"own"}, PlayerNames: []string{"b0bben"}})

	q := readQuestsT(t, nk, "gc")
	if q.Steps.Session == nil {
		t.Fatal("step 5 is not done")
	}
	if strings.Join(q.Founders, ",") != "own,ida" {
		t.Fatalf("founders = %v, want [own ida]", q.Founders)
	}
	// The m3llo+ code stays inactive.
	if len(q.PlusGranted) != 0 {
		t.Fatalf("plus_granted = %v, want empty", q.PlusGranted)
	}
	for k := range nk.storage {
		if strings.HasPrefix(k, UserPlusCollection+"/") {
			t.Fatalf("a user_plus record was written: %s", k)
		}
	}
}

func TestALaterMemberIsNoFounder(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	ctx := context.Background()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	nk.addMember("gc", "late", "Late")
	// A second session does not write the step again, so the list stays.
	questsMarkSession(ctx, testLogger(), nk, "gc", 2, GameSessionData{GameID: "g"})

	q := readQuestsT(t, nk, "gc")
	if strings.Join(q.Founders, ",") != "own,ida" {
		t.Fatalf("founders = %v, want [own ida]", q.Founders)
	}
	got := founderFlags(t, nk, "gc")
	if !got["own"] || !got["ida"] || got["late"] {
		t.Fatalf("founder flags = %v, want own and ida only", got)
	}
}

func TestNoFounderBeforeStep5(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	got := founderFlags(t, nk, "gc")
	if len(got) != 2 || got["own"] || got["ida"] {
		t.Fatalf("founder flags = %v, want two members and no founder", got)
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
		if d, ok := n.content["data"].(map[string]interface{}); ok && d["gift"] == "founders" {
			return
		}
	}
	t.Fatalf("no crew_gifts event for the founders to the owner: %+v", feedNotes)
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

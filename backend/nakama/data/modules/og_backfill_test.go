package main

import (
	"context"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// The one-time backfill of the OG badge. A crew whose step 5 was done before
// the step owed the badge gives it to its members of today: no one knows who
// was a member that day. That is not the rule of a new step 5, where a member
// who joins later gets none. A crew with no quest record gets nothing: the
// code cannot tell a crew made before quests from one whose record write
// failed.

// doneBeforeDeploy is crew gc with step 5 done at 500 by the old grant: the
// record does not say og_step, and no one has the badge.
func doneBeforeDeploy(t *testing.T) *fakeQuestsNk {
	t.Helper()
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	markStep(t, nk, "gc", func(q *CrewQuests) {
		q.Steps.Session = &QuestSession{DoneMs: 500, GameID: "g"}
	})
	return nk
}

func backfillT(t *testing.T, nk runtime.NakamaModule) {
	t.Helper()
	StartOgBackfill(context.Background(), nk, testLogger())
}

func TestBackfillGivesTheMembersOfTodayTheBadge(t *testing.T) {
	nk := doneBeforeDeploy(t)
	nk.addMember("gc", "leo", "Leo") // joined after step 5

	backfillT(t, nk)

	for _, u := range []string{"own", "ida", "leo"} {
		b := ogBadgeT(t, nk, u)
		if b == nil || b.CrewID != "gc" || b.AtMs != 500 || b.Hidden {
			t.Fatalf("badge of %s = %+v, want gc at 500, shown", u, b)
		}
	}
}

func TestBackfillSkipsACrewWithQuestsNotDone(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	markStep(t, nk, "gc", func(q *CrewQuests) {
		q.Steps.Clip = &QuestClip{DoneMs: 400, ClipID: "c1"}
	})

	backfillT(t, nk)

	for _, u := range []string{"own", "ida"} {
		if b := ogBadgeT(t, nk, u); b != nil {
			t.Fatalf("%s got %+v from a crew with step 5 open", u, b)
		}
	}
}

// A crew with no quest record gets nothing: "made before quests" and "the
// record write failed" look the same.
func TestBackfillSkipsACrewWithNoQuestRecord(t *testing.T) {
	nk := newFakeQuestsNk()
	nk.groups["old"] = &api.Group{Id: "old", Name: "old crew"}
	nk.addMember("old", "own", "b0bben")
	nk.setRole("old", "own", 0)

	backfillT(t, nk)

	if b := ogBadgeT(t, nk, "own"); b != nil {
		t.Fatalf("a crew with no quest record gave %+v", b)
	}
}

// A second run changes nothing. A hidden badge stays hidden, and a badge from
// another crew stays as it is.
func TestBackfillKeepsTheBadgeAUserHas(t *testing.T) {
	nk := doneBeforeDeploy(t)
	ctx := context.Background()
	first := OgBadge{CrewID: "old", AtMs: 7, Hidden: true}
	if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: OgBadgeCollection, Key: OgBadgeKey, UserID: "own",
		Value: mustJSON(t, first), Version: "*", PermissionRead: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	backfillT(t, nk)
	ida := ogBadgeT(t, nk, "ida")
	backfillT(t, nk)

	if got := ogBadgeT(t, nk, "own"); got == nil || *got != first {
		t.Fatalf("own's badge = %+v, want %+v unchanged", got, first)
	}
	if again := ogBadgeT(t, nk, "ida"); ida == nil || again == nil || *again != *ida {
		t.Fatalf("ida's badge %+v became %+v on the second run", ida, again)
	}
}

// A crew whose step 5 owed the badge (og_step) keeps that rule: a member who
// joined later gets nothing from the backfill.
func TestBackfillLeavesACrewOfTheNewGrant(t *testing.T) {
	nk := giftsCrew(t)
	nk.groups["gc"] = &api.Group{Id: "gc", Name: "bob_test_26"}
	questsMarkSession(context.Background(), testLogger(), nk, "gc", 1, GameSessionData{GameID: "g"})
	nk.addMember("gc", "late", "Late")

	backfillT(t, nk)

	if b := ogBadgeT(t, nk, "late"); b != nil {
		t.Fatalf("the backfill gave a late member of a new crew %+v", b)
	}
}

// The marker: a run that ends writes it, and the next start does not run
// again. A run that fails half way writes none, so the next start runs.
func TestBackfillRunsOnceAndAgainAfterAFailure(t *testing.T) {
	base := doneBeforeDeploy(t)
	nk := newFlakyNk(base)
	nk.failMembers["gc"] = 1

	backfillT(t, nk)
	if b := ogBadgeT(t, base, "ida"); b != nil {
		t.Fatalf("ida got %+v with no member list", b)
	}

	// The next start: the member list works now.
	backfillT(t, nk)
	if b := ogBadgeT(t, base, "ida"); b == nil {
		t.Fatal("the start after a failed run did not give the badge")
	}

	// A crew done before the deploy shows up later (a restore): the marker
	// says the backfill is over, so nothing runs.
	base.addMember("c2", "mira", "Mira")
	base.groups["c2"] = &api.Group{Id: "c2", Name: "second"}
	q := newCrewQuests("c2", "mira", 5)
	q.Steps.Session = &QuestSession{DoneMs: 600}
	if err := writeCrewQuests(context.Background(), base, q, ""); err != nil {
		t.Fatal(err)
	}
	backfillT(t, nk)
	if b := ogBadgeT(t, base, "mira"); b != nil {
		t.Fatalf("a start after the marker ran the backfill again: %+v", b)
	}
}

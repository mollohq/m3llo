package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The one-time backfill of the OG badge: every account that is a member of a
// crew at the deploy gets the badge. No quest record or step 5 is needed. A
// lounge guest is never a member, and a user in no crew gets none. An account
// made after the cutoff gets none from the backfill: its badge comes from
// step 5 of its crew.

// backfillNk lists every crew, tells the disabled accounts, and can fail the
// member list of a crew once.
type backfillNk struct {
	*fakeQuestsNk
	disabled    map[string]bool
	failMembers map[string]int
}

func newBackfillNk() *backfillNk {
	return &backfillNk{fakeQuestsNk: newFakeQuestsNk(), disabled: map[string]bool{}, failMembers: map[string]int{}}
}

// GroupsList lists every crew in id order, in pages of limit.
func (f *backfillNk) GroupsList(_ context.Context, _, _ string, _ *int, _ *bool, limit int, cursor string) ([]*api.Group, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.groups)+len(f.members))
	seen := map[string]bool{}
	for id := range f.groups {
		seen[id] = true
		ids = append(ids, id)
	}
	for id := range f.members {
		if !seen[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor)
	}
	end := start + limit
	next := strconv.Itoa(end)
	if end >= len(ids) {
		end, next = len(ids), ""
	}
	var out []*api.Group
	for _, id := range ids[start:end] {
		out = append(out, &api.Group{Id: id})
	}
	return out, next, nil
}

func (f *backfillNk) AccountsGetId(_ context.Context, ids, _ []string) ([]*api.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*api.Account
	for _, id := range ids {
		u, ok := f.users[id]
		if !ok {
			continue
		}
		a := &api.Account{User: u}
		if f.disabled[id] {
			a.DisableTime = timestamppb.New(time.Now().Add(-time.Hour))
		}
		out = append(out, a)
	}
	return out, nil
}

func (f *backfillNk) GroupUsersList(ctx context.Context, id string, limit int, state *int, cursor string) ([]*api.GroupUserList_GroupUser, string, error) {
	if f.failMembers[id] > 0 {
		f.failMembers[id]--
		return nil, "", errors.New("database unavailable")
	}
	return f.fakeQuestsNk.GroupUsersList(ctx, id, limit, state, cursor)
}

// member adds a member made at the time made.
func (f *backfillNk) member(crewID, userID string, made time.Time) {
	f.addMember(crewID, userID, userID)
	f.users[userID].CreateTime = timestamppb.New(made)
}

var longAgo = time.Now().Add(-30 * 24 * time.Hour)

// backfillCutoff is the cutoff the backfill keeps, in ms, or 0.
func backfillCutoff(t *testing.T, nk *backfillNk) int64 {
	t.Helper()
	nk.mu.Lock()
	v, ok := nk.storage[fakeStorageKey(OgBackfillCollection, OgBackfillKey, SystemUserID)]
	nk.mu.Unlock()
	if !ok {
		return 0
	}
	var rec struct {
		CutoffMs int64 `json:"cutoff_ms"`
	}
	if err := json.Unmarshal([]byte(v), &rec); err != nil {
		t.Fatal(err)
	}
	return rec.CutoffMs
}

func runBackfill(nk runtime.NakamaModule) {
	StartOgBackfill(context.Background(), nk, testLogger())
}

func TestBackfillGivesEveryCrewMemberTheBadge(t *testing.T) {
	nk := newBackfillNk()
	// A crew with quests not finished, and one with no quest record.
	nk.member("gc", "own", longAgo)
	nk.member("gc", "ida", longAgo)
	nk.setRole("gc", "own", 0)
	questsCreate(context.Background(), testLogger(), nk, "gc", "own")
	nk.member("old", "max", longAgo)
	// A user in no crew.
	nk.users["solo"] = &api.User{Id: "solo", CreateTime: timestamppb.New(longAgo)}

	runBackfill(nk)

	cutoff := backfillCutoff(t, nk)
	if cutoff == 0 {
		t.Fatal("no cutoff kept")
	}
	for _, u := range []string{"own", "ida", "max"} {
		b := ogBadgeT(t, nk.fakeQuestsNk, u)
		if b == nil || b.CrewID == "" || b.AtMs != cutoff || b.Hidden {
			t.Fatalf("badge of %s = %+v, want one at the cutoff %d, shown", u, b, cutoff)
		}
	}
	if b := ogBadgeT(t, nk.fakeQuestsNk, "solo"); b != nil {
		t.Fatalf("a user in no crew got %+v", b)
	}
}

func TestBackfillSkipsJoinRequestsTheSystemUserAndDisabledAccounts(t *testing.T) {
	nk := newBackfillNk()
	nk.member("gc", "own", longAgo)
	nk.member("gc", "asker", longAgo)
	nk.setRole("gc", "asker", 3)
	nk.member("gc", SystemUserID, longAgo)
	nk.member("gc", "banned", longAgo)
	nk.disabled["banned"] = true

	runBackfill(nk)

	if ogBadgeT(t, nk.fakeQuestsNk, "own") == nil {
		t.Fatal("the member got no badge")
	}
	for _, u := range []string{"asker", SystemUserID, "banned"} {
		if b := ogBadgeT(t, nk.fakeQuestsNk, u); b != nil {
			t.Fatalf("%s got %+v", u, b)
		}
	}
}

// Every page of crews and of members.
func TestBackfillReadsEveryPage(t *testing.T) {
	nk := newBackfillNk()
	for i := 0; i < 105; i++ {
		nk.member(fmt.Sprintf("c%03d", i), fmt.Sprintf("u%03d", i), longAgo)
	}
	for i := 0; i < 120; i++ {
		nk.member("big", fmt.Sprintf("b%03d", i), longAgo)
	}

	runBackfill(nk)

	for _, u := range []string{"u000", "u104", "b000", "b119"} {
		if ogBadgeT(t, nk.fakeQuestsNk, u) == nil {
			t.Fatalf("%s got no badge", u)
		}
	}
}

// An account made after the cutoff gets none, also on the run after a failed
// one: that run keeps the first cutoff.
func TestBackfillSkipsAnAccountMadeAfterTheCutoff(t *testing.T) {
	nk := newBackfillNk()
	nk.member("gc", "own", longAgo)
	nk.member("gc", "new", time.Now().Add(time.Hour))
	nk.failMembers["gc"] = 1

	runBackfill(nk)
	first := backfillCutoff(t, nk)
	if first == 0 {
		t.Fatal("no cutoff before the first user")
	}
	if ogBadgeT(t, nk.fakeQuestsNk, "own") != nil {
		t.Fatal("a badge with no member list")
	}

	nk.member("gc", "later", time.Now().Add(2*time.Hour))
	runBackfill(nk)

	if got := backfillCutoff(t, nk); got != first {
		t.Fatalf("cutoff %d became %d", first, got)
	}
	if ogBadgeT(t, nk.fakeQuestsNk, "own") == nil {
		t.Fatal("the second run gave no badge")
	}
	for _, u := range []string{"new", "later"} {
		if b := ogBadgeT(t, nk.fakeQuestsNk, u); b != nil {
			t.Fatalf("%s, made after the cutoff, got %+v", u, b)
		}
	}
}

// A second run changes nothing, and a badge a user has stays as it is.
func TestBackfillKeepsTheBadgeAUserHas(t *testing.T) {
	nk := newBackfillNk()
	nk.member("gc", "own", longAgo)
	nk.member("gc", "ida", longAgo)
	ctx := context.Background()
	first := OgBadge{CrewID: "old", AtMs: 7, Hidden: true}
	if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: OgBadgeCollection, Key: OgBadgeKey, UserID: "own",
		Value: mustJSON(t, first), Version: "*", PermissionRead: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	runBackfill(nk)
	ida := ogBadgeT(t, nk.fakeQuestsNk, "ida")
	// Even with the marker gone, a run changes nothing.
	nk.mu.Lock()
	delete(nk.storage, fakeStorageKey(OgBackfillCollection, OgBackfillKey, SystemUserID))
	nk.mu.Unlock()
	runBackfill(nk)

	if got := ogBadgeT(t, nk.fakeQuestsNk, "own"); got == nil || *got != first {
		t.Fatalf("own's badge = %+v, want %+v unchanged", got, first)
	}
	if again := ogBadgeT(t, nk.fakeQuestsNk, "ida"); ida == nil || again == nil || *again != *ida {
		t.Fatalf("ida's badge %+v became %+v", ida, again)
	}
}

// The marker: a start after a run that ended does nothing.
func TestBackfillRunsOnce(t *testing.T) {
	nk := newBackfillNk()
	nk.member("gc", "own", longAgo)
	runBackfill(nk)

	nk.member("c2", "mira", longAgo)
	runBackfill(nk)

	if b := ogBadgeT(t, nk.fakeQuestsNk, "mira"); b != nil {
		t.Fatalf("a start after the marker ran again: %+v", b)
	}
}

// After the backfill, a new crew gets the badge from its step 5.
func TestStep5GivesTheBadgeAfterTheBackfill(t *testing.T) {
	nk := newBackfillNk()
	nk.member("gc", "own", longAgo)
	runBackfill(nk)

	nk.member("n1", "neo", time.Now().Add(time.Hour))
	nk.member("n1", "nia", time.Now().Add(time.Hour))
	nk.setRole("n1", "neo", 0)
	nk.groups["n1"] = &api.Group{Id: "n1", Name: "new crew"}
	questsCreate(context.Background(), testLogger(), nk, "n1", "neo")
	questsMarkSession(context.Background(), testLogger(), nk, "n1", 900, GameSessionData{GameID: "g"})

	for _, u := range []string{"neo", "nia"} {
		if b := ogBadgeT(t, nk.fakeQuestsNk, u); b == nil || b.CrewID != "n1" {
			t.Fatalf("badge of %s = %+v, want one from n1", u, b)
		}
	}
}

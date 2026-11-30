package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The Crew history gate (crewHistoryGate). It is off: every member of a crew
// reads every week of Crew history, and step 5 of the quests grants nothing.
// The new tests of this file use the default of the switch, so a flip of the
// default turns them red. The tests of the locked-week code set the gate on
// with withCrewHistoryGate.

// withCrewHistoryGate sets the gate for one test and puts it back after.
func withCrewHistoryGate(t *testing.T, on bool) {
	t.Helper()
	prev := crewHistoryGate
	crewHistoryGate = on
	t.Cleanup(func() { crewHistoryGate = prev })
}

// The default is pinned: a flip is a deliberate change of this test.
func TestCrewHistoryGateIsOffByDefault(t *testing.T) {
	if crewHistoryGate {
		t.Fatal("crewHistoryGate = true, want false: the clients no longer draw a locked week")
	}
}

// gateCrew is a crew of Ann (u1, no user_plus record), Bo (u2, a live
// record) and Cy (u3, an expired record), with Crew history in the weeks
// before now. Every week is far enough back to be outside the free window.
func gateCrew(t *testing.T) (*fakeQuestsNk, func(week, day, hour int) int64) {
	t.Helper()
	const crew = "gate"
	nk := hCrew(t, crew)
	nk.addMember(crew, "u3", "Cy")
	nk.put(UserPlusCollection, "u3", SystemUserID, UserPlus{UntilMs: time.Now().Add(-24 * time.Hour).UnixMilli(), Source: "test"})
	now := time.Now().UnixMilli()
	at := func(week, day, hour int) int64 {
		return weekStartOf(now) + int64(week)*7*hDay + int64(day)*hDay + int64(hour)*hHour
	}
	nk.groups[crew] = &api.Group{Id: crew, CreateTime: timestamppb.New(time.UnixMilli(at(-20, 0, 0)))}

	// The free window: one clip, and the recap of last week on the board.
	hClip(t, nk, crew, StoredClip{ClipID: "now", ActorID: "u1", Ts: now - hHour, DurationSeconds: 9, MediaURL: "https://m.test/now.mp4"})
	hRecap(t, nk, crew, WeeklyRecapData{WeekStart: at(-1, 0, 0), TotalHangoutMin: 90, TotalMin: 90})

	// Week -2: a game clip, a voice clip, a stream with snapshots, a game
	// session and a recap.
	hClip(t, nk, crew, StoredClip{ClipID: "ga", ActorID: "u2", ClipType: clipTypeGame, Ts: at(-2, 1, 20), DurationSeconds: 30,
		Game: "CS2", Width: 1280, Height: 720, PosterURL: "https://m.test/ga.jpg", MediaURL: "https://m.test/ga.mp4"})
	hClip(t, nk, crew, StoredClip{ClipID: "va", ActorID: "u1", Ts: at(-2, 2, 20), DurationSeconds: 12, MediaURL: "https://m.test/va.mp4"})
	hStream(t, nk, crew, "st", "u1", at(-2, 3, 20), 40, "https://m.test/st/1.jpg")
	hGameSession(t, nk, crew, "g2", "u2", at(-2, 4, 20), 60)
	hRecap(t, nk, crew, WeeklyRecapData{WeekStart: at(-2, 0, 0), TotalGameMin: 60, TotalMin: 60, TopGame: "CS2"})
	// Week -3: game sessions and nothing else.
	hGameSession(t, nk, crew, "g3a", "u1", at(-3, 1, 20), 30)
	hGameSession(t, nk, crew, "g3b", "u2", at(-3, 5, 20), 45)
	// Week -4: one voice clip.
	hClip(t, nk, crew, StoredClip{ClipID: "v4", ActorID: "u2", Ts: at(-4, 2, 20), DurationSeconds: 7, MediaURL: "https://m.test/v4.mp4"})
	// Week -5: a recap and nothing else.
	hRecap(t, nk, crew, WeeklyRecapData{WeekStart: at(-5, 0, 0), TotalHangoutMin: 30, TotalMin: 30})
	// Week -6: a game session alone. Week -7: a stream alone.
	hGameSession(t, nk, crew, "g6", "u1", at(-6, 2, 20), 50)
	hStream(t, nk, crew, "st7", "u2", at(-7, 2, 20), 25, "https://m.test/st7/1.jpg")
	return nk, at
}

// gateFeed calls the crew_feed RPC as viewer. It returns the zones and the
// raw JSON of the response.
func gateFeed(t *testing.T, nk runtime.NakamaModule, viewer string, before int64) (FeedZones, string) {
	t.Helper()
	out, err := CrewFeedRPC(ctxWithUser(viewer), testLogger(), nil, nk, fmt.Sprintf(`{"crew_id":"gate","history_before":%d}`, before))
	if err != nil {
		t.Fatalf("crew_feed as %s: %v", viewer, err)
	}
	var resp struct {
		Zones FeedZones `json:"zones"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Zones, out
}

// gateHistoryPages reads every page of Crew history as viewer. It returns
// one raw JSON history per page and the zones of each page.
func gateHistoryPages(t *testing.T, nk runtime.NakamaModule, viewer string) ([]string, []FeedZones) {
	t.Helper()
	var raws []string
	var pages []FeedZones
	for before := int64(0); len(pages) < 10; {
		z, _ := gateFeed(t, nk, viewer, before)
		raws = append(raws, hJSON(t, map[string]interface{}{"plus": z.Plus, "history": z.History, "history_next": z.HistoryNext}))
		pages = append(pages, z)
		if z.HistoryNext == 0 {
			break
		}
		before = z.HistoryNext
	}
	return raws, pages
}

// A member with no user_plus record reads every week open, through the RPC,
// in pages of four.
func TestCrewFeedGateOffEveryMemberReadsEveryWeekOpen(t *testing.T) {
	useHistoryStoreReads(t)
	nk, at := gateCrew(t)

	z, raw := gateFeed(t, nk, "u1", 0)
	if !z.Plus || !strings.Contains(raw, `"plus":true`) {
		t.Fatalf("plus = %t, want true for a member with no user_plus record", z.Plus)
	}
	hSameLines(t, "page 1", hWeeksAt(z.History, at), []string{
		"week-2 locked=false teasers=0 recap=yes items=[clip:ev_ga clip:ev_va session-preview:ev_st session:g2]",
		"week-3 locked=false teasers=0 recap=no items=[session:g3b session:g3a]",
		"week-4 locked=false teasers=0 recap=no items=[clip:ev_v4]",
		"week-5 locked=false teasers=0 recap=yes items=[]",
	})
	if z.HistoryNext != at(-5, 0, 0) {
		t.Fatalf("history_next = %d, want the start of week -5 (%d)", z.HistoryNext, at(-5, 0, 0))
	}
	history := hJSON(t, z.History)
	for _, url := range []string{"https://m.test/ga.mp4", "https://m.test/ga.jpg", "https://m.test/va.mp4", "https://m.test/st/1.jpg", "https://m.test/v4.mp4"} {
		if !strings.Contains(history, url) {
			t.Fatalf("history has no %s: %s", url, history)
		}
	}
	if strings.Contains(history, `"teasers"`) || strings.Contains(history, `"locked":true`) {
		t.Fatalf("history holds a locked week or teasers: %s", history)
	}

	z, _ = gateFeed(t, nk, "u1", z.HistoryNext)
	hSameLines(t, "page 2", hWeeksAt(z.History, at), []string{
		"week-6 locked=false teasers=0 recap=no items=[session:g6]",
		"week-7 locked=false teasers=0 recap=no items=[session-preview:ev_st7]",
	})
	if z.HistoryNext != 0 || !z.Plus {
		t.Fatalf("page 2: history_next = %d plus = %t, want 0 and true", z.HistoryNext, z.Plus)
	}
}

// hWeeksAt is one line for each week of history, numbered from the week of
// now as `at` counts it.
func hWeeksAt(weeks []ZoneHistoryWeek, at func(week, day, hour int) int64) []string {
	out := make([]string, 0, len(weeks))
	for _, w := range weeks {
		recap := "no"
		if w.Recap != nil {
			recap = "yes"
		}
		out = append(out, fmt.Sprintf("week%+d locked=%t teasers=%d recap=%s items=[%s]",
			(w.WeekStart-at(0, 0, 0))/(7*hDay), w.Locked, len(w.Teasers), recap, hEntries(w.Items)))
	}
	return out
}

// A member with an expired user_plus record and one with a live record read
// the same history as a member with none.
func TestCrewFeedGateOffUserPlusRecordMakesNoDifference(t *testing.T) {
	useHistoryStoreReads(t)
	nk, _ := gateCrew(t)
	none, _ := gateHistoryPages(t, nk, "u1")
	for _, viewer := range []string{"u2", "u3"} {
		got, _ := gateHistoryPages(t, nk, viewer)
		if len(got) != len(none) {
			t.Fatalf("viewer %s: %d pages, the member with no record %d", viewer, len(got), len(none))
		}
		for i := range none {
			if got[i] != none[i] {
				t.Fatalf("viewer %s page %d differs\n got  %s\nnone  %s", viewer, i+1, got[i], none[i])
			}
		}
	}
	if len(none) != 2 {
		t.Fatalf("%d pages, want 2", len(none))
	}
}

// Step 5 with the gate off: the step is done and the open crew hears of it,
// as today. No user_plus record is written and plus_granted stays empty.
func TestFirstSessionGateOffMarksTheStepAndGrantsNothing(t *testing.T) {
	nk := giftsCrew(t)
	ctx := context.Background()
	openCrew("own", "gc")
	t.Cleanup(func() { removeCrewSubscriber("gc", "own") })
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()

	questsMarkSession(ctx, testLogger(), nk, "gc", 1, GameSessionData{GameID: "g", GameName: "CS2", DurationMin: 40, PlayerIDs: []string{"own"}, PlayerNames: []string{"b0bben"}})

	q := readQuestsT(t, nk, "gc")
	if q.Steps.Session == nil || q.Steps.Session.GameName != "CS2" || q.Steps.Session.Minutes != 40 {
		t.Fatalf("step 5 = %+v, want done", q.Steps.Session)
	}
	if len(q.PlusGranted) != 0 {
		t.Fatalf("plus_granted = %v, want empty", q.PlusGranted)
	}
	for k := range nk.storage {
		if strings.HasPrefix(k, UserPlusCollection+"/") {
			t.Fatalf("a user_plus record was written: %s", k)
		}
	}
	got := feedChangedTo("own")
	if len(got) != 1 || got[0].content["crew_id"] != "gc" || got[0].content["reason"] != "quest" {
		t.Fatalf("feed_changed to the owner = %+v, want one for the quest", got)
	}
}

// The store reads of one crew_feed call with the gate off: a member with no
// user_plus record reads every week whole, the 15-read path of
// TestCrewFeedLoadQueryCount.
func TestCrewFeedLoadQueryCountGateOff(t *testing.T) {
	store := useHistoryStoreReads(t)
	nk := hCrew(t, "big")
	now := time.Now().UnixMilli()
	seedLargeCrewRows(t, store, "big", now)
	counter := newQueryCounter(store)
	useLedger(t, counter)
	deep := weekStartOf(now) - 104*7*hDay
	for _, before := range []int64{0, deep} {
		counter.reset()
		out, err := CrewFeedRPC(ctxWithUser("u1"), testLogger(), nil, nk, fmt.Sprintf(`{"crew_id":"big","history_before":%d}`, before))
		if err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Zones FeedZones `json:"zones"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil {
			t.Fatal(err)
		}
		queries, rows := counter.total()
		t.Logf("before %d: %d rows, %d queries: %s", before, rows, queries, counter)
		if queries != 15 || rows > 260 {
			t.Fatalf("before %d: %d queries and %d rows, want 15 queries and at most 260 rows: %s", before, queries, rows, counter)
		}
		if w := resp.Zones.History[1]; w.Locked || len(w.Items) < 15 {
			t.Fatalf("before %d: second week %+v, want open", before, w)
		}
	}
}

// Access is not widened: a user who is not a member of the crew is refused,
// with the gate off and on, with and without a user_plus record.
func TestCrewFeedRefusesANonMemberWithTheGateOffAndOn(t *testing.T) {
	useHistoryStoreReads(t)
	nk, _ := gateCrew(t)
	nk.put(UserPlusCollection, "rich", SystemUserID, UserPlus{UntilMs: time.Now().Add(24 * time.Hour).UnixMilli(), Source: "test"})
	check := func(label string) {
		t.Helper()
		for _, viewer := range []string{"stranger", "rich"} {
			for _, before := range []int64{0, weekStartOf(time.Now().UnixMilli()) - 5*7*hDay} {
				out, err := CrewFeedRPC(ctxWithUser(viewer), testLogger(), nil, nk, fmt.Sprintf(`{"crew_id":"gate","history_before":%d}`, before))
				if errCode(err) != 7 || out != "" {
					t.Fatalf("%s: %s before %d: out=%q err=%v, want code 7 and no payload", label, viewer, before, out, err)
				}
			}
		}
	}
	check("default")
	withCrewHistoryGate(t, true)
	check("gate on")
}

// The invite page (guest_crew_feed) does not pass through the gate. It
// returns the same payload with the gate on and off, and holds no week, no
// history item and no media URL.
func TestGuestCrewFeedIsTheSameWithTheGateOnAndOff(t *testing.T) {
	useHistoryStoreReads(t)
	nk := seedGuestCrew()
	now := time.Now().UnixMilli()
	week := weekStartOf(now)
	hClip(t, nk, testGuestCrew, StoredClip{ClipID: "old", ActorID: testAliceID, ClipperName: "alice", ClipType: clipTypeGame, Game: "CS2",
		Ts: week - 3*7*hDay, DurationSeconds: 20, PosterURL: "https://m.test/old.jpg", MediaURL: "https://m.test/old.mp4"})
	hClip(t, nk, testGuestCrew, StoredClip{ClipID: "new", ActorID: testBobID, ClipperName: "bob", Ts: now - hHour, DurationSeconds: 9, MediaURL: "https://m.test/new.mp4"})
	hRecap(t, nk, testGuestCrew, WeeklyRecapData{WeekStart: week - 2*7*hDay, TotalHangoutMin: 40, TotalMin: 40})
	if err := AppendCrewEvent(context.Background(), nk, testGuestCrew, CrewEvent{ID: "gs_old", CrewID: testGuestCrew, Type: "game_session", ActorID: testAliceID,
		Timestamp: week - 3*7*hDay, Data: GameSessionData{GameName: "CS2", DurationMin: 30, PlayerIDs: []string{testAliceID}, PlayerNames: []string{"alice"}}}); err != nil {
		t.Fatal(err)
	}

	withCrewHistoryGate(t, false)
	off := callGuestCrewFeed(t, nk)
	withCrewHistoryGate(t, true)
	on := callGuestCrewFeed(t, nk)
	if off != on {
		t.Fatalf("guest_crew_feed differs with the gate\noff %s\non  %s", off, on)
	}
	var v interface{}
	if err := json.Unmarshal([]byte(off), &v); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"history", "history_next", "week_start", "items", "teasers", "locked", "plus", "media_url", "poster_url", "snapshot_urls"} {
		if p, ok := findJSONKey(v, key, ""); ok {
			t.Fatalf("guest_crew_feed has %s: %s", p, off)
		}
	}
	if strings.Contains(off, "https://m.test/") {
		t.Fatalf("guest_crew_feed holds a media URL: %s", off)
	}
}

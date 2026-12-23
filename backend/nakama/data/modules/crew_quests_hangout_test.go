package main

import (
	"context"
	"testing"
	"time"
)

// Quest step 5 for a crew with no PC: a voice hangout of 20 minutes or more
// with two or more members marks the session step (questsMarkHangout).

// hangoutCrew is a crew of own and ida with a quest record and the voice
// state reset.
func hangoutCrew(t *testing.T) *fakeQuestsNk {
	t.Helper()
	nk, _, _ := newVoiceTest(t)
	nk.addMember("crew", "own", "b0bben")
	nk.addMember("crew", "ida", "Ida")
	return nk
}

// hangout seats the users in one room, moves the session back by minutes,
// and makes every one leave. The last leave ends the session.
func hangout(t *testing.T, nk *fakeQuestsNk, minutes int, users ...string) {
	t.Helper()
	for _, u := range users {
		joinT(t, nk, "crew", "ch", u, false)
	}
	if !backdateVoiceSession("ch", time.Duration(minutes)*time.Minute) {
		t.Fatal("the channel has no voice session")
	}
	for _, u := range users {
		voiceLeaveInternal(context.Background(), testLogger(), nk, u)
	}
}

func TestQuestsHangoutOf19MinutesDoesNotCount(t *testing.T) {
	nk := hangoutCrew(t)
	hangout(t, nk, 19, "own", "ida")
	if s := readQuestsT(t, nk, "crew").Steps.Session; s != nil {
		t.Fatalf("a 19 minute hangout counted: %+v", s)
	}
}

func TestQuestsHangoutOf20MinutesWithTwoMembersMarksTheSession(t *testing.T) {
	nk := hangoutCrew(t)
	hangout(t, nk, 20, "own", "ida")
	s := readQuestsT(t, nk, "crew").Steps.Session
	if s == nil || s.DoneMs == 0 || s.Minutes != 20 {
		t.Fatalf("session = %+v, want a 20 minute hangout", s)
	}
	if s.GameID != "" || s.GameName != "" || s.GameIGDBID != 0 {
		t.Fatalf("a hangout has no game: %+v", s)
	}
	if len(s.UserIDs) != 2 || s.UserIDs[0] != "ida" || s.UserIDs[1] != "own" || s.Names[0] != "ida" {
		t.Fatalf("people = %v %v, want ida and own", s.UserIDs, s.Names)
	}
}

func TestQuestsHangoutGivesTheOgBadge(t *testing.T) {
	nk := hangoutCrew(t)
	nk.addMember("crew", "phil", "Phil") // a member who is not in the call
	hangout(t, nk, 25, "own", "ida")
	for _, u := range []string{"own", "ida", "phil"} {
		b := ogBadgeT(t, nk, u)
		if b == nil || b.CrewID != "crew" || b.AtMs == 0 {
			t.Fatalf("badge of %s = %+v, want one from crew", u, b)
		}
	}
	if q := readQuestsT(t, nk, "crew"); len(q.OgOwed) != 0 {
		t.Fatalf("og_owed = %v, want empty after the grant", q.OgOwed)
	}
}

func TestQuestsHangoutAloneDoesNotCount(t *testing.T) {
	nk := hangoutCrew(t)
	hangout(t, nk, 45, "own")
	if s := readQuestsT(t, nk, "crew").Steps.Session; s != nil {
		t.Fatalf("one member alone counted: %+v", s)
	}
}

func TestQuestsHangoutWithAGuestDoesNotCount(t *testing.T) {
	nk := hangoutCrew(t)
	joinT(t, nk, "crew", "ch", "own", false)
	joinT(t, nk, "crew", "ch", "guest:abc", true)
	if !backdateVoiceSession("ch", 45*time.Minute) {
		t.Fatal("the channel has no voice session")
	}
	voiceLeaveInternal(context.Background(), testLogger(), nk, "guest:abc")
	voiceLeaveInternal(context.Background(), testLogger(), nk, "own")
	if s := readQuestsT(t, nk, "crew").Steps.Session; s != nil {
		t.Fatalf("a member and a guest counted: %+v", s)
	}
}

func TestQuestsHangoutCountsOnlyTheTimeTogether(t *testing.T) {
	// own sits alone for 30 minutes, then ida joins for a moment.
	nk := hangoutCrew(t)
	joinT(t, nk, "crew", "ch", "own", false)
	if !backdateVoiceSession("ch", 30*time.Minute) {
		t.Fatal("the channel has no voice session")
	}
	joinT(t, nk, "crew", "ch", "ida", false)
	voiceLeaveInternal(context.Background(), testLogger(), nk, "ida")
	voiceLeaveInternal(context.Background(), testLogger(), nk, "own")
	if s := readQuestsT(t, nk, "crew").Steps.Session; s != nil {
		t.Fatalf("time alone counted as a hangout: %+v", s)
	}
}

func TestQuestsHangoutIsWrittenOnce(t *testing.T) {
	nk := hangoutCrew(t)
	hangout(t, nk, 20, "own", "ida")
	first := *readQuestsT(t, nk, "crew").Steps.Session
	hangout(t, nk, 90, "own", "ida")
	questsMarkSession(context.Background(), testLogger(), nk, "crew", time.Now().UnixMilli(), GameSessionData{GameID: "cs2", GameName: "CS2", DurationMin: 60})
	s := readQuestsT(t, nk, "crew").Steps.Session
	if s == nil || s.DoneMs != first.DoneMs || s.Minutes != 20 || s.GameID != "" {
		t.Fatalf("session = %+v, want the first hangout kept", s)
	}
}

func TestQuestsHangoutDoesNotReplaceAGameSession(t *testing.T) {
	nk := hangoutCrew(t)
	questsMarkSession(context.Background(), testLogger(), nk, "crew", 30, GameSessionData{GameID: "cs2", GameName: "CS2", DurationMin: 60})
	hangout(t, nk, 40, "own", "ida")
	s := readQuestsT(t, nk, "crew").Steps.Session
	if s == nil || s.GameID != "cs2" || s.DoneMs != 30 {
		t.Fatalf("session = %+v, want the game session kept", s)
	}
}

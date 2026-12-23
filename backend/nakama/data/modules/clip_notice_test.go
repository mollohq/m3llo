package main

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// The clip notice: a voice clip tells the other members in the clipper's
// voice room, within the rate limit (clip_notice.go).

// clipNoticeCrew is a crew of own, ida and phil with the voice state, the
// notes and the rate limit reset. The clock is fixed and tests move it.
func clipNoticeCrew(t *testing.T) (*fakeQuestsNk, *time.Time) {
	t.Helper()
	nk, _, _ := newVoiceTest(t)
	for _, u := range []string{"own", "ida", "phil"} {
		nk.addMember("crew", u, u)
	}
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()
	now := time.Date(2026, time.December, 13, 20, 0, 0, 0, time.UTC)
	oldNow := clipNoticeNow
	clipNoticeNow = func() time.Time { return now }
	clipNoticeMu.Lock()
	clipNoticeLast = map[string]time.Time{}
	clipNoticeMu.Unlock()
	t.Cleanup(func() { clipNoticeNow = oldNow })
	return nk, &now
}

func postClipT(t *testing.T, nk *fakeQuestsNk, userID, clipID, clipType string) {
	t.Helper()
	payload := fmt.Sprintf(`{"crew_id":"crew","clip_id":%q,"clip_type":%q,"duration_seconds":29.6}`, clipID, clipType)
	if clipType == clipTypeGame {
		payload = fmt.Sprintf(`{"crew_id":"crew","clip_id":%q,"clip_type":"game","duration_seconds":30,"game":"CS2","width":1280,"height":720}`, clipID)
	}
	if _, err := PostClipRPC(ctxWithUser(userID), testLogger(), nil, nk, payload); err != nil {
		t.Fatalf("post_clip %s: %v", clipID, err)
	}
}

func clipNoticesTo(userID string) []sentNote {
	feedNotesMu.Lock()
	defer feedNotesMu.Unlock()
	var out []sentNote
	for _, n := range feedNotes {
		if n.userID == userID && n.code == NotifyVoiceClipped {
			out = append(out, n)
		}
	}
	return out
}

func TestClipNoticeGoesToTheOthersInTheRoom(t *testing.T) {
	nk, _ := clipNoticeCrew(t)
	joinT(t, nk, "crew", "ch", "own", false)
	joinT(t, nk, "crew", "ch", "ida", false)
	joinT(t, nk, "crew", "ch2", "phil", false) // another room of the crew
	joinT(t, nk, "crew", "ch", "guest:abc", true)

	postClipT(t, nk, "own", "c1", clipTypeVoice)

	got := clipNoticesTo("ida")
	if len(got) != 1 {
		t.Fatalf("ida got %d notices, want 1", len(got))
	}
	c := got[0].content
	if c["crew_id"] != "crew" || c["channel_id"] != "ch" || c["clip_id"] != "c1" ||
		c["clipper_id"] != "own" || c["clipper_name"] != "own" || c["seconds"] != 30 {
		t.Fatalf("notice = %v", c)
	}
	if n := len(clipNoticesTo("own")); n != 0 {
		t.Fatalf("the clipper got %d notices, want 0", n)
	}
	if n := len(clipNoticesTo("phil")); n != 0 {
		t.Fatalf("a member in another room got %d notices, want 0", n)
	}
	if n := len(clipNoticesTo("guest:abc")); n != 0 {
		t.Fatalf("a guest got %d notices, want 0", n)
	}
}

func TestClipNoticeIsRateLimitedForEachClipperInARoom(t *testing.T) {
	nk, now := clipNoticeCrew(t)
	joinT(t, nk, "crew", "ch", "own", false)
	joinT(t, nk, "crew", "ch", "ida", false)

	postClipT(t, nk, "own", "c1", clipTypeVoice)
	*now = now.Add(59 * time.Second)
	postClipT(t, nk, "own", "c2", clipTypeVoice)
	if n := len(clipNoticesTo("ida")); n != 1 {
		t.Fatalf("two clips in 59 s: ida got %d notices, want 1", n)
	}

	// Another clipper in the room has their own limit.
	postClipT(t, nk, "ida", "c3", clipTypeVoice)
	if n := len(clipNoticesTo("own")); n != 1 {
		t.Fatalf("ida's first clip: own got %d notices, want 1", n)
	}

	*now = now.Add(1 * time.Second)
	postClipT(t, nk, "own", "c4", clipTypeVoice)
	if n := len(clipNoticesTo("ida")); n != 2 {
		t.Fatalf("a clip 60 s after the first: ida got %d notices, want 2", n)
	}
}

func TestClipNoticeNeedsAVoiceClipAndARoom(t *testing.T) {
	nk, _ := clipNoticeCrew(t)
	// The clipper is in no voice room.
	joinT(t, nk, "crew", "ch", "ida", false)
	postClipT(t, nk, "own", "c1", clipTypeVoice)
	if n := len(clipNoticesTo("ida")); n != 0 {
		t.Fatalf("a clip from outside the room: ida got %d notices, want 0", n)
	}

	// A game clip sends no notice.
	joinT(t, nk, "crew", "ch", "own", false)
	postClipT(t, nk, "own", "g1", clipTypeGame)
	if n := len(clipNoticesTo("ida")); n != 0 {
		t.Fatalf("a game clip: ida got %d notices, want 0", n)
	}

	// Alone in the room: nobody to tell, and the limit is not taken.
	voiceLeaveInternal(context.Background(), testLogger(), nk, "ida")
	postClipT(t, nk, "own", "c2", clipTypeVoice)
	joinT(t, nk, "crew", "ch", "ida", false)
	postClipT(t, nk, "own", "c3", clipTypeVoice)
	if n := len(clipNoticesTo("ida")); n != 1 {
		t.Fatalf("the first clip with ida in the room: ida got %d notices, want 1", n)
	}
}

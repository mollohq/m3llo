package main

import (
	"context"
	"reflect"
	"testing"
)

func postedClip(t *testing.T, nk *fakeGuestNk, crew, clipID string) StoredClip {
	t.Helper()
	doc, _ := readClipsDoc(context.Background(), nk, crew)
	for _, c := range doc.Clips {
		if c.ClipID == clipID {
			return c
		}
	}
	t.Fatalf("clip %s not stored", clipID)
	return StoredClip{}
}

func TestPostClipKeepsOnlyCrewMembersAsParticipants(t *testing.T) {
	nk := gameClipFixture("cp-crew-1")
	nk.addMember("cp-crew-1", "gc-carol", "carol")
	// A stranger, a duplicate, and the clipper not first.
	p := `{"crew_id":"cp-crew-1","clip_id":"g1","clip_type":"game","duration_seconds":30,"width":1920,"height":1080,
		"participants":["gc-bob","stranger","gc-bob","gc-alice","gc-carol"]}`
	if _, err := postClip(t, nk, "gc-alice", p); err != nil {
		t.Fatal(err)
	}
	c := postedClip(t, nk, "cp-crew-1", "g1")
	if want := []string{"gc-alice", "gc-bob", "gc-carol"}; !reflect.DeepEqual(c.Participants, want) {
		t.Fatalf("participants: got %v, want %v", c.Participants, want)
	}
	if want := []string{"alice", "bob", "carol"}; !reflect.DeepEqual(c.ParticipantNames, want) {
		t.Fatalf("participant names: got %v, want %v", c.ParticipantNames, want)
	}
}

func TestPostClipAddsTheClipperToASentRoster(t *testing.T) {
	nk := gameClipFixture("cp-crew-2")
	p := `{"crew_id":"cp-crew-2","clip_id":"g1","clip_type":"game","duration_seconds":30,"width":1920,"height":1080,"participants":["gc-bob"]}`
	if _, err := postClip(t, nk, "gc-alice", p); err != nil {
		t.Fatal(err)
	}
	if got, want := postedClip(t, nk, "cp-crew-2", "g1").Participants, []string{"gc-alice", "gc-bob"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("participants: got %v, want %v", got, want)
	}
}

// A client from before the roster sends no list. The clip then has none: the
// share rules treat it as a clip with an unknown roster.
func TestPostClipWithNoRosterStoresNoParticipants(t *testing.T) {
	nk := gameClipFixture("cp-crew-3")
	p := `{"crew_id":"cp-crew-3","clip_id":"g1","clip_type":"game","duration_seconds":30,"width":1920,"height":1080}`
	if _, err := postClip(t, nk, "gc-alice", p); err != nil {
		t.Fatal(err)
	}
	if c := postedClip(t, nk, "cp-crew-3", "g1"); len(c.Participants) != 0 || len(c.ParticipantNames) != 0 {
		t.Fatalf("no roster sent: got %v %v", c.Participants, c.ParticipantNames)
	}
}

func TestPostClipCapsTheRoster(t *testing.T) {
	nk := gameClipFixture("cp-crew-4")
	ids := `"gc-bob"`
	for i := 0; i < clipMaxParticipants+20; i++ {
		id := "cp-m" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		nk.addMember("cp-crew-4", id, id)
		ids += `,"` + id + `"`
	}
	p := `{"crew_id":"cp-crew-4","clip_id":"g1","clip_type":"game","duration_seconds":30,"width":1920,"height":1080,"participants":[` + ids + `]}`
	if _, err := postClip(t, nk, "gc-alice", p); err != nil {
		t.Fatal(err)
	}
	if got := len(postedClip(t, nk, "cp-crew-4", "g1").Participants); got != clipMaxParticipants {
		t.Fatalf("roster length: got %d, want %d", got, clipMaxParticipants)
	}
}

func TestPostClipMarksAGuestInTheClippersRoom(t *testing.T) {
	nk := gameClipFixture("cp-crew-5")
	const ch = "cp-ch-5"
	upsertVoiceMember(ch, "cp-crew-5", "gc-alice", "alice", false)
	upsertVoiceMember(ch, "cp-crew-5", "guest-1", "a guest", true)
	voiceUserChannelMu.Lock()
	voiceUserChannel["gc-alice"] = ch
	voiceUserChannelMu.Unlock()
	t.Cleanup(func() {
		voiceRoomsMu.Lock()
		delete(voiceRooms, ch)
		voiceRoomsMu.Unlock()
		voiceUserChannelMu.Lock()
		delete(voiceUserChannel, "gc-alice")
		voiceUserChannelMu.Unlock()
	})

	p := `{"crew_id":"cp-crew-5","clip_id":"g1","clip_type":"game","duration_seconds":30,"width":1920,"height":1080,"participants":["gc-alice"]}`
	if _, err := postClip(t, nk, "gc-alice", p); err != nil {
		t.Fatal(err)
	}
	if !postedClip(t, nk, "cp-crew-5", "g1").GuestHeard {
		t.Fatal("a guest in the clipper's room must set guest_heard")
	}
	// bob is in no room: no guest.
	p2 := `{"crew_id":"cp-crew-5","clip_id":"g2","clip_type":"game","duration_seconds":30,"width":1920,"height":1080,"participants":["gc-bob"]}`
	if _, err := postClip(t, nk, "gc-bob", p2); err != nil {
		t.Fatal(err)
	}
	if postedClip(t, nk, "cp-crew-5", "g2").GuestHeard {
		t.Fatal("no guest in the room: guest_heard must stay false")
	}
}

// When the members cannot be read, nobody knows who of the roster is in the
// crew. The clip then has no roster: only its clipper shares it, and every
// member can take its link down.
func TestPostClipKeepsNoRosterWhenTheMembersCannotBeRead(t *testing.T) {
	if got := clipRoster(context.Background(), &fakeGuestNk{failMembers: true}, "cp-crew-6", "gc-alice", []string{"gc-alice", "gc-bob"}); got != nil {
		t.Fatalf("roster: %v, want none", got)
	}
}

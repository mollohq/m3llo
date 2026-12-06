package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

// ChannelMessageSend records the system messages of a test.
func (f *fakeGuestNk) ChannelMessageSend(_ context.Context, channelID string, content map[string]interface{}, senderID, _ string, _ bool) (*rtapi.ChannelMessageAck, error) {
	// As the real module: the sender is stored as a UUID.
	if len(senderID) != 36 {
		return nil, errors.New(`invalid input syntax for type uuid: "` + senderID + `"`)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := json.Marshal(content)
	f.storage["sysmsg/"+channelID] += string(raw) + "\n"
	return &rtapi.ChannelMessageAck{}, nil
}

func (f *fakeGuestNk) StorageDelete(_ context.Context, deletes []*runtime.StorageDelete) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range deletes {
		delete(f.storage, fakeStorageKey(d.Collection, d.Key, d.UserID))
	}
	return nil
}

// fakeShareBucket stands in for the clips bucket: the keys that exist.
type fakeShareBucket struct {
	keys     map[string]bool
	failCopy bool
}

func (b *fakeShareBucket) list() []string {
	out := []string{}
	for k := range b.keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// shareFixture is a crew with an owner (alice), an admin (erin) and three
// members (bob, carol, dave), and a game clip g1 of alice with alice and bob
// in it. The clips bucket holds the two objects of g1.
func shareFixture(t *testing.T, crew string) (*fakeGuestNk, *fakeShareBucket) {
	t.Helper()
	nk := newFakeGuestNk()
	nk.groups[crew] = &api.Group{Id: crew, Name: "gbg_gamerz"}
	nk.addEdge(crew, "sh-alice", "alice", groupStateSuperadmin)
	nk.addEdge(crew, "sh-erin", "erin", groupStateAdmin)
	nk.addEdge(crew, "sh-bob", "bob", groupStateMember)
	nk.addEdge(crew, "sh-carol", "carol", groupStateMember)
	nk.addEdge(crew, "sh-dave", "dave", groupStateMember)

	poster, video := gameClipKeys(crew, "g1")
	bucket := &fakeShareBucket{keys: map[string]bool{poster: true, video: true}}
	oldReady, oldCopy, oldDelete, oldURL := clipShareReady, clipShareCopy, clipShareDelete, clipSharePublicURL
	clipShareReady = func() bool { return true }
	clipSharePublicURL = func(key string) string { return "https://clips.test/" + key }
	clipShareCopy = func(_ context.Context, src, dst, _ string) error {
		if bucket.failCopy || !bucket.keys[src] {
			return runtime.NewError("copy failed", 13)
		}
		bucket.keys[dst] = true
		return nil
	}
	clipShareDelete = func(_ context.Context, keys []string) error {
		for _, k := range keys {
			delete(bucket.keys, k)
		}
		return nil
	}
	t.Cleanup(func() {
		clipShareReady, clipShareCopy, clipShareDelete, clipSharePublicURL = oldReady, oldCopy, oldDelete, oldURL
	})

	putShareClip(nk, crew, StoredClip{
		EventID: "ev-g1", ClipID: "g1", ActorID: "sh-alice", Ts: 1000, ClipType: clipTypeGame,
		ClipperName: "alice", DurationSeconds: 30, Game: "Counter-Strike 2", Width: 1920, Height: 1080,
		Participants: []string{"sh-alice", "sh-bob"}, ParticipantNames: []string{"alice", "bob"},
		MediaURL: "https://clips.test/" + video, PosterURL: "https://clips.test/" + poster,
	})
	return nk, bucket
}

func putShareClip(nk *fakeGuestNk, crew string, clip StoredClip) {
	doc, _ := readClipsDoc(context.Background(), nk, crew)
	doc.Clips = append(doc.Clips, clip)
	nk.put(CrewClipsCollection, crew, SystemUserID, doc)
}

func shareRPC(t *testing.T, fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error), nk *fakeGuestNk, user, payload string) (map[string]interface{}, error) {
	t.Helper()
	ctx := context.Background()
	if user != "" {
		ctx = ctxWithUser(user)
	}
	out, err := fn(ctx, testLogger(), nil, nk, payload)
	if err != nil {
		return nil, err
	}
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("response %q: %v", out, err)
	}
	return resp, nil
}

func mustShare(t *testing.T, nk *fakeGuestNk, user, crew, clip string) string {
	t.Helper()
	resp, err := shareRPC(t, ClipShareRPC, nk, user, `{"crew_id":"`+crew+`","clip_id":"`+clip+`"}`)
	if err != nil {
		t.Fatalf("clip_share by %s: %v", user, err)
	}
	id, _ := resp["share_id"].(string)
	if len(id) != clipShareIDLen {
		t.Fatalf("share_id %q", id)
	}
	return id
}

func storedShare(t *testing.T, nk *fakeGuestNk, id string) ClipShare {
	t.Helper()
	rec, _, err := readClipShare(context.Background(), nk, id)
	if err != nil || rec == nil {
		t.Fatalf("share %s: %v %v", id, rec, err)
	}
	return *rec
}

func TestClipShareMakesARecordACopyAndALink(t *testing.T) {
	const crew = "sh-crew-1"
	nk, bucket := shareFixture(t, crew)
	resp, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`)
	if err != nil {
		t.Fatal(err)
	}
	id := resp["share_id"].(string)
	if len(id) != clipShareIDLen || strings.Contains(id, crew) || id == "g1" {
		t.Fatalf("share_id %q", id)
	}
	if resp["url"] != "https://m3llo.app/c/"+id {
		t.Fatalf("url: %v", resp["url"])
	}
	rec := storedShare(t, nk, id)
	if rec.State != clipShareLive || rec.CrewID != crew || rec.ClipID != "g1" || rec.SharedBy != "sh-carol" || rec.ClipperID != "sh-alice" {
		t.Fatalf("record: %+v", rec)
	}
	if !reflect.DeepEqual(rec.InClip, []string{"sh-alice", "sh-bob"}) {
		t.Fatalf("in_clip: %v", rec.InClip)
	}
	poster, video := gameClipKeys(crew, "g1")
	want := []string{poster, video, "shared/" + id + ".jpg", "shared/" + id + ".mp4"}
	sort.Strings(want)
	if got := bucket.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("bucket: got %v, want %v", got, want)
	}
	c := postedClip(t, nk, crew, "g1")
	if c.ShareID != id || c.SharedBy != "sh-carol" || c.SharedByName != "carol" || c.SharedAt == 0 || c.ShareBlocked {
		t.Fatalf("clip: %+v", c)
	}
	// The record is not readable by a client.
	if p := nk.perms[fakeStorageKey(ClipSharesCollection, id, SystemUserID)]; p != [2]int{0, 0} {
		t.Fatalf("record permissions: %v", p)
	}
}

func TestClipShareIsTheSameLinkForASecondMember(t *testing.T) {
	const crew = "sh-crew-2"
	nk, bucket := shareFixture(t, crew)
	first := mustShare(t, nk, "sh-carol", crew, "g1")
	second := mustShare(t, nk, "sh-dave", crew, "g1")
	if first != second {
		t.Fatalf("a second share must return the first link: %s, %s", first, second)
	}
	if rec := storedShare(t, nk, first); rec.SharedBy != "sh-carol" {
		t.Fatalf("the first sharer stays: %+v", rec)
	}
	if n := len(bucket.keys); n != 4 {
		t.Fatalf("one copy only: %v", bucket.list())
	}
}

func TestClipShareRefusesWhoMayNotShare(t *testing.T) {
	const crew = "sh-crew-3"
	nk, _ := shareFixture(t, crew)
	nk.addEdge(crew, "sh-asker", "asker", 3) // an open join request
	nk.users["sh-stranger"] = &api.User{Id: "sh-stranger"}
	for _, user := range []string{"sh-stranger", "sh-asker"} {
		if _, err := shareRPC(t, ClipShareRPC, nk, user, `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 7 {
			t.Errorf("%s: got %v, want code 7", user, err)
		}
	}
	if _, err := shareRPC(t, ClipShareRPC, nk, "", `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 16 {
		t.Errorf("no session: got %v, want code 16", err)
	}
	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-bob", `{"crew_id":"`+crew+`","clip_id":"nope"}`); errCode(err) != 5 {
		t.Errorf("unknown clip: got %v, want code 5", err)
	}
	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-bob", `{"crew_id":"`+crew+`","clip_id":"bad/id"}`); errCode(err) != 3 {
		t.Errorf("bad clip id: got %v, want code 3", err)
	}

	// A voice clip, and a game clip whose video is not up.
	putShareClip(nk, crew, StoredClip{EventID: "ev-v1", ClipID: "v1", ActorID: "sh-alice", ClipType: clipTypeVoice, MediaURL: "u"})
	putShareClip(nk, crew, StoredClip{EventID: "ev-g2", ClipID: "g2", ActorID: "sh-alice", ClipType: clipTypeGame, Participants: []string{"sh-alice"}})
	for _, clip := range []string{"v1", "g2"} {
		if _, err := shareRPC(t, ClipShareRPC, nk, "sh-alice", `{"crew_id":"`+crew+`","clip_id":"`+clip+`"}`); err != errClipNotShareable {
			t.Errorf("%s: got %v, want %v", clip, err, errClipNotShareable)
		}
	}
}

// A clip with no roster is from before the roster. Only its clipper shares
// it, and any member takes the link down.
func TestClipWithNoRosterIsSharedByItsClipperOnly(t *testing.T) {
	const crew = "sh-crew-4"
	nk, bucket := shareFixture(t, crew)
	poster, video := gameClipKeys(crew, "old")
	bucket.keys[poster], bucket.keys[video] = true, true
	putShareClip(nk, crew, StoredClip{EventID: "ev-old", ClipID: "old", ActorID: "sh-bob", ClipType: clipTypeGame, MediaURL: "u", PosterURL: "p"})

	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"old"}`); err != errClipShareClipperOnly {
		t.Fatalf("a member who is not the clipper: got %v, want %v", err, errClipShareClipperOnly)
	}
	id := mustShare(t, nk, "sh-bob", crew, "old")
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-dave", `{"crew_id":"`+crew+`","clip_id":"old"}`); err != nil {
		t.Fatalf("any member takes down a clip with no roster: %v", err)
	}
	if rec := storedShare(t, nk, id); rec.State != clipShareBlocked {
		t.Fatalf("record: %+v", rec)
	}
}

func TestClipUnshareByTheSharerStopsAndAllowsANewShare(t *testing.T) {
	const crew = "sh-crew-5"
	nk, bucket := shareFixture(t, crew)
	first := mustShare(t, nk, "sh-carol", crew, "g1")
	resp, err := shareRPC(t, ClipUnshareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if resp["state"] != clipShareOff {
		t.Fatalf("state: %v", resp["state"])
	}
	rec := storedShare(t, nk, first)
	if rec.State != clipShareOff || rec.EndReason != clipShareEndStopped || rec.EndedBy != "sh-carol" || rec.EndedAt == 0 {
		t.Fatalf("record: %+v", rec)
	}
	if n := len(bucket.keys); n != 2 {
		t.Fatalf("the copies must be gone: %v", bucket.list())
	}
	if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" || c.ShareBlocked || c.SharedBy != "" || c.SharedByName != "" || c.SharedAt != 0 {
		t.Fatalf("clip: %+v", c)
	}
	// A second stop changes nothing and does not fail.
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != nil {
		t.Fatalf("a second stop: %v", err)
	}
	// A new share has a new link. The old link stays dead.
	second := mustShare(t, nk, "sh-dave", crew, "g1")
	if second == first {
		t.Fatal("a new share must have a new id")
	}
	if rec := storedShare(t, nk, first); rec.State != clipShareOff {
		t.Fatalf("the old record must stay off: %+v", rec)
	}
}

func TestClipUnshareByOthersTakesDownAndBlocks(t *testing.T) {
	cases := []struct{ name, user string }{
		{"a member in the clip", "sh-bob"},
		{"the clipper", "sh-alice"},
		{"an admin", "sh-erin"},
	}
	for i, tc := range cases {
		crew := "sh-crew-6" + string(rune('a'+i))
		nk, bucket := shareFixture(t, crew)
		id := mustShare(t, nk, "sh-carol", crew, "g1")
		resp, err := shareRPC(t, ClipUnshareRPC, nk, tc.user, `{"crew_id":"`+crew+`","clip_id":"g1"}`)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if resp["state"] != clipShareBlocked {
			t.Fatalf("%s: state %v", tc.name, resp["state"])
		}
		rec := storedShare(t, nk, id)
		if rec.State != clipShareBlocked || rec.EndReason != clipShareEndTakedown || rec.EndedBy != tc.user {
			t.Fatalf("%s: record %+v", tc.name, rec)
		}
		if n := len(bucket.keys); n != 2 {
			t.Fatalf("%s: the copies must be gone: %v", tc.name, bucket.list())
		}
		if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" || !c.ShareBlocked {
			t.Fatalf("%s: clip %+v", tc.name, c)
		}
		if _, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != errClipShareBlocked {
			t.Fatalf("%s: a share after a takedown: got %v, want %v", tc.name, err, errClipShareBlocked)
		}
	}
}

func TestClipUnshareRefusesAMemberWithNoPartInIt(t *testing.T) {
	const crew = "sh-crew-7"
	nk, bucket := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-dave", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != errClipUnshareNotAllowed {
		t.Fatalf("got %v, want %v", err, errClipUnshareNotAllowed)
	}
	nk.users["sh-stranger"] = &api.User{Id: "sh-stranger"}
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-stranger", `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 7 {
		t.Fatalf("a stranger: got %v, want code 7", err)
	}
	if rec := storedShare(t, nk, id); rec.State != clipShareLive || len(bucket.keys) != 4 {
		t.Fatalf("the share must stay: %+v %v", rec, bucket.list())
	}
}

func TestClipShareLeavesNothingWhenTheCopyFails(t *testing.T) {
	const crew = "sh-crew-8"
	nk, bucket := shareFixture(t, crew)
	bucket.failCopy = true
	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 13 {
		t.Fatalf("got %v, want code 13", err)
	}
	if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" {
		t.Fatalf("clip: %+v", c)
	}
	if n := len(bucket.keys); n != 2 {
		t.Fatalf("bucket: %v", bucket.list())
	}
	for k := range nk.storage {
		if strings.HasPrefix(k, ClipSharesCollection+"/") {
			t.Fatalf("a record stayed: %s", k)
		}
	}
}

func TestClipShareTellsTheCrewOnceAndTheMembersInIt(t *testing.T) {
	const crew = "sh-crew-9"
	nk, bucket := shareFixture(t, crew)
	for _, u := range []string{"sh-alice", "sh-bob", "sh-dave"} {
		openCrew(u, crew)
	}
	feedNotesMu.Lock()
	feedNotes = nil
	feedNotesMu.Unlock()

	mustShare(t, nk, "sh-carol", crew, "g1")
	msgs := nk.storage["sysmsg/3."+crew+".."]
	if strings.Count(msgs, "\n") != 1 || !strings.Contains(msgs, `"event":"clip_share_first"`) {
		t.Fatalf("system messages: %q", msgs)
	}
	var shared map[string]interface{}
	feedNotesMu.Lock()
	for _, n := range feedNotes {
		if n.userID == "sh-bob" && n.content["event"] == "clip_shared" {
			shared = n.content["data"].(map[string]interface{})
		}
	}
	feedNotesMu.Unlock()
	if shared == nil {
		t.Fatal("no clip_shared crew event for a member in the clip")
	}
	if len(feedChangedTo("sh-dave")) == 0 {
		t.Fatal("the crew must get feed_changed")
	}
	if shared["clip_id"] != "g1" || shared["shared_by"] != "sh-carol" || !reflect.DeepEqual(shared["in_clip"], []string{"sh-alice", "sh-bob"}) {
		t.Fatalf("clip_shared: %+v", shared)
	}

	// A second clip of the crew: no second system message.
	poster, video := gameClipKeys(crew, "g3")
	bucket.keys[poster], bucket.keys[video] = true, true
	putShareClip(nk, crew, StoredClip{EventID: "ev-g3", ClipID: "g3", ActorID: "sh-bob", ClipType: clipTypeGame,
		Participants: []string{"sh-bob"}, MediaURL: "u", PosterURL: "p"})
	mustShare(t, nk, "sh-bob", crew, "g3")
	if got := strings.Count(nk.storage["sysmsg/3."+crew+".."], "\n"); got != 1 {
		t.Fatalf("system messages after a second share: %d", got)
	}
}

func TestClipShareUsedCountsAPressPerClientAndTarget(t *testing.T) {
	const crew = "sh-crew-10"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	for _, p := range []string{
		`{"share_id":"` + id + `","target":"copy","client":"desktop"}`,
		`{"share_id":"` + id + `","target":"copy","client":"desktop"}`,
		`{"share_id":"` + id + `","target":"copy","client":"ios"}`,
	} {
		if _, err := shareRPC(t, ClipShareUsedRPC, nk, "sh-bob", p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if got, want := storedShare(t, nk, id).Used, map[string]int{"desktop:copy": 2, "ios:copy": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("used: got %v, want %v", got, want)
	}
	bad := []string{
		`{"share_id":"` + id + `","target":"myspace","client":"desktop"}`,
		`{"share_id":"` + id + `","target":"copy","client":"fridge"}`,
		`{"share_id":"","target":"copy","client":"desktop"}`,
	}
	for _, p := range bad {
		if _, err := shareRPC(t, ClipShareUsedRPC, nk, "sh-bob", p); errCode(err) != 3 {
			t.Errorf("%s: got %v, want code 3", p, err)
		}
	}
	nk.users["sh-stranger"] = &api.User{Id: "sh-stranger"}
	if _, err := shareRPC(t, ClipShareUsedRPC, nk, "sh-stranger", `{"share_id":"`+id+`","target":"copy","client":"desktop"}`); errCode(err) != 7 {
		t.Errorf("a stranger: got %v, want code 7", err)
	}
}

func TestNewClipShareIDIsTenSafeCharacters(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id, err := newClipShareID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != clipShareIDLen || !validClipShareID(id) || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
	for _, bad := range []string{"", "short", "has/slash1", "elevenchars", "ten chars!"} {
		if validClipShareID(bad) {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

// After the cutover the durable store is the truth and the document is its
// copy. A document that holds an old link must not decide who has the link.
func TestClipShareFollowsTheStoreThatIsTheTruth(t *testing.T) {
	const crew = "sh-crew-11"
	nk, bucket := shareFixture(t, crew)
	importAndCutOver(t, nk)
	// The document has a link that the store never had.
	doc, _ := readClipsDoc(context.Background(), nk, crew)
	doc.Clips[0].ShareID, doc.Clips[0].SharedBy = "STALE00000", "sh-dave"
	nk.put(CrewClipsCollection, crew, SystemUserID, doc)

	id := mustShare(t, nk, "sh-carol", crew, "g1")
	if id == "STALE00000" {
		t.Fatal("the answer is the link of the document, not of the store")
	}
	if rec := storedShare(t, nk, id); rec.State != clipShareLive || rec.SharedBy != "sh-carol" {
		t.Fatalf("record: %+v", rec)
	}
	if !bucket.keys["shared/"+id+".mp4"] {
		t.Fatalf("the copy of the link is gone: %v", bucket.list())
	}
	clip := gameClipWithID(crewClipsWithID(context.Background(), nk, crew, "g1"), "g1")
	if clip == nil || clip.ShareID != id {
		t.Fatalf("the clip of the store: %+v", clip)
	}
}

// A share that is in no index is not found by the delete of the crew and of
// an account. So a share whose index write fails does not happen.
func TestClipShareFailsWhenTheIndexWriteFails(t *testing.T) {
	const crew = "sh-crew-12"
	nk, bucket := shareFixture(t, crew)
	nk.failWrites = ClipShareIndexCollection
	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 13 {
		t.Fatalf("got %v, want code 13", err)
	}
	if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" {
		t.Fatalf("clip: %+v", c)
	}
	if n := len(bucket.keys); n != 2 {
		t.Fatalf("bucket: %v", bucket.list())
	}
	for k := range nk.storage {
		if strings.HasPrefix(k, ClipSharesCollection+"/") {
			t.Fatalf("a record stayed: %s", k)
		}
	}
}

// A stop by the sharer must not undo a takedown that comes after it.
func TestATakedownAfterAStopStillBlocksTheClip(t *testing.T) {
	const crew = "sh-crew-13"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	if _, err := ReportClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != nil {
		t.Fatal(err)
	}
	reports := openClipReports(t, nk)
	if len(reports) != 1 {
		t.Fatalf("open reports: %+v", reports)
	}
	out, err := AdminMediaTakedownRPC(context.Background(), testLogger(), nil, nk,
		`{"report_id":"`+reports[0].ID+`","reason":"reported","actor":"op"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"removed":true`) {
		t.Fatalf("takedown answer: %s", out)
	}
	if rec := storedShare(t, nk, id); rec.State != clipShareBlocked || rec.EndReason != clipShareEndReported {
		t.Fatalf("record: %+v", rec)
	}
	if c := postedClip(t, nk, crew, "g1"); !c.ShareBlocked {
		t.Fatalf("clip: %+v", c)
	}
	if _, err := shareRPC(t, ClipShareRPC, nk, "sh-carol", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != errClipShareBlocked {
		t.Fatalf("a share after the takedown: %v", err)
	}
	// A takedown of a link that was taken down already changes nothing.
	if rec, err := endClipShare(context.Background(), testLogger(), nk, id, clipShareOff, clipShareEndStopped, "sh-carol"); err != nil || rec.State != clipShareBlocked {
		t.Fatalf("a stop after a takedown: %+v %v", rec, err)
	}
}

// With no bucket the copies cannot be deleted: the end of a share fails and
// says so. It must not run into a bucket client that is not there.
func TestEndingAShareWithNoBucketFails(t *testing.T) {
	const crew = "sh-crew-14"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	clipShareReady = func() bool { return false }
	clipShareDelete = func(context.Context, []string) error { panic("no bucket client") }
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-bob", `{"crew_id":"`+crew+`","clip_id":"g1"}`); errCode(err) != 9 {
		t.Fatalf("clip_unshare: got %v, want code 9", err)
	}
	if err := scrubClipShares(context.Background(), testLogger(), nk, crew, "sh-bob"); err == nil {
		t.Fatal("the scrub must fail and run again later")
	}
	if rec := storedShare(t, nk, id); rec.State != clipShareLive {
		t.Fatalf("the share must stay live until its copies can go: %+v", rec)
	}
}

// A share that ended while a delete of its copies failed still has copies.
func TestCrewPurgeDeletesTheCopiesOfAnEndedShare(t *testing.T) {
	const crew = "sh-crew-15"
	nk, bucket := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	rec := storedShare(t, nk, id)
	rec.State = clipShareOff
	nk.put(ClipSharesCollection, id, SystemUserID, rec)
	res := crewPurgeResult{CrewID: crew}
	purgeCrewClipShares(context.Background(), nk, &res, crew)
	if len(res.Errors) != 0 || bucket.keys["shared/"+id+".mp4"] || bucket.keys["shared/"+id+".jpg"] {
		t.Fatalf("errors %v, bucket %v", res.Errors, bucket.list())
	}
}

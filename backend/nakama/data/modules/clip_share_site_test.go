package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func openClipReports(t *testing.T, nk *fakeGuestNk) []AdminMediaReport {
	t.Helper()
	all, err := listMediaReports(context.Background(), nk)
	if err != nil {
		t.Fatal(err)
	}
	var out []AdminMediaReport
	for _, r := range all {
		if r.Kind == mediaReportKindClip && r.Status == "" {
			out = append(out, r)
		}
	}
	return out
}

func TestResolveClipShareNamesNoUserAndNoCrewID(t *testing.T) {
	const crew = "sh-crew-20"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")

	out, err := ResolveClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"`+id+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	want := map[string]interface{}{
		"clipper_name": "alice", "crew_name": "gbg_gamerz", "game": "Counter-Strike 2",
		"duration_seconds": 30.0, "width": 1920.0, "height": 1080.0, "ts": 1000.0,
		"media_url":  "https://clips.test/shared/" + id + ".mp4",
		"poster_url": "https://clips.test/shared/" + id + ".jpg",
	}
	for k, v := range want {
		if resp[k] != v {
			t.Errorf("%s: got %v, want %v", k, resp[k], v)
		}
	}
	if len(resp) != len(want) {
		t.Errorf("fields: got %v", resp)
	}
	// No id of a user or of the crew, and no address of the original.
	for _, s := range []string{crew, "sh-alice", "sh-bob", "sh-carol", "crews/", "in_clip", "bob"} {
		if strings.Contains(out, s) {
			t.Errorf("the answer must not hold %q: %s", s, out)
		}
	}
	// A client cannot call it.
	if _, err := ResolveClipShareRPC(ctxWithUser("sh-carol"), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); errCode(err) != 7 {
		t.Fatalf("a user session: got %v, want code 7", err)
	}
}

func TestResolveClipShareGivesOneAnswerForEveryDeadLink(t *testing.T) {
	const crew = "sh-crew-21"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	if _, err := shareRPC(t, ClipUnshareRPC, nk, "sh-bob", `{"crew_id":"`+crew+`","clip_id":"g1"}`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{`{"share_id":"` + id + `"}`, `{"share_id":"AAAAAAAAAA"}`, `{"share_id":"../etc"}`, `{}`} {
		if _, err := ResolveClipShareRPC(context.Background(), testLogger(), nil, nk, p); err != errClipShareGone {
			t.Errorf("%s: got %v, want %v", p, err, errClipShareGone)
		}
	}
}

func TestReportClipShareKeepsOneOpenReport(t *testing.T) {
	const crew = "sh-crew-22"
	nk, _ := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	for i := 0; i < 3; i++ {
		if _, err := ReportClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); err != nil {
			t.Fatal(err)
		}
	}
	reports := openClipReports(t, nk)
	if len(reports) != 1 {
		t.Fatalf("open reports: %+v", reports)
	}
	r := reports[0]
	if r.CrewID != crew || r.Name != id || r.URL != "https://clips.test/shared/"+id+".mp4" || r.ReporterID != "" {
		t.Fatalf("report: %+v", r)
	}
	if _, err := ReportClipShareRPC(ctxWithUser("sh-carol"), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); errCode(err) != 7 {
		t.Fatalf("a user session: got %v, want code 7", err)
	}
	if _, err := ReportClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"AAAAAAAAAA"}`); err != errClipShareGone {
		t.Fatalf("an unknown share: got %v", err)
	}
}

func TestAdminTakedownOfAClipReportBlocksTheShare(t *testing.T) {
	const crew = "sh-crew-23"
	nk, bucket := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	if _, err := ReportClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	// The list says the share is live.
	out, err := AdminMediaReportsListRPC(context.Background(), testLogger(), nil, nk, `{"status":"open"}`)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Reports []AdminMediaReport `json:"reports"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Reports) != 1 {
		t.Fatalf("list: %s %v", out, err)
	}
	if rep := list.Reports[0]; !rep.Live || rep.Kind != mediaReportKindClip || rep.CrewName != "gbg_gamerz" {
		t.Fatalf("listed report: %+v", rep)
	}

	out, err = AdminMediaTakedownRPC(context.Background(), testLogger(), nil, nk,
		`{"report_id":"`+list.Reports[0].ID+`","reason":"a voice of a person who did not agree","actor":"op"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"removed":true`) || !strings.Contains(out, `"closed":1`) {
		t.Fatalf("takedown answer: %s", out)
	}
	rec := storedShare(t, nk, id)
	if rec.State != clipShareBlocked || rec.EndReason != clipShareEndReported || rec.EndedBy != "" {
		t.Fatalf("record: %+v", rec)
	}
	if n := len(bucket.keys); n != 2 {
		t.Fatalf("the copies must be gone: %v", bucket.list())
	}
	if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" || !c.ShareBlocked {
		t.Fatalf("clip: %+v", c)
	}
	if n := len(openClipReports(t, nk)); n != 0 {
		t.Fatalf("open reports after the takedown: %d", n)
	}
	// A report of a share that ended already is closed, and nothing else changes.
	if _, err := ResolveClipShareRPC(context.Background(), testLogger(), nil, nk, `{"share_id":"`+id+`"}`); err != errClipShareGone {
		t.Fatalf("the page after the takedown: %v", err)
	}
}

func TestCrewPurgeRemovesTheSharesOfTheCrew(t *testing.T) {
	const crew = "sh-crew-24"
	nk, bucket := shareFixture(t, crew)
	id := mustShare(t, nk, "sh-carol", crew, "g1")
	res := crewPurgeResult{CrewID: crew}
	purgeCrewClipShares(context.Background(), nk, &res, crew)
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %v", res.Errors)
	}
	for _, k := range bucket.list() {
		if strings.HasPrefix(k, clipShareKeyPrefix) {
			t.Fatalf("a copy stayed: %s", k)
		}
	}
	if rec, _, _ := readClipShare(context.Background(), nk, id); rec != nil {
		t.Fatalf("the record stayed: %+v", rec)
	}
	if _, ok := nk.storage[fakeStorageKey(ClipShareIndexCollection, crew, SystemUserID)]; ok {
		t.Fatal("the index stayed")
	}
	if res.MediaDeleted != 2 || res.DocsDeleted != 2 {
		t.Fatalf("counts: media=%d docs=%d", res.MediaDeleted, res.DocsDeleted)
	}
	// A second run finds nothing and does not fail.
	res2 := crewPurgeResult{CrewID: crew}
	purgeCrewClipShares(context.Background(), nk, &res2, crew)
	if len(res2.Errors) != 0 {
		t.Fatalf("second run: %v", res2.Errors)
	}
}

func TestAccountScrubEndsTheSharesTheUserIsIn(t *testing.T) {
	cases := []struct {
		name, user string
		ends       bool
	}{
		{"the clipper", "sh-alice", true},
		{"a member in the clip", "sh-bob", true},
		{"the member who shared it", "sh-carol", false},
		{"another member", "sh-dave", false},
	}
	for i, tc := range cases {
		crew := "sh-crew-25" + string(rune('a'+i))
		nk, bucket := shareFixture(t, crew)
		id := mustShare(t, nk, "sh-carol", crew, "g1")
		if err := scrubClipShares(context.Background(), testLogger(), nk, crew, tc.user); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		rec := storedShare(t, nk, id)
		raw, _ := json.Marshal(rec)
		if strings.Contains(string(raw), tc.user) {
			t.Fatalf("%s: the record still names the user: %s", tc.name, raw)
		}
		if tc.ends {
			if rec.State != clipShareBlocked || rec.EndReason != clipShareEndAccount || len(bucket.keys) != 2 {
				t.Fatalf("%s: the share must end: %+v %v", tc.name, rec, bucket.list())
			}
			if c := postedClip(t, nk, crew, "g1"); c.ShareID != "" || !c.ShareBlocked {
				t.Fatalf("%s: clip %+v", tc.name, c)
			}
		} else if rec.State != clipShareLive || len(bucket.keys) != 4 {
			t.Fatalf("%s: the share must stay: %+v %v", tc.name, rec, bucket.list())
		}
	}
}

func TestScrubClipClearsTheMemberWhoSharedIt(t *testing.T) {
	c := StoredClip{ClipID: "g1", ActorID: "a", Participants: []string{"a", "b"}, ParticipantNames: []string{"an", "bn"},
		ShareID: "S", SharedBy: "c", SharedByName: "cn", SharedAt: 5}
	out, drop := scrubClipForUser(c, scrubWho{UserID: "c", Names: []string{"cn"}})
	if drop || out.SharedBy != "" || out.SharedByName != "" || out.ShareID != "S" || out.SharedAt != 5 {
		t.Fatalf("the sharer: %+v drop=%t", out, drop)
	}
	out, _ = scrubClipForUser(c, scrubWho{UserID: "b", Names: []string{"bn"}})
	if out.SharedBy != "c" || out.SharedByName != "cn" {
		t.Fatalf("another user: %+v", out)
	}
}

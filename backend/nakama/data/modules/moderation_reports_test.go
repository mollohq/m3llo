package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
)

const (
	modCrew = "11111111-1111-1111-1111-111111111111"
	modMsg  = "22222222-2222-2222-2222-222222222222"
)

// fakeCrewMessages is the message table of one crew for the report tests.
type fakeCrewMessages struct {
	msgs map[string]*chatMessageRecord
}

func (f *fakeCrewMessages) CrewMessage(_ context.Context, crewID, messageID string) (*chatMessageRecord, error) {
	if crewID != modCrew {
		return nil, nil
	}
	return f.msgs[messageID], nil
}

// modCrewNk is a crew with the members own, ida and max, a stranger "eve"
// with no crew, and a message of max in the chat.
func modCrewNk(t *testing.T) (*fakeGuestNk, *fakeCrewMessages) {
	t.Helper()
	nk := newFakeGuestNk()
	nk.groups[modCrew] = &api.Group{Id: modCrew, Name: "Brawl Bros", AvatarUrl: "/v2/storage/crew_avatars/x/" + modCrew}
	nk.addMember(modCrew, "own", "b0bben")
	nk.addMember(modCrew, "ida", "Ida")
	nk.addMember(modCrew, "max", "Max")
	nk.users["eve"] = &api.User{Id: "eve", Username: "eve", DisplayName: "Eve"}
	msgs := &fakeCrewMessages{msgs: map[string]*chatMessageRecord{
		modMsg: {SenderID: "max", Username: "max", Content: `{"v":1,"type":"text","body":"you all suck"}`, Created: time.Now()},
	}}
	old := crewMessages
	crewMessages = func() crewMessageReader { return msgs }
	t.Cleanup(func() { crewMessages = old })
	return nk, msgs
}

func storedReports(t *testing.T, nk *fakeGuestNk) []AdminMediaReport {
	t.Helper()
	all, err := listMediaReports(context.Background(), nk)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func reportBody(kind, extra string) string {
	return `{"crew_id":"` + modCrew + `","kind":"` + kind + `","reason":"harassment"` + extra + `}`
}

func TestReportContentNeedsAMember(t *testing.T) {
	nk, _ := modCrewNk(t)
	_, err := rpcT(t, ReportContentRPC, nk, "eve", reportBody("user", `,"target_user_id":"max"`))
	expectToken(t, "a stranger reports", err, "NOT_A_MEMBER", 7)
	_, err = ReportContentRPC(context.Background(), testLogger(), nil, nk, reportBody("user", `,"target_user_id":"max"`))
	expectToken(t, "no session", err, "BAD_REQUEST", 16)
	if n := len(storedReports(t, nk)); n != 0 {
		t.Fatalf("reports = %d, want 0", n)
	}
}

func TestReportContentRefusesABadRequest(t *testing.T) {
	nk, _ := modCrewNk(t)
	for name, body := range map[string]string{
		"no reason":       `{"crew_id":"` + modCrew + `","kind":"user","target_user_id":"max"}`,
		"unknown reason":  `{"crew_id":"` + modCrew + `","kind":"user","reason":"meh","target_user_id":"max"}`,
		"unknown kind":    reportBody("dm", ""),
		"no target":       reportBody("user", ""),
		"self":            reportBody("user", `,"target_user_id":"ida"`),
		"message no uuid": reportBody("message", `,"message_id":"m1"`),
		"emoji no name":   reportBody("crew", `,"media":"emoji"`),
	} {
		_, err := rpcT(t, ReportContentRPC, nk, "ida", body)
		expectToken(t, name, err, "BAD_REQUEST", 3)
	}
	_, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"nobody"`))
	expectToken(t, "an unknown user", err, "REPORT_TARGET_NOT_FOUND", 5)
	_, err = rpcT(t, ReportContentRPC, nk, "ida", reportBody("clip", `,"clip_id":"nope"`))
	expectToken(t, "an unknown clip", err, "REPORT_TARGET_NOT_FOUND", 5)
}

func TestReportOfAPersonCopiesTheNameAndTheAvatar(t *testing.T) {
	nk, _ := modCrewNk(t)
	nk.users["max"].AvatarUrl = "/v2/storage/avatars/current/max"
	nk.put(UserAvatarCollection, UserAvatarKey, "max", map[string]string{"format": "svg", "data": "<svg>old</svg>"})
	out, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max","note":"  mean in voice  "`))
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Success  bool   `json:"success"`
		ReportID string `json:"report_id"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || !resp.Success || resp.ReportID == "" {
		t.Fatalf("response = %s", out)
	}
	// The member changes the avatar after the report: the copy stays.
	nk.put(UserAvatarCollection, UserAvatarKey, "max", map[string]string{"format": "svg", "data": "<svg>new</svg>"})

	reports := storedReports(t, nk)
	if len(reports) != 1 {
		t.Fatalf("reports = %d", len(reports))
	}
	r := reports[0]
	if r.Kind != "user" || r.CrewID != modCrew || r.ReporterID != "ida" || r.TargetUserID != "max" ||
		r.ReportReason != "harassment" || r.Excerpt != "Max" || r.Note != "mean in voice" || !r.HasEvidence {
		t.Fatalf("report = %+v", r)
	}
	ev := readStorageValue(context.Background(), nk, ReportEvidenceCollection, r.ID, SystemUserID)
	if !strings.Contains(string(ev), "old") || strings.Contains(string(ev), "new") {
		t.Fatalf("evidence = %s", ev)
	}
	if p := nk.perms[fakeStorageKey(ReportEvidenceCollection, r.ID, SystemUserID)]; p != [2]int{0, 0} {
		t.Fatalf("evidence permissions = %v, want no client access", p)
	}
}

func TestReportOfAMessageKeepsTheTextAfterTheDelete(t *testing.T) {
	nk, msgs := modCrewNk(t)
	if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("message", `,"message_id":"`+modMsg+`"`)); err != nil {
		t.Fatal(err)
	}
	// The sender deletes the message.
	delete(msgs.msgs, modMsg)
	r := storedReports(t, nk)[0]
	if r.Kind != "message" || r.MessageID != modMsg || r.TargetUserID != "max" || r.Excerpt != "you all suck" {
		t.Fatalf("report = %+v", r)
	}
	// A report of the deleted message finds nothing.
	_, err := rpcT(t, ReportContentRPC, nk, "own", reportBody("message", `,"message_id":"`+modMsg+`"`))
	expectToken(t, "a deleted message", err, "REPORT_TARGET_NOT_FOUND", 5)
}

func TestReportOfAClipCopiesTheMedia(t *testing.T) {
	nk, _ := modCrewNk(t)
	nk.put(CrewClipsCollection, modCrew, SystemUserID, CrewClipsDoc{CrewID: modCrew, Clips: []StoredClip{{
		EventID: "e1", ClipID: "c1", ActorID: "max", ClipType: "game", Game: "Rocket League",
		MediaURL: "https://clips.test/c1.mp4", PosterURL: "https://clips.test/c1.jpg", Ts: 1,
	}}})
	if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("clip", `,"clip_id":"c1"`)); err != nil {
		t.Fatal(err)
	}
	r := storedReports(t, nk)[0]
	if r.Kind != "crew_clip" || r.ClipID != "c1" || r.TargetUserID != "max" || r.URL != "https://clips.test/c1.mp4" ||
		len(r.Images) != 1 || r.Excerpt != "game Rocket League" {
		t.Fatalf("report = %+v", r)
	}
}

func TestReportOfTheCrewCopiesTheNameAndTheAvatar(t *testing.T) {
	nk, _ := modCrewNk(t)
	nk.put(CrewAvatarCollection, modCrew, SystemUserID, map[string]string{"format": "png", "data": "QUJD"})
	if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("crew", "")); err != nil {
		t.Fatal(err)
	}
	r := storedReports(t, nk)[0]
	if r.Kind != "crew" || r.Excerpt != "Brawl Bros" || !r.HasEvidence || r.TargetUserID != "" {
		t.Fatalf("report = %+v", r)
	}
	_, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("crew", `,"media":"banner"`))
	expectToken(t, "a crew with no banner", err, "REPORT_TARGET_NOT_FOUND", 5)
}

func TestReportContentKeepsOneOpenReportPerTarget(t *testing.T) {
	nk, _ := modCrewNk(t)
	first, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("second report = %s, want the first %s", second, first)
	}
	// Another reporter of the same person makes a second report.
	if _, err := rpcT(t, ReportContentRPC, nk, "own", reportBody("user", `,"target_user_id":"max"`)); err != nil {
		t.Fatal(err)
	}
	if n := len(storedReports(t, nk)); n != 2 {
		t.Fatalf("reports = %d, want 2", n)
	}
	// After the operator closes the report, a new one is stored.
	id := storedReports(t, nk)[0].ID
	for _, r := range storedReports(t, nk) {
		if r.ReporterID == "ida" {
			id = r.ID
		}
	}
	if _, err := adminT(t, AdminMediaReportDismissRPC, nk, `{"report_id":"`+id+`","reason":"ok","actor":"bob"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max"`)); err != nil {
		t.Fatal(err)
	}
	if n := len(storedReports(t, nk)); n != 3 {
		t.Fatalf("reports = %d, want 3", n)
	}
}

func TestReportContentLimitsTheRate(t *testing.T) {
	nk, _ := modCrewNk(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	old := reportNow
	reportNow = func() time.Time { return now }
	t.Cleanup(func() { reportNow = old })
	for i := 0; i < reportRateLimit; i++ {
		id := fmt.Sprintf("u%02d", i)
		nk.users[id] = &api.User{Id: id, Username: id}
		if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"`+id+`"`)); err != nil {
			t.Fatalf("report %d: %v", i, err)
		}
	}
	_, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	expectToken(t, "one report over the limit", err, "REPORT_RATE_LIMITED", 8)
	// Another member is not limited.
	if _, err := rpcT(t, ReportContentRPC, nk, "own", reportBody("user", `,"target_user_id":"max"`)); err != nil {
		t.Fatal(err)
	}
	// An hour later the reporter can report again.
	now = now.Add(reportRateWindow + time.Second)
	if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"max"`)); err != nil {
		t.Fatal(err)
	}
}

func TestReportSweepDeletesOldClosedReports(t *testing.T) {
	nk, _ := modCrewNk(t)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	old := reportNow
	reportNow = func() time.Time { return now }
	t.Cleanup(func() { reportNow = old })
	for _, target := range []string{"max", "own"} {
		if _, err := rpcT(t, ReportContentRPC, nk, "ida", reportBody("user", `,"target_user_id":"`+target+`"`)); err != nil {
			t.Fatal(err)
		}
	}
	var closedID string
	for _, r := range storedReports(t, nk) {
		if r.TargetUserID == "max" {
			closedID = r.ID
		}
	}
	nk.put(ReportEvidenceCollection, closedID, SystemUserID, reportEvidence{Avatar: json.RawMessage(`{}`)})
	r, version, _ := readMediaReport(context.Background(), nk, closedID)
	r.Status, r.DoneMs = "dismissed", now.UnixMilli()
	data, _ := json.Marshal(r)
	nk.put(MediaReportsCollection, closedID, SystemUserID, json.RawMessage(data))
	_ = version

	if n := sweepReports(context.Background(), testLogger(), nk); n != 0 {
		t.Fatalf("swept %d at once, want 0", n)
	}
	now = now.Add(reportRetention + time.Hour)
	if n := sweepReports(context.Background(), testLogger(), nk); n != 1 {
		t.Fatalf("swept %d, want 1", n)
	}
	left := storedReports(t, nk)
	if len(left) != 1 || left[0].TargetUserID != "own" {
		t.Fatalf("left = %+v, want the open report only", left)
	}
	if ev := readStorageValue(context.Background(), nk, ReportEvidenceCollection, closedID, SystemUserID); ev != nil {
		t.Fatalf("evidence stays: %s", ev)
	}
}

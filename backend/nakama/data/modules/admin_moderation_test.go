package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

// adminModNk records the calls of the operator actions.
type adminModNk struct {
	*fakeGuestNk
	removed  []string // channel/message/sender/username
	renamed  map[string]string
	banned   []string
	unbanned []string
}

func (n *adminModNk) ChannelMessageRemove(_ context.Context, channelID, messageID, senderID, username string, persist bool) (*rtapi.ChannelMessageAck, error) {
	if !persist {
		panic("remove without persist")
	}
	n.removed = append(n.removed, channelID+"/"+messageID+"/"+senderID+"/"+username)
	return &rtapi.ChannelMessageAck{}, nil
}

func (n *adminModNk) GroupUpdate(_ context.Context, id, _, name, _, _, _, _ string, _ bool, _ map[string]interface{}, _ int) error {
	n.renamed[id] = name
	n.groups[id].Name = name
	return nil
}

func (n *adminModNk) UsersBanId(_ context.Context, ids []string) error {
	n.banned = append(n.banned, ids...)
	for _, id := range ids {
		n.fakeGuestNk.banned[id] = true
	}
	return nil
}

func (n *adminModNk) UsersUnbanId(_ context.Context, ids []string) error {
	n.unbanned = append(n.unbanned, ids...)
	for _, id := range ids {
		delete(n.fakeGuestNk.banned, id)
	}
	return nil
}

// UserGroupsList gives the crews that have the user as a member.
func (n *adminModNk) UserGroupsList(_ context.Context, userID string, _ int, _ *int, _ string) ([]*api.UserGroupList_UserGroup, string, error) {
	var out []*api.UserGroupList_UserGroup
	for id, members := range n.members {
		for _, m := range members {
			if m.GetUser().GetId() == userID {
				out = append(out, &api.UserGroupList_UserGroup{Group: n.groups[id], State: m.GetState()})
			}
		}
	}
	return out, "", nil
}

func newAdminModNk(t *testing.T) (*adminModNk, *fakeCrewMessages) {
	t.Helper()
	guest, msgs := modCrewNk(t)
	return &adminModNk{fakeGuestNk: guest, renamed: map[string]string{}}, msgs
}

// reportAs makes a report through report_content and returns its id.
func reportAs(t *testing.T, nk runtime.NakamaModule, user, body string) string {
	t.Helper()
	out, err := rpcT(t, ReportContentRPC, nk, user, body)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		ReportID string `json:"report_id"`
	}
	_ = json.Unmarshal([]byte(out), &resp)
	return resp.ReportID
}

func reportAction(t *testing.T, nk runtime.NakamaModule, id, action string) (string, error) {
	t.Helper()
	return adminT(t, AdminReportActionRPC, nk, `{"report_id":"`+id+`","action":"`+action+`","reason":"abuse","actor":"bob"}`)
}

func TestAdminRemovesAReportedMessage(t *testing.T) {
	nk, msgs := newAdminModNk(t)
	id := reportAs(t, nk, "ida", reportBody("message", `,"message_id":"`+modMsg+`"`))
	other := reportAs(t, nk, "own", reportBody("message", `,"message_id":"`+modMsg+`"`))
	nk.put(ChatReactionsCollection, modMsg, SystemUserID, map[string]string{"crew_id": modCrew})

	out, err := reportAction(t, nk, id, "remove_message")
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"closed":2,"removed":true}` {
		t.Fatalf("action = %s", out)
	}
	if want := []string{"3." + modCrew + "../" + modMsg + "/max/max"}; !reflect.DeepEqual(nk.removed, want) {
		t.Fatalf("removed = %v, want %v", nk.removed, want)
	}
	if v := readStorageValue(context.Background(), nk, ChatReactionsCollection, modMsg, SystemUserID); v != nil {
		t.Fatal("the reactions of the message stay")
	}
	for _, rid := range []string{id, other} {
		r, _, _ := readMediaReport(context.Background(), nk, rid)
		if r.Status != "taken_down" || r.Action != "remove_message" || r.Actor != "bob" || r.Excerpt != "you all suck" {
			t.Fatalf("report %s = %+v", rid, r)
		}
	}
	// A message that is gone already removes nothing.
	delete(msgs.msgs, modMsg)
	id = reportAs(t, nk, "max", reportBody("crew", ""))
	if _, err := reportAction(t, nk, id, "remove_message"); errCode(err) != 3 {
		t.Fatalf("remove_message on a crew report: %v, want INVALID_ARGUMENT", err)
	}
}

func TestAdminDeletesAReportedClip(t *testing.T) {
	nk, _ := newAdminModNk(t)
	var mediaGone []string
	old := clipMediaDelete
	clipMediaDelete = func(_ context.Context, crewID, clipID string) error {
		mediaGone = append(mediaGone, crewID+"/"+clipID)
		return nil
	}
	t.Cleanup(func() { clipMediaDelete = old })
	nk.put(CrewClipsCollection, modCrew, SystemUserID, CrewClipsDoc{CrewID: modCrew, Clips: []StoredClip{
		{EventID: "e1", ClipID: "c1", ActorID: "max", ClipType: "game", Ts: 1},
		{EventID: "e2", ClipID: "c2", ActorID: "ida", ClipType: "game", Ts: 2},
	}})
	id := reportAs(t, nk, "ida", reportBody("clip", `,"clip_id":"c1"`))
	out, err := reportAction(t, nk, id, "delete_clip")
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"closed":1,"removed":true}` {
		t.Fatalf("action = %s", out)
	}
	if left := crewClipsWithID(context.Background(), nk, modCrew, "c1"); len(left) != 0 {
		t.Fatalf("clip c1 stays: %+v", left)
	}
	if left := crewClipsWithID(context.Background(), nk, modCrew, "c2"); len(left) != 1 {
		t.Fatal("the other clip is gone")
	}
	if want := []string{modCrew + "/c1"}; !reflect.DeepEqual(mediaGone, want) {
		t.Fatalf("media deleted = %v, want %v", mediaGone, want)
	}
}

func TestAdminClearsAnAvatarAndRenamesACrew(t *testing.T) {
	nk, _ := newAdminModNk(t)
	nk.put(UserAvatarCollection, UserAvatarKey, "max", map[string]string{"format": "svg", "data": "x"})
	nk.put(CrewAvatarCollection, modCrew, SystemUserID, map[string]string{"format": "png", "data": "y"})

	user := reportAs(t, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	if _, err := reportAction(t, nk, user, "clear_avatar"); err != nil {
		t.Fatal(err)
	}
	if v := readStorageValue(context.Background(), nk, UserAvatarCollection, UserAvatarKey, "max"); v != nil {
		t.Fatal("the avatar of the person stays")
	}
	// The copy of the report stays for the operator.
	ev, err := adminT(t, AdminReportEvidenceRPC, nk, `{"report_id":"`+user+`"}`)
	if err != nil || ev == "" {
		t.Fatalf("evidence = %s %v", ev, err)
	}

	crew := reportAs(t, nk, "ida", reportBody("crew", ""))
	if _, err := reportAction(t, nk, crew, "rename_crew"); err != nil {
		t.Fatal(err)
	}
	if nk.renamed[modCrew] != modCrew {
		t.Fatalf("renamed = %v", nk.renamed)
	}
	// The crew report is closed: a second action needs a new report.
	crew = reportAs(t, nk, "own", reportBody("crew", ""))
	if _, err := reportAction(t, nk, crew, "clear_avatar"); err != nil {
		t.Fatal(err)
	}
	if v := readStorageValue(context.Background(), nk, CrewAvatarCollection, modCrew, SystemUserID); v != nil {
		t.Fatal("the crew avatar stays")
	}
	if _, err := reportAction(t, nk, user, "rename_crew"); errCode(err) != 3 {
		t.Fatalf("rename_crew on a person report: %v", err)
	}
}

func TestAdminBansAndUnbansAUser(t *testing.T) {
	nk, _ := newAdminModNk(t)
	id := reportAs(t, nk, "ida", reportBody("message", `,"message_id":"`+modMsg+`"`))
	if _, err := reportAction(t, nk, id, "ban_user"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"max"}; !reflect.DeepEqual(nk.banned, want) {
		t.Fatalf("banned = %v, want the sender", nk.banned)
	}
	if _, err := adminT(t, AdminUnbanUserRPC, nk, `{"user_id":"max","reason":"appeal","actor":"bob"}`); err != nil {
		t.Fatal(err)
	}
	if want := []string{"max"}; !reflect.DeepEqual(nk.unbanned, want) {
		t.Fatalf("unbanned = %v", nk.unbanned)
	}
	if _, err := adminT(t, AdminUnbanUserRPC, nk, `{"user_id":"max"}`); errCode(err) != 3 {
		t.Fatalf("an unban with no reason: %v", err)
	}
	if _, err := reportAction(t, nk, id, "explode"); errCode(err) != 3 {
		t.Fatalf("an unknown action: %v", err)
	}
	for name, fn := range map[string]func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error){
		"action": AdminReportActionRPC, "evidence": AdminReportEvidenceRPC, "unban": AdminUnbanUserRPC,
	} {
		if _, err := rpcT(t, fn, nk, "own", `{}`); errCode(err) != 7 {
			t.Fatalf("%s from a client session: %v", name, err)
		}
	}
}

func TestAdminListShowsTheNewKinds(t *testing.T) {
	nk, msgs := newAdminModNk(t)
	reportAs(t, nk, "ida", reportBody("message", `,"message_id":"`+modMsg+`"`))
	reportAs(t, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	delete(msgs.msgs, modMsg)
	reports := listReportsT(t, nk, `{"status":"open"}`)
	if len(reports) != 2 {
		t.Fatalf("reports = %d", len(reports))
	}
	for _, r := range reports {
		if r.CrewName != "Brawl Bros" || r.ReportReason != "harassment" {
			t.Fatalf("report = %+v", r)
		}
		switch r.Kind {
		case "message":
			if r.Live || r.Excerpt != "you all suck" {
				t.Fatalf("a deleted message: %+v", r)
			}
		case "user":
			if !r.Live {
				t.Fatalf("a person: %+v", r)
			}
		}
	}
}

// The report list says when the target account is banned now, so the
// operator page shows Unban only while the ban holds.
func TestAdminReportsListSaysWhenTheTargetIsBanned(t *testing.T) {
	nk, _ := newAdminModNk(t)
	id := reportAs(t, nk, "ida", reportBody("user", `,"target_user_id":"max"`))
	reportAs(t, nk, "max", reportBody("crew", ""))
	banned := func() map[string]bool {
		out := map[string]bool{}
		for _, r := range listReportsT(t, nk, `{}`) {
			out[r.Kind] = r.TargetBanned
		}
		return out
	}
	if got := banned(); got["user"] || got["crew"] {
		t.Fatalf("before the ban: %v", got)
	}
	if _, err := reportAction(t, nk, id, "ban_user"); err != nil {
		t.Fatal(err)
	}
	if got := banned(); !got["user"] || got["crew"] {
		t.Fatalf("after the ban: %v, want the user report only", got)
	}
	if _, err := adminT(t, AdminUnbanUserRPC, nk, `{"user_id":"max","reason":"appeal","actor":"bob"}`); err != nil {
		t.Fatal(err)
	}
	if got := banned(); got["user"] {
		t.Fatalf("after the unban: %v", got)
	}
}

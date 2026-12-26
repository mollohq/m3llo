package main

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The account actions of the operator (account_ban.go,
// admin_account_delete.go).

const (
	opUser  = "eeeeeeee-1111-4000-8000-000000000001"
	opOther = "eeeeeeee-1111-4000-8000-000000000002"
	opCrew  = "dddddddd-1111-4000-8000-000000000001"
)

// operatorNk is delNk with the account calls of the operator. It keeps the
// order of the calls that matter.
type operatorNk struct {
	*delNk
	bans, unbans []string
	banErr       error
	deleteErr    error
	calls        []string
}

func newOperatorNk() *operatorNk { return &operatorNk{delNk: newDelNk()} }

func (n *operatorNk) UsersBanId(_ context.Context, ids []string) error {
	if n.banErr != nil {
		return n.banErr
	}
	n.bans = append(n.bans, ids...)
	n.calls = append(n.calls, "ban")
	for _, id := range ids {
		n.banned[id] = true
	}
	return nil
}

func (n *operatorNk) UsersUnbanId(_ context.Context, ids []string) error {
	n.unbans = append(n.unbans, ids...)
	for _, id := range ids {
		delete(n.banned, id)
	}
	return nil
}

func (n *operatorNk) AccountDeleteId(_ context.Context, id string, recorded bool) error {
	if n.deleteErr != nil {
		return n.deleteErr
	}
	if recorded {
		return errors.New("the app deletes an account with no tombstone, so the operator does too")
	}
	n.calls = append(n.calls, "delete")
	nakamaRemoveAccount(n.delNk, id)
	return nil
}

// ChannelMessagesList gives an empty chat. A sidebar push reads it 400 ms
// after a voice change.
func (n *operatorNk) ChannelMessagesList(context.Context, string, int, bool, string) ([]*api.ChannelMessage, string, string, error) {
	return nil, "", "", nil
}

func (n *operatorNk) banRecord(t *testing.T, userID string) *accountBan {
	t.Helper()
	raw, ok := n.storage[fakeStorageKey(accountBansCollection, accountBanKey, userID)]
	if !ok {
		return nil
	}
	var b accountBan
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	return &b
}

func opRPC(t *testing.T, fn rpcHandler, nk runtime.NakamaModule, payload string) (string, error) {
	t.Helper()
	return fn(serverCallCtx(nil), testLogger(), nil, nk, payload)
}

func TestAdminBanUserNeedsTheServer(t *testing.T) {
	setServerSecretT(t, testServerSecret)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	payload := `{"user_id":"` + opUser + `","reason":"spam","actor":"admin"}`
	if _, err := AdminBanUserRPC(serverCallCtx(nil), testLogger(), nil, nk, payload); errCode(err) != 7 {
		t.Fatalf("a ban with no server secret: %v, want PERMISSION_DENIED", err)
	}
	if len(nk.bans) != 0 || nk.banRecord(t, opUser) != nil {
		t.Fatal("a refused call banned the account")
	}
	if out, err := AdminBanUserRPC(serverSecretCtx(testServerSecret), testLogger(), nil, nk, payload); err != nil || out != `{"success":true}` {
		t.Fatalf("a ban with the server secret: %q, %v", out, err)
	}
	if !reflect.DeepEqual(nk.bans, []string{opUser}) {
		t.Fatalf("bans = %v", nk.bans)
	}
}

func TestAdminBanUserChecksInput(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	for name, c := range map[string]struct {
		payload string
		code    int
	}{
		"not json":           {`x`, 3},
		"a bad id":           {`{"user_id":"probe","reason":"spam","actor":"admin"}`, 3},
		"the system user":    {`{"user_id":"` + systemUserID + `","reason":"spam","actor":"admin"}`, 3},
		"no reason":          {`{"user_id":"` + opUser + `","reason":"  ","actor":"admin"}`, 3},
		"no actor":           {`{"user_id":"` + opUser + `","reason":"spam","actor":""}`, 3},
		"a long reason":      {`{"user_id":"` + opUser + `","reason":"` + strings.Repeat("å", 501) + `","actor":"admin"}`, 3},
		"an unknown account": {`{"user_id":"` + opOther + `","reason":"spam","actor":"admin"}`, 5},
	} {
		if _, err := opRPC(t, AdminBanUserRPC, nk, c.payload); errCode(err) != c.code {
			t.Errorf("%s: %v, want code %d", name, err, c.code)
		}
	}
	if len(nk.bans) != 0 {
		t.Fatalf("bans = %v after calls that were not right", nk.bans)
	}
	if _, err := opRPC(t, AdminBanUserRPC, nk, `{"user_id":"`+opUser+`","reason":"`+strings.Repeat("å", 500)+`","actor":"admin"}`); err != nil {
		t.Errorf("a reason of 500 characters: %v", err)
	}
}

func TestBanWritesTheRecord(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	before := time.Now().Add(-2 * time.Second)
	if _, err := opRPC(t, AdminBanUserRPC, nk, `{"user_id":"`+opUser+`","reason":" spam ","actor":"admin"}`); err != nil {
		t.Fatal(err)
	}
	b := nk.banRecord(t, opUser)
	if b == nil || b.By != "admin" || b.Reason != "spam" {
		t.Fatalf("record = %+v", b)
	}
	if at, err := time.Parse(time.RFC3339, b.At); err != nil || at.Before(before) || at.After(time.Now().Add(time.Second)) {
		t.Fatalf("at = %q, %v", b.At, err)
	}
	if p := nk.perms[fakeStorageKey(accountBansCollection, accountBanKey, opUser)]; p != [2]int{0, 0} {
		t.Fatalf("permissions = %v, want none", p)
	}
}

func TestBanStandsWhenTheRecordFails(t *testing.T) {
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	nk.failWrite[accountBansCollection] = true
	log := newSignInLog()
	if err := banAccount(context.Background(), log, nk, opUser, accountBan{By: "admin", Reason: "spam"}); err != nil {
		t.Fatalf("a ban whose record fails: %v", err)
	}
	if !nk.banned[opUser] {
		t.Fatal("the account is not banned")
	}
	warnings := 0
	for _, line := range *log.lines {
		if strings.HasPrefix(line, "warn ") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("lines = %q, want one warning", *log.lines)
	}
}

func TestABanThatFailsLeavesNoRecord(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	nk.banErr = errors.New("database down")
	if _, err := opRPC(t, AdminBanUserRPC, nk, `{"user_id":"`+opUser+`","reason":"spam","actor":"admin"}`); errCode(err) != 13 {
		t.Fatalf("a ban that Nakama refused: %v, want INTERNAL", err)
	}
	if nk.banRecord(t, opUser) != nil {
		t.Fatal("there is a record of a ban that did not happen")
	}
}

// The person is in the voice of one crew and streams in another one.
func TestBanEndsVoiceAndStreams(t *testing.T) {
	const crew = "op-crew-stream"
	nk := &operatorNk{delNk: hostStreamCrew(t, crew)}
	sessionID := hostStarts(t, nk.delNk, crew, "")
	ended := crewEventsNamed(mcOwner, crew, "stream_ended")
	seatInVoice("op-channel", "op-crew-voice", VoiceMemberState{UserID: mcHost, Username: "Host", JoinedAt: 1})

	if err := banAccount(context.Background(), testLogger(), nk, mcHost, accountBan{By: "admin", Reason: "spam"}); err != nil {
		t.Fatal(err)
	}
	voiceRoomsMu.RLock()
	_, seated := voiceRooms["op-channel"]
	voiceRoomsMu.RUnlock()
	if seated {
		t.Fatal("a banned person is still in voice")
	}
	wantStreamEnded(t, nk.delNk, crew, sessionID, ended)
}

// endedNk ends the sessions of a banned account, as Nakama does: the end of
// the last session writes the presence.
type endedNk struct {
	*operatorNk
	sessionEnds bool
}

func (n *endedNk) UsersBanId(ctx context.Context, ids []string) error {
	if err := n.operatorNk.UsersBanId(ctx, ids); err != nil || !n.sessionEnds {
		return err
	}
	return WritePresence(ctx, n, &UserPresence{UserID: ids[0], Status: StatusOffline, Activity: &Activity{Type: ActivityNone}})
}

func TestABannedPersonIsOffline(t *testing.T) {
	const crew = "op-crew-presence"
	for name, sessionEnds := range map[string]bool{"the session ends first": true, "no session ends": false} {
		t.Run(name, func(t *testing.T) {
			nk := &endedNk{operatorNk: &operatorNk{delNk: hostStreamCrew(t, crew)}, sessionEnds: sessionEnds}
			hostStarts(t, nk.delNk, crew, "")
			seatInVoice("op-channel-2", crew, VoiceMemberState{UserID: mcHost, Username: "Host", JoinedAt: 1})
			_ = WritePresence(context.Background(), nk, &UserPresence{UserID: mcHost, Status: StatusOnline, Activity: &Activity{Type: ActivityNone}})
			if err := banAccount(context.Background(), testLogger(), nk, mcHost, accountBan{By: "admin", Reason: "spam"}); err != nil {
				t.Fatal(err)
			}
			if p, err := ReadPresence(context.Background(), nk, mcHost); err != nil || p.Status != StatusOffline {
				t.Fatalf("presence = %+v, %v, want offline", p, err)
			}
		})
	}
}

// The last sign of life of a person who is offline stays as it is.
func TestABanKeepsLastSeen(t *testing.T) {
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	const seen = "2026-03-02T09:29:59Z"
	_ = WritePresence(context.Background(), nk, &UserPresence{UserID: opUser, Status: StatusOffline, LastSeen: seen})
	if err := banAccount(context.Background(), testLogger(), nk, opUser, accountBan{By: "admin", Reason: "spam"}); err != nil {
		t.Fatal(err)
	}
	if p, _ := ReadPresence(context.Background(), nk, opUser); p.LastSeen != seen {
		t.Fatalf("last seen = %q, want %q", p.LastSeen, seen)
	}
}

func TestReportBanWritesTheRecord(t *testing.T) {
	nk, _ := newAdminModNk(t)
	id := reportAs(t, nk, "ida", reportBody("message", `,"message_id":"`+modMsg+`"`))
	if _, err := reportAction(t, nk, id, "ban_user"); err != nil {
		t.Fatal(err)
	}
	var b accountBan
	if err := json.Unmarshal(readStorageValue(context.Background(), nk, accountBansCollection, accountBanKey, "max"), &b); err != nil {
		t.Fatal(err)
	}
	if b.By != "admin" || b.Reason != "abuse" || b.At == "" {
		t.Fatalf("record = %+v, want the reason of the report action", b)
	}
}

func TestUnbanDeletesTheRecord(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	if err := banAccount(context.Background(), testLogger(), nk, opUser, accountBan{By: "system", Reason: "word"}); err != nil {
		t.Fatal(err)
	}
	if _, err := opRPC(t, AdminUnbanUserRPC, nk, `{"user_id":"`+opUser+`","reason":"a mistake","actor":"admin"}`); err != nil {
		t.Fatal(err)
	}
	if nk.banned[opUser] || !reflect.DeepEqual(nk.unbans, []string{opUser}) {
		t.Fatalf("unbans = %v", nk.unbans)
	}
	if b := nk.banRecord(t, opUser); b != nil {
		t.Fatalf("the record is still there: %+v", b)
	}
}

func TestListBannedAccounts(t *testing.T) {
	made := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	banned := time.Date(2026, 3, 2, 9, 30, 0, 0, time.UTC)
	db := &scriptedDB{scripts: []scriptedRows{{match: "disable_time >", columns: 7, rows: [][]driver.Value{
		{opUser, "kim", "Kim", "/avatars/a", made, banned, `{"by":"system","reason":"word","at":"2026-03-02T09:29:59Z"}`},
		{opOther, "older", "", "", made, banned.Add(-time.Hour), ""},
	}}}}
	got, err := listBannedAccounts(context.Background(), db.open(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []AdminBannedUser{
		{ID: opUser, Username: "kim", DisplayName: "Kim", AvatarURL: "/avatars/a", Created: "2026-03-01T08:00:00Z", By: "system", Reason: "word", BannedAt: "2026-03-02T09:29:59Z"},
		{ID: opOther, Username: "older", Created: "2026-03-01T08:00:00Z", BannedAt: "2026-03-02T08:30:00Z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if !strings.Contains(db.got[0].query, "LIMIT 200") {
		t.Errorf("the list has no limit: %s", db.got[0].query)
	}
}

func TestAdminUserShowsTheBan(t *testing.T) {
	unsetServerSecretT(t)
	at := time.Date(2026, 3, 2, 9, 30, 0, 0, time.UTC)
	account := &api.Account{User: &api.User{Id: readUserA, Username: "kim"}, DisableTime: timestamppb.New(at)}
	nk := &accountNk{fakeGuestNk: newFakeGuestNk(), account: account}

	got := readRPC[AdminUserRead](t, AdminUserRPC, nil, nk, `{"user_id":"`+readUserA+`"}`).Account
	if want := (&accountBan{At: "2026-03-02T09:30:00Z"}); !got.Banned || !reflect.DeepEqual(got.Ban, want) {
		t.Errorf("a ban with no record: banned=%v ban=%+v, want the time only", got.Banned, got.Ban)
	}
	nk.put(accountBansCollection, accountBanKey, readUserA, accountBan{By: "admin", Reason: "spam", At: "2026-03-02T09:29:59Z"})
	got = readRPC[AdminUserRead](t, AdminUserRPC, nil, nk, `{"user_id":"`+readUserA+`"}`).Account
	if want := (&accountBan{By: "admin", Reason: "spam", At: "2026-03-02T09:29:59Z"}); !got.Banned || !reflect.DeepEqual(got.Ban, want) {
		t.Errorf("a ban with a record: banned=%v ban=%+v, want %+v", got.Banned, got.Ban, want)
	}
	// A record that an unban could not delete says nothing.
	account.DisableTime = nil
	if got = readRPC[AdminUserRead](t, AdminUserRPC, nil, nk, `{"user_id":"`+readUserA+`"}`).Account; got.Banned || got.Ban != nil {
		t.Errorf("no ban: banned=%v ban=%+v", got.Banned, got.Ban)
	}
}

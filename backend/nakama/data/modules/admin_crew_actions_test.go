package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// The crew actions of the operator (admin_crew_actions.go), and the end of a
// crew that every delete of a crew shares.

const (
	opOwner  = "eeeeeeee-1111-4000-8000-000000000003"
	opGuest  = "eeeeeeee-1111-4000-8000-000000000004"
	opCrew2  = "dddddddd-1111-4000-8000-000000000002"
	opRoom   = "op-crew-room"
	opRoom2  = "op-crew-room-2"
	opCrewIs = "Night Crew"
)

// crewNk is operatorNk that keeps who kicked, and can fail a kick or a delete
// of a crew.
type crewNk struct {
	*operatorNk
	kickErr, groupDeleteErr error
	kickedBy                []string
	groupDeletes            int
	// afterDelete runs when a group is deleted.
	afterDelete func()
}

func (n *crewNk) GroupUsersKick(ctx context.Context, callerID, groupID string, ids []string) error {
	if n.kickErr != nil {
		return n.kickErr
	}
	n.kickedBy = append(n.kickedBy, callerID)
	return n.operatorNk.GroupUsersKick(ctx, callerID, groupID, ids)
}

func (n *crewNk) GroupDelete(ctx context.Context, id string) error {
	n.groupDeletes++
	if n.groupDeleteErr != nil {
		return n.groupDeleteErr
	}
	if n.afterDelete != nil {
		defer n.afterDelete()
	}
	return n.operatorNk.GroupDelete(ctx, id)
}

// opCrewNk is a crew with an owner, an admin (opOther), a member (opUser), a
// join request and a ban.
func opCrewNk() *crewNk {
	nk := &crewNk{operatorNk: newOperatorNk()}
	nk.groups[opCrew] = &api.Group{Id: opCrew, Name: opCrewIs}
	nk.addMemberAs(opCrew, opOwner, "Owner", 0)
	nk.addMemberAs(opCrew, opOther, "Ada", 1)
	nk.addMemberAs(opCrew, opUser, "Kim", 2)
	nk.addMemberAs(opCrew, readUserA, "Asker", 3)
	return nk
}

func kickPayload(crewID, userID string) string {
	return `{"crew_id":"` + crewID + `","user_id":"` + userID + `","reason":"spam","actor":"admin"}`
}

func removePayload(crewID, name string) string {
	return `{"crew_id":"` + crewID + `","name":"` + name + `","reason":"spam","actor":"admin"}`
}

func seatsTaken(channelID string) int {
	voiceRoomsMu.RLock()
	defer voiceRoomsMu.RUnlock()
	if room, ok := voiceRooms[channelID]; ok {
		return len(room.Members)
	}
	return 0
}

func TestAdminCrewActionsNeedTheServer(t *testing.T) {
	setServerSecretT(t, testServerSecret)
	nk := opCrewNk()
	db := &scriptedDB{}
	for name, c := range map[string]struct {
		fn      rpcHandler
		payload string
	}{
		"admin_crew_members":     {AdminCrewMembersRPC, `{"crew_id":"` + opCrew + `"}`},
		"admin_kick_crew_member": {AdminKickCrewMemberRPC, kickPayload(opCrew, opUser)},
		"admin_delete_crew":      {AdminDeleteCrewRPC, removePayload(opCrew, opCrewIs)},
	} {
		if _, err := c.fn(serverCallCtx(nil), testLogger(), db.open(t), nk, c.payload); errCode(err) != 7 {
			t.Errorf("%s with no server secret: %v, want PERMISSION_DENIED", name, err)
		}
	}
	if len(db.got) != 0 || len(nk.kickedBy) != 0 || nk.groupDeletes != 0 {
		t.Fatal("a refused call did something")
	}
}

func TestAdminCrewActionsCheckInput(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	db := &scriptedDB{}
	for name, c := range map[string]struct {
		fn      rpcHandler
		payload string
		code    int
	}{
		"members, not json":     {AdminCrewMembersRPC, `x`, 3},
		"members, a bad id":     {AdminCrewMembersRPC, `{"crew_id":"crew"}`, 3},
		"kick, not json":        {AdminKickCrewMemberRPC, `x`, 3},
		"kick, a bad crew":      {AdminKickCrewMemberRPC, kickPayload("crew", opUser), 3},
		"kick, a bad user":      {AdminKickCrewMemberRPC, kickPayload(opCrew, "kim"), 3},
		"kick, no reason":       {AdminKickCrewMemberRPC, `{"crew_id":"` + opCrew + `","user_id":"` + opUser + `","actor":"admin"}`, 3},
		"delete, not json":      {AdminDeleteCrewRPC, `x`, 3},
		"delete, a bad crew":    {AdminDeleteCrewRPC, removePayload("crew", opCrewIs), 3},
		"delete, no actor":      {AdminDeleteCrewRPC, `{"crew_id":"` + opCrew + `","name":"` + opCrewIs + `","reason":"spam"}`, 3},
		"delete, no such crew":  {AdminDeleteCrewRPC, removePayload(opCrew2, opCrewIs), 5},
		"kick, no such crew":    {AdminKickCrewMemberRPC, kickPayload(opCrew2, opUser), 5},
		"kick, no such account": {AdminKickCrewMemberRPC, kickPayload(opCrew, opGuest), 5},
	} {
		if _, err := c.fn(serverCallCtx(nil), testLogger(), db.open(t), nk, c.payload); errCode(err) != c.code {
			t.Errorf("%s: %v, want code %d", name, err, c.code)
		}
	}
	if len(db.got) != 0 || len(nk.kickedBy) != 0 || nk.groupDeletes != 0 {
		t.Fatal("a call that was not right did something")
	}
}

// ---------------------------------------------------------------------------
// admin_kick_crew_member
// ---------------------------------------------------------------------------

func TestAdminKickRefusesTheOwner(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	if _, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, opOwner)); errCode(err) != 9 {
		t.Fatalf("a kick of the owner: %v, want FAILED_PRECONDITION", err)
	}
	if len(nk.kickedBy) != 0 {
		t.Fatal("the owner is kicked")
	}
}

func TestAdminKickOfNoMember(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	// Asker has an open join request. That is no membership.
	if _, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, readUserA)); errCode(err) != 5 {
		t.Fatalf("a kick of a person who is no member: %v, want NOT_FOUND", err)
	}
	if len(nk.kickedBy) != 0 {
		t.Fatal("somebody is kicked")
	}
}

func TestAdminKickThatFails(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	nk.kickErr = errors.New("database down")
	if _, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, opUser)); errCode(err) != 13 {
		t.Fatalf("a kick that fails: %v, want INTERNAL", err)
	}
	nk = opCrewNk()
	nk.userGroupsErr = errors.New("database down")
	if _, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, opUser)); errCode(err) != 13 {
		t.Fatalf("a kick with a member read that fails: %v, want INTERNAL", err)
	}
	if ledger, _ := readLedger(context.Background(), nk, opCrew); len(ledger.Events) != 0 {
		t.Fatalf("events = %+v after a kick that failed", ledger.Events)
	}
}

// An admin of the crew can be kicked too: the operator is above the ranks.
func TestAdminKickOfACrewAdmin(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	if out, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, opOther)); err != nil || out != `{"success":true}` {
		t.Fatalf("%q, %v", out, err)
	}
	if memberState(nk.delNk, opCrew, opOther) != -1 {
		t.Fatal("the admin is still in the crew")
	}
}

// A kick by the operator does what a kick by a crew admin does.
func TestAdminKickDoesWhatACrewKickDoes(t *testing.T) {
	unsetServerSecretT(t)
	for name, c := range map[string]struct {
		crew string
		kick func(nk *crewNk, crew string) error
	}{
		"by a crew admin": {"dddddddd-1111-4000-8000-000000000011", func(nk *crewNk, crew string) error {
			_, err := KickCrewMemberRPC(ctxWithUser(mcOwner), testLogger(), nil, nk, `{"crew_id":"`+crew+`","user_id":"`+mcHost+`"}`)
			return err
		}},
		"by the operator": {"dddddddd-1111-4000-8000-000000000012", func(nk *crewNk, crew string) error {
			return removeCrewMember(context.Background(), testLogger(), nk, "", crew, mcHost, false)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			nk := &crewNk{operatorNk: &operatorNk{delNk: hostStreamCrew(t, c.crew)}}
			sessionID := hostStarts(t, nk.delNk, c.crew, "")
			openCrew(mcHost, c.crew)
			seatInVoice(opRoom, c.crew, VoiceMemberState{UserID: mcHost, Username: "Host", JoinedAt: 1})
			ended := crewEventsNamed(mcOwner, c.crew, "stream_ended")

			if err := c.kick(nk, c.crew); err != nil {
				t.Fatal(err)
			}
			wantStreamEnded(t, nk.delNk, c.crew, sessionID, ended)
			if seatsTaken(opRoom) != 0 {
				t.Error("the kicked person is still in voice")
			}
			if subscribedTo(c.crew, mcHost) {
				t.Error("the kicked person still gets the pushes of the crew")
			}
			if memberState(nk.delNk, c.crew, mcHost) != -1 {
				t.Error("the kicked person is still a member")
			}
			left := 0
			ledger, _ := readLedger(context.Background(), nk, c.crew)
			for _, e := range ledger.Events {
				if e.Type == "member_left" && e.ActorID == mcHost {
					left++
				}
			}
			if left != 1 {
				t.Errorf("%d member_left events, want 1", left)
			}
		})
	}
}

func TestAdminKickActsAsNakama(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	if _, err := opRPC(t, AdminKickCrewMemberRPC, nk, kickPayload(opCrew, opUser)); err != nil {
		t.Fatal(err)
	}
	// Nakama takes an empty caller as itself. A caller id would be checked
	// against the ranks of the crew.
	if !reflect.DeepEqual(nk.kickedBy, []string{""}) {
		t.Fatalf("kicked by %q, want no caller", nk.kickedBy)
	}
}

// ---------------------------------------------------------------------------
// The end of a crew
// ---------------------------------------------------------------------------

func TestAdminDeleteCrewChecksTheName(t *testing.T) {
	unsetServerSecretT(t)
	nk := opCrewNk()
	for _, name := range []string{"", "night crew", "Night Crew 2"} {
		if _, err := opRPC(t, AdminDeleteCrewRPC, nk, removePayload(opCrew, name)); errCode(err) != 9 {
			t.Errorf("the name %q: %v, want FAILED_PRECONDITION", name, err)
		}
	}
	if nk.groupDeletes != 0 || nk.groups[opCrew] == nil {
		t.Fatal("a wrong name deleted the crew")
	}
}

// liveCrew is a crew with a member who streams, a member in voice and a web
// guest in voice. Another crew has a person in voice.
func liveCrew(t *testing.T) (nk *crewNk, purges *int) {
	t.Helper()
	useMemLedger(t)
	usePurgeBuckets(t)
	purges = new(int)
	inline := crewPurgeAsync
	crewPurgeAsync = func(fn func()) { *purges++; inline(fn) }

	nk = &crewNk{operatorNk: &operatorNk{delNk: hostStreamCrew(t, opCrew)}}
	nk.addMemberAs(opCrew, opUser, "Kim", 2)
	nk.addMemberAs(opCrew2, opOther, "Ada", 2)
	nk.addMember("", opGuest, "Guest")
	nk.groups[opCrew2] = &api.Group{Id: opCrew2, Name: "Other"}
	hostStarts(t, nk.delNk, opCrew, "")
	now := time.Now().UnixMilli()
	seatInVoice(opRoom, opCrew, VoiceMemberState{UserID: opUser, Username: "Kim", JoinedAt: now})
	seatInVoice(opRoom2, opCrew, VoiceMemberState{UserID: opGuest, Username: "Guest", JoinedAt: now, IsGuest: true})
	rememberGuestSession(opGuest, opCrew, opRoom2)
	seatInVoice("op-other-room", opCrew2, VoiceMemberState{UserID: opOther, Username: "Ada", JoinedAt: now})
	openCrew(opUser, opCrew)
	openCrew(opOther, opCrew2)
	t.Cleanup(func() {
		CleanupUser(opUser)
		CleanupUser(opOther)
		for _, id := range []string{opUser, opGuest, opOther} {
			voiceLeaveInternal(context.Background(), testLogger(), nk, id)
			forgetGuestSession(id)
		}
	})
	return nk, purges
}

func wantCrewEnded(t *testing.T, nk *crewNk, purges int) {
	t.Helper()
	if nk.groups[opCrew] != nil || nk.groupDeletes > 1 {
		t.Errorf("the crew is there or was deleted %d times", nk.groupDeletes)
	}
	if seatsTaken(opRoom) != 0 || seatsTaken(opRoom2) != 0 {
		t.Error("somebody is still in the voice of the crew")
	}
	if IsGuestUser(opGuest) {
		t.Error("the web guest still has a session")
	}
	if storedFor(nk.delNk, StreamMetaCollection, opCrew, SystemUserID) || storedFor(nk.delNk, StreamCollection, opCrew, mcHost) {
		t.Error("the stream goes on")
	}
	if p, _ := ReadPresence(context.Background(), nk, mcHost); p != nil && p.Activity != nil && p.Activity.Type == ActivityStreaming {
		t.Error("the host still shows as streaming")
	}
	if subscribedTo(opCrew, opUser) || subscribedTo(opCrew, mcOwner) {
		t.Error("a member still gets the pushes of the crew")
	}
	if purges != 1 {
		t.Errorf("%d purges, want 1", purges)
	}
	if rec := purgeRecordOf(t, nk, opCrew); rec.DoneMs == 0 {
		t.Errorf("the purge did not end: %+v", rec)
	}
	if ledger, _ := readLedger(context.Background(), nk, opCrew); len(ledger.Events) != 0 {
		t.Errorf("left of the feed: %+v", ledger.Events)
	}
	if seatsTaken("op-other-room") != 1 || !subscribedTo(opCrew2, opOther) {
		t.Error("the other crew lost its voice or its pushes")
	}
}

func wantCrewLive(t *testing.T, nk *crewNk, purges int) {
	t.Helper()
	if purges != 0 {
		t.Error("a purge of a crew that stays")
	}
	if seatsTaken(opRoom) != 1 || seatsTaken(opRoom2) != 1 || !storedFor(nk.delNk, StreamMetaCollection, opCrew, SystemUserID) || !subscribedTo(opCrew, opUser) {
		t.Error("a crew that stays lost its voice, its stream or its pushes")
	}
}

func TestDeleteCrewEndsVoiceAndStreams(t *testing.T) {
	unsetServerSecretT(t)
	nk, purges := liveCrew(t)
	voiceLeft := crewEventsNamed(opUser, opCrew, "voice_left")
	if out, err := opRPC(t, AdminDeleteCrewRPC, nk, removePayload(opCrew, "Night Crew")); err != nil || out != `{"success":true}` {
		t.Fatalf("%q, %v", out, err)
	}
	wantCrewEnded(t, nk, *purges)
	// The clients hear of the end before their pushes stop.
	if got := crewEventsNamed(opUser, opCrew, "voice_left") - voiceLeft; got != 2 {
		t.Errorf("a member got %d voice_left events, want 2", got)
	}
}

func TestDeleteCrewByTheOwnerEndsVoice(t *testing.T) {
	nk, purges := liveCrew(t)
	if out, err := DeleteCrewRPC(ctxWithUser(mcOwner), testLogger(), nil, nk, `{"crew_id":"`+opCrew+`"}`); err != nil || out != `{"success":true}` {
		t.Fatalf("%q, %v", out, err)
	}
	wantCrewEnded(t, nk, *purges)
}

func TestDeleteCrewThroughTheGroupAPIEndsVoice(t *testing.T) {
	nk, purges := liveCrew(t)
	if err := nk.delNk.GroupDelete(context.Background(), opCrew); err != nil {
		t.Fatal(err)
	}
	if err := AfterDeleteCrew(ctxWithUser(mcOwner), testLogger(), nil, nk, &api.DeleteGroupRequest{GroupId: opCrew}); err != nil {
		t.Fatal(err)
	}
	wantCrewEnded(t, nk, *purges)
}

// An after hook that runs for a crew that is still there ends nothing.
func TestTheDeleteHookOfALiveCrewEndsNothing(t *testing.T) {
	nk, purges := liveCrew(t)
	if err := AfterDeleteCrew(ctxWithUser(mcOwner), testLogger(), nil, nk, &api.DeleteGroupRequest{GroupId: opCrew}); err != nil {
		t.Fatal(err)
	}
	wantCrewLive(t, nk, *purges)
}

func TestDeleteCrewThatFails(t *testing.T) {
	unsetServerSecretT(t)
	nk, purges := liveCrew(t)
	nk.groupDeleteErr = errors.New("database down")
	if _, err := opRPC(t, AdminDeleteCrewRPC, nk, removePayload(opCrew, "Night Crew")); errCode(err) != 13 {
		t.Fatalf("the operator: %v, want INTERNAL", err)
	}
	if _, err := DeleteCrewRPC(ctxWithUser(mcOwner), testLogger(), nil, nk, `{"crew_id":"`+opCrew+`"}`); errCode(err) != 13 || rpcToken(err) != "failed to delete crew" {
		t.Fatalf("the owner: %v, want INTERNAL", err)
	}
	wantCrewLive(t, nk, *purges)
}

// goneCallerNk is a store that refuses a request whose caller is gone, as the
// database does.
type goneCallerNk struct{ *crewNk }

func (n *goneCallerNk) GroupsGetId(ctx context.Context, ids []string) ([]*api.Group, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return n.crewNk.GroupsGetId(ctx, ids)
}

func (n *goneCallerNk) StorageRead(ctx context.Context, reads []*runtime.StorageRead) ([]*api.StorageObject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return n.crewNk.StorageRead(ctx, reads)
}

func (n *goneCallerNk) StorageWrite(ctx context.Context, writes []*runtime.StorageWrite) ([]*api.StorageObjectAck, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return n.crewNk.StorageWrite(ctx, writes)
}

func (n *goneCallerNk) StorageDelete(ctx context.Context, deletes []*runtime.StorageDelete) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return n.crewNk.StorageDelete(ctx, deletes)
}

func TestDeleteCrewGoesOnWhenTheCallerIsGone(t *testing.T) {
	crew, purges := liveCrew(t)
	ctx, gone := context.WithCancel(ctxWithUser(mcOwner))
	crew.afterDelete = gone // the owner closes the app
	if _, err := DeleteCrewRPC(ctx, testLogger(), nil, &goneCallerNk{crew}, `{"crew_id":"`+opCrew+`"}`); err != nil {
		t.Fatal(err)
	}
	wantCrewEnded(t, crew, *purges)
}

// The record is the order for the purge. It is there before anything that
// takes time, so a stop of Nakama in between loses nothing.
func TestThePurgeIsRecordedBeforeTheCrewEnds(t *testing.T) {
	nk, _ := liveCrew(t)
	recorded := false
	crewPurgeAsync = func(func()) {
		rec, err := readCrewPurgeRecord(context.Background(), nk, opCrew)
		recorded = err == nil && rec != nil && seatsTaken(opRoom) == 1
	}
	if _, err := DeleteCrewRPC(ctxWithUser(mcOwner), testLogger(), nil, nk, `{"crew_id":"`+opCrew+`"}`); err != nil {
		t.Fatal(err)
	}
	if !recorded {
		t.Fatal("there is no record of the purge when the end of the crew starts")
	}
}

// Without the record nothing is deleted, and the operator hears of it.
func TestDeleteCrewWithNoPurgeRecord(t *testing.T) {
	unsetServerSecretT(t)
	for name, fail := range map[string]func(*crewNk){
		"the record is not written": func(nk *crewNk) { nk.failWrite[CrewPurgeCollection] = true },
		"the group is not read":     func(nk *crewNk) { nk.groupErr = errors.New("database down") },
	} {
		t.Run(name, func(t *testing.T) {
			nk, _ := liveCrew(t)
			nk.put("crew_profile", opCrew, SystemUserID, map[string]string{"about": "x"})
			nk.afterDelete = func() { fail(nk) }
			_, err := opRPC(t, AdminDeleteCrewRPC, nk, removePayload(opCrew, opCrewIs))
			if errCode(err) != 13 || !strings.Contains(err.Error(), "admin_purge_crew") {
				t.Fatalf("%v, want INTERNAL and what to do", err)
			}
			if nk.groupDeletes != 1 {
				t.Fatalf("%d deletes of the crew, want 1", nk.groupDeletes)
			}
			if !nk.has("crew_profile", opCrew) {
				t.Error("data of the crew was deleted with no record of it")
			}
		})
	}
}

// The app of the owner has nothing to do about it.
func TestTheOwnerDeletesACrewWithNoPurgeRecord(t *testing.T) {
	nk, _ := liveCrew(t)
	nk.failWrite[CrewPurgeCollection] = true
	if out, err := DeleteCrewRPC(ctxWithUser(mcOwner), testLogger(), nil, nk, `{"crew_id":"`+opCrew+`"}`); err != nil || out != `{"success":true}` {
		t.Fatalf("%q, %v", out, err)
	}
	if seatsTaken(opRoom) != 0 || subscribedTo(opCrew, opUser) {
		t.Error("the voice and the pushes of a crew that is gone go on")
	}
}

// ---------------------------------------------------------------------------
// admin_crew_members
// ---------------------------------------------------------------------------

func TestAdminCrewMembersOrderAndRole(t *testing.T) {
	unsetServerSecretT(t)
	db := &scriptedDB{scripts: []scriptedRows{
		{match: "SELECT COUNT(*)", columns: 1, rows: [][]driver.Value{{int64(612)}}},
		{match: "FROM group_edge", columns: 8, rows: [][]driver.Value{
			{readUserB, "owner", "The Owner", "/avatars/b", int64(3), readMadeAt, false, int64(0)},
			{readUserA, "ada", "", "", int64(0), readMadeAt.Add(-time.Hour), false, int64(1)},
			{opUser, "kim", "", "", int64(1), readMadeAt, true, int64(2)},
		}},
	}}
	nk := newFakeGuestNk()
	nk.users[readUserB] = &api.User{Id: readUserB, Online: true}

	got := readRPC[AdminCrewMembers](t, AdminCrewMembersRPC, db.open(t), nk, `{"crew_id":"`+opCrew+`"}`)
	want := AdminCrewMembers{Total: 612, Members: []AdminCrewMember{
		{AdminUserRow: AdminUserRow{ID: readUserB, Username: "owner", DisplayName: "The Owner", AvatarURL: "/avatars/b", Online: true, Friends: 3, Created: "2026-12-24T18:30:00Z"}, Role: "owner"},
		{AdminUserRow: AdminUserRow{ID: readUserA, Username: "ada", Created: "2026-12-24T17:30:00Z"}, Role: "admin"},
		{AdminUserRow: AdminUserRow{ID: opUser, Username: "kim", Friends: 1, Created: "2026-12-24T18:30:00Z", Banned: true}, Role: "member"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	for _, s := range db.got {
		if s.args[0] != opCrew {
			t.Errorf("the statement got %v, want the crew first", s.args)
		}
		// A join request (3) and a ban (4) are no membership.
		if !strings.Contains(s.query, "state BETWEEN 0 AND 2") {
			t.Errorf("the statement reads more than the members: %s", s.query)
		}
	}
	page := db.got[len(db.got)-1]
	if !strings.Contains(page.query, "ORDER BY ge.state, u.create_time, u.id") || !reflect.DeepEqual(page.args[1:], []driver.Value{int64(500)}) {
		t.Errorf("the order or the limit is not right: %s, %v", page.query, page.args)
	}
}

func TestAdminCrewMembersThatFails(t *testing.T) {
	unsetServerSecretT(t)
	db := &scriptedDB{err: errors.New("database down")}
	if _, err := AdminCrewMembersRPC(serverCallCtx(nil), testLogger(), db.open(t), newFakeGuestNk(), `{"crew_id":"`+opCrew+`"}`); errCode(err) != 13 {
		t.Fatalf("%v, want INTERNAL", err)
	}
	empty := &scriptedDB{scripts: []scriptedRows{
		{match: "SELECT COUNT(*)", columns: 1, rows: [][]driver.Value{{int64(0)}}},
		{match: "FROM group_edge", columns: 8},
	}}
	if out, err := AdminCrewMembersRPC(serverCallCtx(nil), testLogger(), empty.open(t), newFakeGuestNk(), `{"crew_id":"`+opCrew+`"}`); err != nil || out != `{"members":[],"total":0}` {
		t.Fatalf("a crew that is not there: %q, %v", out, err)
	}
}

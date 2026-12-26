package main

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The delete of an account by the operator (admin_account_delete.go).

func deletePayload(userID, username string) string {
	return `{"user_id":"` + userID + `","username":"` + username + `","reason":"spam","actor":"admin"}`
}

func TestAdminDeleteUserNeedsTheServer(t *testing.T) {
	setServerSecretT(t, testServerSecret)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	before := len(nk.storage)
	if _, err := AdminDeleteUserRPC(serverCallCtx(nil), testLogger(), nil, nk, deletePayload(opUser, "Kim")); errCode(err) != 7 {
		t.Fatalf("a delete with no server secret: %v, want PERMISSION_DENIED", err)
	}
	if len(nk.calls) != 0 || nk.users[opUser] == nil || len(nk.storage) != before {
		t.Fatal("a refused call changed something")
	}
}

func TestAdminDeleteUserChecksInput(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	nk.addMember(opCrew, opUser, "Kim")
	for name, c := range map[string]struct {
		payload string
		code    int
	}{
		"not json":           {`x`, 3},
		"a bad id":           {deletePayload("probe", "Kim"), 3},
		"the system user":    {deletePayload(systemUserID, ""), 3},
		"no reason":          {`{"user_id":"` + opUser + `","username":"Kim","actor":"admin"}`, 3},
		"no actor":           {`{"user_id":"` + opUser + `","username":"Kim","reason":"spam"}`, 3},
		"a long reason":      {`{"user_id":"` + opUser + `","username":"Kim","actor":"admin","reason":"` + strings.Repeat("a", 501) + `"}`, 3},
		"an unknown account": {deletePayload(opOther, "Kim"), 5},
		"another username":   {deletePayload(opUser, "kim"), 9},
		"no username":        {deletePayload(opUser, ""), 9},
	} {
		if _, err := opRPC(t, AdminDeleteUserRPC, nk, c.payload); errCode(err) != c.code {
			t.Errorf("%s: %v, want code %d", name, err, c.code)
		}
	}
	if len(nk.calls) != 0 || nk.users[opUser] == nil {
		t.Fatal("a call that was not right deleted the account")
	}
}

func TestAdminDeleteUserHandsTheCrewOver(t *testing.T) {
	unsetServerSecretT(t)
	store := useMemLedger(t)
	nk := newOperatorNk()
	f := useScrubInline(t)
	memEdgesOf(t, nk.delNk)
	seedHandCrew(t, nk.delNk, f, handCrew) // the owner and one member
	nk.addMemberAs(handCrew, handMem1, "Mo", 2)
	seedHandCrew(t, nk.delNk, f, handCrew2) // the owner alone

	if out, err := opRPC(t, AdminDeleteUserRPC, nk, deletePayload(handOwner, "Owner")); err != nil || out != `{"success":true}` {
		t.Fatalf("%q, %v", out, err)
	}
	if nk.users[handOwner] != nil {
		t.Fatal("the account is still there")
	}
	if nk.groups[handCrew] == nil || memberState(nk.delNk, handCrew, handMem1) != 0 {
		t.Fatalf("the crew with another member has no new owner: %v", nk.members[handCrew])
	}
	if nk.groups[handCrew2] != nil {
		t.Fatal("the crew with no other member is still there")
	}
	if left := crewLeftovers(t, nk.delNk, store, f, handCrew2); len(left) != 0 {
		t.Fatalf("left of the crew with no other member: %v", left)
	}
}

// The operator call leaves what DELETE /v2/account leaves.
func TestAdminDeleteUserScrubsLikeTheApp(t *testing.T) {
	unsetServerSecretT(t)
	run := func(t *testing.T, del func(t *testing.T, nk *operatorNk)) (left []string) {
		store := useMemLedger(t)
		nk := newOperatorNk()
		f := useScrubInline(t)
		memEdgesOf(t, nk.delNk)
		seedScrubCrew(t, nk.delNk, f, scrubCrew, true)
		seedScrubCrew(t, nk.delNk, f, leftCrew, false)
		if len(userTraces(t, nk.delNk, store, scrubCrew)) == 0 {
			t.Fatal("the seed does not name the user")
		}
		del(t, nk)
		for _, crew := range []string{scrubCrew, leftCrew} {
			if traces := userTraces(t, nk.delNk, store, crew); len(traces) != 0 {
				t.Fatalf("still names the user:\n%s", strings.Join(traces, "\n"))
			}
			for _, row := range crewRows(t, store, crew) {
				left = append(left, "row "+row.Type+" "+row.ActorID)
			}
		}
		for key := range nk.storage {
			left = append(left, "doc "+key)
		}
		for _, bucket := range []string{"clips", "snaps"} {
			for _, key := range f.keys(bucket) {
				left = append(left, bucket+" "+key)
			}
		}
		sort.Strings(left)
		return left
	}
	var app, operator []string
	t.Run("the app", func(t *testing.T) {
		app = run(t, func(t *testing.T, nk *operatorNk) { mustDeleteAccount(t, nk.delNk, goneUser) })
	})
	t.Run("the operator", func(t *testing.T) {
		operator = run(t, func(t *testing.T, nk *operatorNk) {
			if _, err := opRPC(t, AdminDeleteUserRPC, nk, deletePayload(goneUser, goneName)); err != nil {
				t.Fatal(err)
			}
		})
	})
	if len(app) == 0 || !reflect.DeepEqual(app, operator) {
		t.Fatalf("the app leaves\n%s\nthe operator leaves\n%s", strings.Join(app, "\n"), strings.Join(operator, "\n"))
	}
}

func TestAdminDeleteUserStopsWhenTheHandoverFails(t *testing.T) {
	unsetServerSecretT(t)
	useMemLedger(t)
	nk := newOperatorNk()
	f := useScrubInline(t)
	memEdgesOf(t, nk.delNk)
	seedHandCrew(t, nk.delNk, f, handCrew)
	nk.addMemberAs(handCrew, handMem1, "Mo", 2)
	nk.promoteErr = errors.New("database down")

	_, err := opRPC(t, AdminDeleteUserRPC, nk, deletePayload(handOwner, "Owner"))
	if errCode(err) != 14 || rpcToken(err) != "The account was not deleted. A crew of this person could not be handed to another member." {
		t.Fatalf("the answer is %v", err)
	}
	if len(nk.calls) != 0 || nk.users[handOwner] == nil || nk.groups[handCrew] == nil {
		t.Fatal("the account or the crew is gone")
	}
	if nk.storage[fakeStorageKey(UserScrubCollection, handOwner, SystemUserID)] != "" {
		t.Fatal("a scrub record of an account that stays")
	}
}

func TestAdminDeleteUserThatFails(t *testing.T) {
	unsetServerSecretT(t)
	store := useMemLedger(t)
	nk := newOperatorNk()
	f := useScrubInline(t)
	memEdgesOf(t, nk.delNk)
	seedScrubCrew(t, nk.delNk, f, scrubCrew, true)
	before := userTraces(t, nk.delNk, store, scrubCrew)
	nk.deleteErr = errors.New("database down")

	if _, err := opRPC(t, AdminDeleteUserRPC, nk, deletePayload(goneUser, goneName)); errCode(err) != 13 {
		t.Fatalf("the answer is %v, want INTERNAL", err)
	}
	if after := userTraces(t, nk.delNk, store, scrubCrew); !reflect.DeepEqual(after, before) {
		t.Fatal("a scrub ran for an account that stays")
	}
}

func TestAdminDeleteUserEndsVoiceAndStreams(t *testing.T) {
	const crew = "op-crew-delete"
	nk := &operatorNk{delNk: hostStreamCrew(t, crew)}
	useScrubInline(t)
	memEdgesOf(t, nk.delNk)
	hostStarts(t, nk.delNk, crew, "")
	ended := crewEventsNamed(mcOwner, crew, "stream_ended")
	seatInVoice("op-channel-2", "op-crew-voice", VoiceMemberState{UserID: mcHost, Username: "Host", JoinedAt: 1})

	if err := deleteAccountByOperator(ctxWithUser(""), testLogger(), nk, mcHost); err != nil {
		t.Fatal(err)
	}
	voiceRoomsMu.RLock()
	_, seated := voiceRooms["op-channel-2"]
	voiceRoomsMu.RUnlock()
	if seated || crewEventsNamed(mcOwner, crew, "stream_ended")-ended != 1 || storedFor(nk.delNk, StreamCollection, crew, mcHost) {
		t.Fatal("the voice or the stream of a deleted account goes on")
	}
}

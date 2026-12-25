package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// randomBytes makes the secure source give these bytes, and then its own.
func randomBytes(t *testing.T, b ...byte) {
	t.Helper()
	real := rand.Reader
	rand.Reader = io.MultiReader(bytes.NewReader(b), real)
	t.Cleanup(func() { rand.Reader = real })
}

// guessClock gives the test its own limiter and a clock to move.
func guessClock(t *testing.T) *time.Time {
	t.Helper()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	old := inviteGuesses
	inviteGuesses = newInviteGuessLimiter(func() time.Time { return now })
	t.Cleanup(func() { inviteGuesses = old })
	return &now
}

func readInviteObject(t *testing.T, nk *fakeQuestsNk, code string) inviteCodeObject {
	t.Helper()
	var o inviteCodeObject
	if err := json.Unmarshal([]byte(nk.storage[fakeStorageKey(InviteCodeCollection, code, SystemUserID)]), &o); err != nil {
		t.Fatalf("invite code %s: %v", code, err)
	}
	return o
}

func TestAnInviteCodeComesFromTheSecureSource(t *testing.T) {
	randomBytes(t, 0, 1, 2, 3, 4, 5, 30, 31, 255, 224, 255, 224, 255, 224, 255, 224)
	nk := newFakeQuestsNk()
	for _, want := range []string{"ABCD-EF89", "9A9A-9A9A"} {
		code, err := GenerateInviteCode(context.Background(), nk, testLogger(), "gc", "own")
		if err != nil || code != want {
			t.Fatalf("code = %q, %v, want %q", code, err, want)
		}
	}
}

func TestInviteCodesDiffer(t *testing.T) {
	nk := newFakeQuestsNk()
	shape := regexp.MustCompile(`^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$`)
	seen := map[string]bool{}
	for i := 0; i < 500; i++ {
		code, err := GenerateInviteCode(context.Background(), nk, testLogger(), "gc", "own")
		if err != nil || !shape.MatchString(code) || seen[code] {
			t.Fatalf("code %d = %q, %v, seen before: %v", i, code, err, seen[code])
		}
		seen[code] = true
	}
}

// A key that exists keeps its crew, and the new code gets another key.
func TestANewInviteCodeNeverTakesAKeyThatExists(t *testing.T) {
	randomBytes(t, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1)
	nk := newFakeQuestsNk()
	nk.put(InviteCodeCollection, "AAAA-AAAA", SystemUserID, inviteCodeObject{CrewID: "other"})
	code, err := GenerateInviteCode(context.Background(), nk, testLogger(), "gc", "own")
	if err != nil || code != "BBBB-BBBB" {
		t.Fatalf("code = %q, %v, want BBBB-BBBB", code, err)
	}
	if o := readInviteObject(t, nk, "AAAA-AAAA"); o.CrewID != "other" {
		t.Errorf("the taken code leads to %q now", o.CrewID)
	}
	if o := readInviteObject(t, nk, "BBBB-BBBB"); o.CrewID != "gc" || o.InviterUserID != "own" || !o.Strong || o.Custom {
		t.Errorf("the new code = %+v", o)
	}
}

func TestAnInviteCodeFailsWhenEveryKeyIsTaken(t *testing.T) {
	randomBytes(t, make([]byte, InviteCodeLength*maxCodeAttempts)...)
	nk := newFakeQuestsNk()
	nk.put(InviteCodeCollection, "AAAA-AAAA", SystemUserID, inviteCodeObject{CrewID: "other"})
	if code, err := GenerateInviteCode(context.Background(), nk, testLogger(), "gc", "own"); err == nil {
		t.Fatalf("code = %q, want an error", code)
	}
}

func TestAnInviteCodeFailsWhenTheStorageFails(t *testing.T) {
	nk := newFakeQuestsNk()
	nk.failWrites = InviteCodeCollection
	if code, err := GenerateInviteCode(context.Background(), nk, testLogger(), "gc", "own"); err == nil {
		t.Fatalf("code = %q, want an error", code)
	}
}

// ---------------------------------------------------------------------------
// The limit on lookups
// ---------------------------------------------------------------------------

// inviteNk holds a code from the secure source, an old code with no mark and
// a custom name, all of the crew gc.
func inviteNk() *fakeQuestsNk {
	nk := newFakeQuestsNk()
	nk.put(InviteCodeCollection, "NEWW-CODE", SystemUserID, inviteCodeObject{CrewID: "gc", Strong: true})
	nk.put(InviteCodeCollection, "OLDD-CODE", SystemUserID, map[string]string{"crew_id": "gc"})
	nk.put(InviteCodeCollection, "BRAWLBROS", SystemUserID, inviteCodeObject{CrewID: "gc", Custom: true})
	return nk
}

func lookupT(nk runtime.NakamaModule, user, code string) error {
	ctx := context.Background()
	if user != "" {
		ctx = ctxWithUser(user)
	}
	_, _, err := lookupInviteCode(ctx, testLogger(), nk, code)
	return err
}

func wantLookup(t *testing.T, what string, err error, code int) {
	t.Helper()
	got := 0
	if err != nil {
		got = errCode(err)
	}
	if got != code {
		t.Errorf("%s: code %d (%v), want %d", what, got, err, code)
	}
}

func TestAnAccountGetsTenWrongInviteCodes(t *testing.T) {
	now := guessClock(t)
	nk := inviteNk()
	for i := 0; i < inviteGuessesPerAccount; i++ {
		wantLookup(t, "wrong code", lookupT(nk, "u1", "XXXX-XXXX"), 5)
	}
	wantLookup(t, "one wrong code more", lookupT(nk, "u1", "XXXX-XXXX"), 9)
	wantLookup(t, "a right code over the limit", lookupT(nk, "u1", "NEWW-CODE"), 9)
	wantLookup(t, "another account", lookupT(nk, "u2", "OLDD-CODE"), 0)

	*now = now.Add(inviteGuessWindow)
	wantLookup(t, "after the window", lookupT(nk, "u1", "OLDD-CODE"), 0)
	wantLookup(t, "a wrong code after the window", lookupT(nk, "u1", "XXXX-XXXX"), 5)
}

func TestARightInviteCodeDoesNotCount(t *testing.T) {
	guessClock(t)
	nk := inviteNk()
	for i := 0; i < 3*inviteGuessesShared; i++ {
		for _, code := range []string{"NEWW-CODE", "OLDD-CODE", "BRAWLBROS"} {
			wantLookup(t, code, lookupT(nk, "u1", code), 0)
		}
	}
	wantLookup(t, "wrong code", lookupT(nk, "u1", "XXXX-XXXX"), 5)
}

// All callers share a second limit. Over it only a code from the secure
// source resolves. Every other code gets the answer of a wrong one, so the
// answer does not tell which code exists.
func TestAllCallersShareALimit(t *testing.T) {
	now := guessClock(t)
	nk := inviteNk()
	for i := 0; i < inviteGuessesShared; i++ {
		user := "" // the site and a client before sign-in have no session
		if i%2 == 0 {
			user = fmt.Sprintf("u%d", i)
		}
		wantLookup(t, "wrong code", lookupT(nk, user, "XXXX-XXXX"), 5)
	}
	for _, user := range []string{"", "fresh"} {
		wrong := lookupT(nk, user, "XXXX-XXXX")
		wantLookup(t, "wrong code over the limit", wrong, 9)
		for _, code := range []string{"OLDD-CODE", "BRAWLBROS"} {
			if err := lookupT(nk, user, code); err != wrong {
				t.Errorf("%s over the limit: %v, want the answer of a wrong code (%v)", code, err, wrong)
			}
		}
		wantLookup(t, "a code from the secure source", lookupT(nk, user, "NEWW-CODE"), 0)
	}

	*now = now.Add(inviteGuessWindow)
	wantLookup(t, "an old code after the window", lookupT(nk, "", "OLDD-CODE"), 0)
}

// A storage failure is no guess: it must not close the links of a crew.
func TestAStorageFailureDoesNotCount(t *testing.T) {
	guessClock(t)
	nk := inviteNk()
	nk.failReads = InviteCodeCollection
	for i := 0; i < inviteGuessesShared+1; i++ {
		wantLookup(t, "failed read", lookupT(nk, "u1", "OLDD-CODE"), 5)
	}
	nk.failReads = ""
	wantLookup(t, "the read works again", lookupT(nk, "u1", "OLDD-CODE"), 0)
}

// Calls at the same time get no more guesses than calls one by one.
func TestParallelLookupsStayUnderTheLimit(t *testing.T) {
	guessClock(t)
	nk := inviteNk()
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = lookupT(nk, "u1", "XXXX-XXXX")
		}()
	}
	wg.Wait()
	if got := nk.reads[InviteCodeCollection]; got != inviteGuessesPerAccount {
		t.Errorf("%d reads of the storage, want %d", got, inviteGuessesPerAccount)
	}
}

func TestTheSharedLimitLogsOneWarningInAWindow(t *testing.T) {
	now := guessClock(t)
	nk := inviteNk()
	l := newSignInLog()
	fill := func() {
		for i := 0; i < inviteGuessesShared+20; i++ {
			_, _, _ = lookupInviteCode(ctxWithUser(fmt.Sprintf("u%d", i)), l, nk, "XXXX-XXXX")
		}
	}
	fill()
	if len(*l.lines) != 1 || strings.Contains((*l.lines)[0], "XXXX") {
		t.Fatalf("warnings = %q, want one with no code in it", *l.lines)
	}
	*now = now.Add(inviteGuessWindow)
	fill()
	if len(*l.lines) != 2 {
		t.Errorf("warnings after the next window = %q, want two", *l.lines)
	}
}

func TestTheLimiterForgetsAccounts(t *testing.T) {
	now := guessClock(t)
	nk := inviteNk()
	for i := 0; i < 100; i++ {
		_ = lookupT(nk, fmt.Sprintf("u%d", i), "XXXX-XXXX")
	}
	*now = now.Add(inviteGuessWindow)
	_ = lookupT(nk, "last", "XXXX-XXXX")
	if got := len(inviteGuesses.accounts); got != 1 {
		t.Errorf("%d accounts kept after the window, want 1", got)
	}
	// A right code leaves nothing behind.
	_ = lookupT(nk, "right", "NEWW-CODE")
	if got := len(inviteGuesses.accounts); got != 1 {
		t.Errorf("%d accounts kept after a right code, want 1", got)
	}
}

// Every RPC that takes a code from a client gives the answer of the limit.
// The code is 9 and not 8: a shipped client shows 8 as "This crew is full."
// The words "too many join attempts" are the ones the invite page looks for.
func TestTheInviteRPCsAnswerWithTheLimit(t *testing.T) {
	for name, rpc := range map[string]func(*testing.T, runtime.NakamaModule) error{
		"join_by_invite_code": func(t *testing.T, nk runtime.NakamaModule) error {
			_, err := rpcT(t, JoinByInviteCodeRPC, nk, "u1", `{"code":"xxxx-xxxx"}`)
			return err
		},
		"resolve_crew_invite": func(t *testing.T, nk runtime.NakamaModule) error {
			_, err := rpcT(t, ResolveCrewInviteRPC, nk, "u1", `{"code":"xxxx-xxxx"}`)
			return err
		},
		"guest_voice_join": func(t *testing.T, nk runtime.NakamaModule) error {
			_, err := rpcT(t, GuestVoiceJoinRPC, nk, "u1", `{"code":"xxxx-xxxx","nickname":"x"}`)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			guessClock(t)
			nk := inviteNk()
			for i := 0; i < inviteGuessesPerAccount; i++ {
				wantLookup(t, "wrong code", rpc(t, nk), 5)
			}
			err := rpc(t, nk)
			wantLookup(t, "over the limit", err, 9)
			if err == nil || !strings.Contains(err.Error(), "too many join attempts") {
				t.Errorf("message = %v", err)
			}
		})
	}
}

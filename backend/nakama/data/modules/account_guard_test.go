package main

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The account guard (account_guard.go): the two switches and the pause of new
// accounts.

// testClock is the time of a guard in a test.
type testClock struct{ at time.Time }

func (c *testClock) now() time.Time          { return c.at }
func (c *testClock) forward(d time.Duration) { c.at = c.at.Add(d) }

// useGuard starts the guard of a new install and makes it the one of the
// hooks.
func useGuard(t *testing.T, nk *operatorNk) (*accountGuard, *testClock) {
	t.Helper()
	g := loadGuard(t, nk)
	clock := &testClock{at: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	g.now = clock.now
	prev := guard
	guard = g
	t.Cleanup(func() { guard = prev })
	return g, clock
}

func loadGuard(t *testing.T, nk *operatorNk) *accountGuard {
	t.Helper()
	prev := guard
	defer func() { guard = prev }()
	if err := startAccountGuard(context.Background(), testLogger(), nk); err != nil {
		t.Fatal(err)
	}
	return guard
}

func guardOnDisk(nk *operatorNk) string {
	return nk.storage[fakeStorageKey(accountGuardCollection, accountGuardKey, SystemUserID)]
}

func TestGuardIsOffOnANewInstall(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	if s := g.state(); s != (accountGuardState{}) || g.paused() {
		t.Fatalf("the state of a new install is %+v", s)
	}
	if guardOnDisk(nk) != "" {
		t.Fatal("the start wrote a state")
	}
	// The hooks run in tests and tools with no guard.
	var none *accountGuard
	if none.paused() || none.state() != (accountGuardState{}) {
		t.Fatal("no guard is not off")
	}
}

func TestGuardStartsWithAStateItCannotRead(t *testing.T) {
	nk := newOperatorNk()
	nk.storage[fakeStorageKey(accountGuardCollection, accountGuardKey, SystemUserID)] = `{"block":`
	if g := loadGuard(t, nk); g.state() != (accountGuardState{}) {
		t.Fatalf("the state is %+v", g.state())
	}
}

func TestPauseRefusesANewDevice(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	if err := g.pause(context.Background(), "admin", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	db := &scriptedDB{scripts: []scriptedRows{{match: "FROM user_device", columns: 1, rows: [][]driver.Value{{false}}}}}
	in := &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "0123456789abcdef"}, Create: wrapperspb.Bool(true)}
	out, err := BeforeAuthenticateDevice(ctxWithUser(""), testLogger(), db.open(t), nk, in)
	if out != nil || errCode(err) != 14 || rpcToken(err) != "New accounts are closed for a short time. Try again later." {
		t.Fatalf("a new device in a pause: %v, %v", out, err)
	}
	if !reflect.DeepEqual(db.got[0].args, []driver.Value{"0123456789abcdef"}) || strings.Contains(db.got[0].query, "0123") {
		t.Fatalf("the statement is %+v", db.got[0])
	}
}

func TestPauseLetsAKnownDeviceIn(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	if err := g.pause(context.Background(), "admin", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	db := &scriptedDB{scripts: []scriptedRows{{match: "FROM user_device", columns: 1, rows: [][]driver.Value{{true}}}}}
	in := &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "0123456789abcdef"}, Create: wrapperspb.Bool(true), Username: "kim"}
	out, err := BeforeAuthenticateDevice(ctxWithUser(""), testLogger(), db.open(t), nk, in)
	if err != nil || out != in || !out.GetCreate().GetValue() || out.GetUsername() != "kim" {
		t.Fatalf("a known device in a pause: %v, %v", out, err)
	}
}

// A device sign-in that asks for no account gets the answer of Nakama: no
// account.
func TestPauseLeavesASignInThatMakesNoAccount(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	if err := g.pause(context.Background(), "admin", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	db := &scriptedDB{}
	in := &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "0123456789abcdef"}, Create: wrapperspb.Bool(false)}
	if out, err := BeforeAuthenticateDevice(ctxWithUser(""), testLogger(), db.open(t), nk, in); err != nil || out != in || len(db.got) != 0 {
		t.Fatalf("%v, %v after %d statements", out, err, len(db.got))
	}
}

// With no answer from the database nobody knows if the device is new. The
// sign-in goes on and makes no account.
func TestPauseWithALookupThatFails(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	if err := g.pause(context.Background(), "admin", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	db := &scriptedDB{err: errors.New("database down")}
	out, err := BeforeAuthenticateDevice(ctxWithUser(""), testLogger(), db.open(t), nk, &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "0123456789abcdef"}})
	if err != nil || out.GetCreate() == nil || out.GetCreate().GetValue() {
		t.Fatalf("a lookup that fails: %v, %v, want Create false", out, err)
	}
}

func TestPauseTurnsCreateOff(t *testing.T) {
	t.Setenv(googleClientIDEnv, "google-app")
	t.Setenv(appleClientIDEnv, "apple-app")
	ctx := ctxWithUser("")
	t.Setenv(discordClientIDEnv, "1")
	providerAnswers(t, 200, discordAnswer("1", "2"), nil)
	for name, signIn := range map[string]func(create *wrapperspb.BoolValue) (*wrapperspb.BoolValue, error){
		"email": func(c *wrapperspb.BoolValue) (*wrapperspb.BoolValue, error) {
			out, err := BeforeAuthenticateEmail(ctx, testLogger(), nil, nil, &api.AuthenticateEmailRequest{Create: c})
			return out.GetCreate(), err
		},
		"google": func(c *wrapperspb.BoolValue) (*wrapperspb.BoolValue, error) {
			out, err := BeforeAuthenticateGoogle(ctx, testLogger(), nil, nil, &api.AuthenticateGoogleRequest{Create: c,
				Account: &api.AccountGoogle{Token: unsignedToken(map[string]interface{}{"aud": "google-app"})}})
			return out.GetCreate(), err
		},
		"apple": func(c *wrapperspb.BoolValue) (*wrapperspb.BoolValue, error) {
			out, err := BeforeAuthenticateApple(ctx, testLogger(), nil, nil, &api.AuthenticateAppleRequest{Create: c,
				Account: &api.AccountApple{Token: unsignedToken(map[string]interface{}{"aud": "apple-app"})}})
			return out.GetCreate(), err
		},
		"custom": func(c *wrapperspb.BoolValue) (*wrapperspb.BoolValue, error) {
			out, err := BeforeAuthenticateCustom(ctx, testLogger(), nil, nil, &api.AuthenticateCustomRequest{Create: c,
				Account: &api.AccountCustom{Id: "token", Vars: map[string]string{"provider": "discord"}}})
			return out.GetCreate(), err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, clock := useGuard(t, newOperatorNk())
			if got, err := signIn(nil); err != nil || got != nil {
				t.Fatalf("with no pause: create=%v, %v, want the request as it is", got, err)
			}
			if err := g.pause(context.Background(), "admin", guardPauseTime); err != nil {
				t.Fatal(err)
			}
			for _, create := range []*wrapperspb.BoolValue{nil, wrapperspb.Bool(true), wrapperspb.Bool(false)} {
				if got, err := signIn(create); err != nil || got == nil || got.GetValue() {
					t.Errorf("in a pause, asked with %v: create=%v, %v, want false", create, got, err)
				}
			}
			clock.forward(guardPauseTime)
			if got, err := signIn(wrapperspb.Bool(true)); err != nil || !got.GetValue() {
				t.Errorf("after the pause: create=%v, %v", got, err)
			}
		})
	}
}

func TestNoPauseReadsNoTable(t *testing.T) {
	nk := newOperatorNk()
	useGuard(t, nk)
	db := &scriptedDB{}
	in := &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "0123456789abcdef"}}
	out, err := BeforeAuthenticateDevice(ctxWithUser(""), testLogger(), db.open(t), nk, in)
	if err != nil || out != in || out.GetCreate() != nil || len(db.got) != 0 {
		t.Fatalf("%v, %v after %d statements, want the request as it is and no read", out, err, len(db.got))
	}
}

func TestPauseSurvivesARestart(t *testing.T) {
	nk := newOperatorNk()
	g, clock := useGuard(t, nk)
	if err := g.pause(context.Background(), "system", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	next := loadGuard(t, nk)
	next.now = clock.now
	if !next.paused() || next.state() != g.state() {
		t.Fatalf("after a restart the state is %+v, want %+v", next.state(), g.state())
	}
	clock.forward(guardPauseTime - time.Second)
	if !next.paused() {
		t.Fatal("the pause ended too early")
	}
	clock.forward(time.Second)
	if next.paused() || next.state() != (accountGuardState{}) {
		t.Fatalf("after 30 minutes the state is %+v", next.state())
	}
}

func TestPauseNeedsTheStore(t *testing.T) {
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	nk.failWrite[accountGuardCollection] = true
	if err := g.pause(context.Background(), "admin", guardPauseTime); err == nil {
		t.Fatal("a pause that is not stored gives no error")
	}
	if g.paused() {
		t.Fatal("a pause that a restart forgets is on")
	}
	if _, err := opRPC(t, AdminNewAccountsPauseRPC, nk, `{"on":true,"actor":"admin"}`); errCode(err) != 13 {
		t.Fatalf("the answer is %v, want INTERNAL", err)
	}
}

func TestEndOfAPauseHoldsTheAutomaticOne(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	g, clock := useGuard(t, nk)
	ctx := context.Background()
	if err := g.pause(ctx, "system", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	out, err := opRPC(t, AdminNewAccountsPauseRPC, nk, `{"on":false,"actor":"admin"}`)
	if err != nil {
		t.Fatal(err)
	}
	var s accountGuardState
	if err := json.Unmarshal([]byte(out), &s); err != nil || s.PausedUntil != 0 || s.PausedBy != "" || s.NoAutoPauseUntil != clock.at.Add(time.Hour).Unix() {
		t.Fatalf("the state after the end is %s", out)
	}
	if g.paused() {
		t.Fatal("the pause goes on")
	}
	clock.forward(guardNoAutoPause - time.Second)
	if err := g.pause(ctx, "system", guardPauseTime); !errors.Is(err, errAutoPauseHeld) || g.paused() {
		t.Fatalf("an automatic pause after %v: %v", guardNoAutoPause-time.Second, err)
	}
	if _, err := opRPC(t, AdminNewAccountsPauseRPC, nk, `{"on":true,"actor":"admin"}`); err != nil || !g.paused() {
		t.Fatalf("a pause by the operator: %v", err)
	}
	if s := g.state(); s.PausedBy != "admin" || s.PausedUntil != clock.at.Add(30*time.Minute).Unix() {
		t.Fatalf("the state is %+v", s)
	}
	clock.forward(guardPauseTime)
	if err := g.pause(ctx, "system", guardPauseTime); err != nil || !g.paused() {
		t.Fatalf("an automatic pause after the hour: %v", err)
	}
}

func TestGuardRPCsNeedTheServer(t *testing.T) {
	setServerSecretT(t, testServerSecret)
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	db := &scriptedDB{}
	for name, c := range map[string]struct {
		fn      rpcHandler
		payload string
	}{
		"admin_account_guard_get":  {AdminAccountGuardGetRPC, `{}`},
		"admin_account_guard_set":  {AdminAccountGuardSetRPC, `{"block":true,"pause":true,"actor":"admin"}`},
		"admin_new_accounts_pause": {AdminNewAccountsPauseRPC, `{"on":true,"actor":"admin"}`},
	} {
		if _, err := c.fn(serverCallCtx(nil), testLogger(), db.open(t), nk, c.payload); errCode(err) != 7 {
			t.Errorf("%s with no server secret: %v, want PERMISSION_DENIED", name, err)
		}
	}
	if g.state() != (accountGuardState{}) || len(db.got) != 0 {
		t.Fatal("a refused call did something")
	}
}

func TestGuardSetChecksInput(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	g, clock := useGuard(t, nk)
	for _, payload := range []string{`x`, `{}`, `{"actor":"admin"}`, `{"block":null,"actor":"admin"}`, `{"block":true,"pause":true}`, `{"block":true,"pause":true,"actor":" "}`, `{"block":"yes","pause":true,"actor":"admin"}`} {
		if _, err := opRPC(t, AdminAccountGuardSetRPC, nk, payload); errCode(err) != 3 {
			t.Errorf("%s: %v, want INVALID_ARGUMENT", payload, err)
		}
	}
	for _, payload := range []string{`x`, `{"actor":"admin"}`, `{"on":true}`} {
		if _, err := opRPC(t, AdminNewAccountsPauseRPC, nk, payload); errCode(err) != 3 {
			t.Errorf("%s: %v, want INVALID_ARGUMENT", payload, err)
		}
	}
	if g.state() != (accountGuardState{}) {
		t.Fatalf("the state is %+v after calls that were not right", g.state())
	}
	// A change of a switch leaves a pause that runs alone.
	if err := g.pause(context.Background(), "system", guardPauseTime); err != nil {
		t.Fatal(err)
	}
	out, err := opRPC(t, AdminAccountGuardSetRPC, nk, `{"block":true,"pause":false,"actor":"admin"}`)
	want := accountGuardState{Block: true, PausedUntil: clock.at.Add(30 * time.Minute).Unix(), PausedBy: "system"}
	if err != nil || g.state() != want {
		t.Fatalf("%v, the state is %+v, want %+v", err, g.state(), want)
	}
	if out != guardOnDisk(nk) {
		t.Fatalf("the answer is %s, stored is %s", out, guardOnDisk(nk))
	}
}

// A page that is old sends the switch that the operator pressed. The other one
// stays as it is stored.
func TestGuardSetLeavesTheOtherSwitch(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	g, _ := useGuard(t, nk)
	for _, c := range []struct {
		payload string
		want    accountGuardState
	}{
		{`{"block":true,"actor":"admin"}`, accountGuardState{Block: true}},
		{`{"pause":true,"actor":"admin"}`, accountGuardState{Block: true, Pause: true}},
		{`{"block":false,"actor":"admin"}`, accountGuardState{Pause: true}},
	} {
		out, err := opRPC(t, AdminAccountGuardSetRPC, nk, c.payload)
		if err != nil || g.state() != c.want || out != guardOnDisk(nk) {
			t.Fatalf("%s: %s, %v, the state is %+v, want %+v", c.payload, out, err, g.state(), c.want)
		}
	}
}

func TestGuardGetGivesTheBannedAccounts(t *testing.T) {
	unsetServerSecretT(t)
	nk := newOperatorNk()
	useGuard(t, nk)
	db := &scriptedDB{scripts: []scriptedRows{{match: "disable_time >", columns: 7}}}
	out, err := AdminAccountGuardGetRPC(serverCallCtx(nil), testLogger(), db.open(t), nk, `{}`)
	if err != nil || out != `{"block":false,"pause":false,"paused_until":0,"paused_by":"","no_auto_pause_until":0,"banned":[]}` {
		t.Fatalf("%s, %v", out, err)
	}
	if _, err := AdminAccountGuardGetRPC(serverCallCtx(nil), testLogger(), (&scriptedDB{err: errors.New("down")}).open(t), nk, `{}`); errCode(err) != 13 {
		t.Fatalf("a read that fails: %v, want INTERNAL", err)
	}
}

// Clients can neither read nor write the state.
func TestGuardStateIsForTheServer(t *testing.T) {
	read := func(file string) string {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	src := read("account_guard.go")
	if !strings.Contains(src, "PermissionRead: 0, PermissionWrite: 0") {
		t.Fatal("the state is not closed for clients")
	}
	main := read("main.go")
	if at, events := strings.Index(main, "startAccountGuard("), strings.Index(main, "startServiceEvents("); at < 0 || at > events {
		t.Fatal("the guard does not start before the service events and the hooks")
	}
}

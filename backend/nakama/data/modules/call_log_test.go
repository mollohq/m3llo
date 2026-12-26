package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

const callLogUser = "11111111-1111-4111-8111-111111111111"

// newTestCallLog gives a call log with a clock that the test moves.
func newTestCallLog() (l *callLog, lines func() []string, clock *time.Time) {
	log := newEventsLog()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	return newCallLog(log, func() time.Time { return now }), log.all, &now
}

func TestCallLogLine(t *testing.T) {
	l, lines, _ := newTestCallLog()
	l.watch(callLogUser)
	for i := 0; i < 3; i++ {
		l.note(callLogUser, "crew_feed", true)
	}
	l.note(callLogUser, "ListGroups", true)
	for i := 0; i < 5; i++ {
		l.note(callLogUser, "join_by_invite_code", false)
	}
	l.flush()
	want := []string{"info calls: account=" + callLogUser + " ok=crew_feed:3,ListGroups:1 refused=join_by_invite_code:5"}
	if got := lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("log = %q, want %q", got, want)
	}
	l.flush()
	if got := lines(); len(got) != 1 {
		t.Errorf("a minute with no calls has a line: %q", got[1:])
	}
	l.note(callLogUser, "join_by_invite_code", false)
	l.flush()
	if got := lines(); len(got) != 2 || got[1] != "info calls: account="+callLogUser+" refused=join_by_invite_code:1" {
		t.Errorf("log = %q", got)
	}
}

func TestCallLogOnlyWatchedAccounts(t *testing.T) {
	l, lines, _ := newTestCallLog()
	l.watch("")
	l.note(callLogUser, "crew_feed", true)
	l.note("", "crew_feed", true)
	l.flush()
	if got := lines(); len(got) != 0 {
		t.Errorf("log = %q", got)
	}
	// An install with no call log.
	var none *callLog
	none.watch(callLogUser)
	none.note(callLogUser, "crew_feed", true)
	none.flush()
	if got := none.wrap(nil); got != nil {
		t.Errorf("wrap = %v", got)
	}
}

func TestCallLogEndsAfterADay(t *testing.T) {
	l, lines, now := newTestCallLog()
	l.watch(callLogUser)
	*now = now.Add(24*time.Hour - time.Minute)
	l.note(callLogUser, "crew_feed", true)
	l.flush()
	if got := lines(); len(got) != 1 {
		t.Fatalf("log inside the day = %q", got)
	}
	*now = now.Add(2 * time.Minute)
	l.note(callLogUser, "crew_feed", true)
	l.flush()
	if got := lines(); len(got) != 1 {
		t.Errorf("log after the day = %q", got)
	}
	if len(l.accounts) != 0 {
		t.Errorf("%d accounts are kept after their day", len(l.accounts))
	}
}

func TestCallLogWatchesANewAccountAndATrap(t *testing.T) {
	t.Cleanup(func() { accountCalls = nil })
	ctx := ctxWithUser(callLogUser)
	for _, tc := range []struct {
		name string
		do   func()
		want bool
	}{
		{"a new account", func() { logSignIn(ctx, testLogger(), "device", &api.Session{Created: true}) }, true},
		{"a known account", func() { logSignIn(ctx, testLogger(), "device", &api.Session{Created: false}) }, false},
		{"a call that no app makes", func() { noteEvent("trap_call", "AddFriends", callLogUser) }, true},
		{"a server call", func() { noteEvent("refused_server_call", "crew_state", callLogUser) }, true},
		{"another event", func() { noteEvent("new_account", "device", callLogUser) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accountCalls, _, _ = newTestCallLog()
			tc.do()
			if _, got := accountCalls.accounts[callLogUser]; got != tc.want {
				t.Errorf("watched = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCallLogStaysSmall(t *testing.T) {
	l, lines, _ := newTestCallLog()
	for i := 0; i < 10_000; i++ {
		id := fmt.Sprintf("user_%d", i)
		l.watch(id)
		l.note(id, "crew_feed", true)
	}
	// The account with the most calls must not fall out of the log.
	for i := 0; i < 10; i++ {
		l.note("user_4999", "crew_feed", true)
	}
	if len(l.accounts) != 5000 {
		t.Errorf("%d accounts are kept, want 5000", len(l.accounts))
	}
	l.flush()
	got := lines()
	if len(got) != 201 {
		t.Fatalf("%d lines, want 201", len(got))
	}
	if !strings.Contains(got[0], "account=user_4999 ") {
		t.Errorf("the first line is %q", got[0])
	}
	if last := got[200]; !strings.Contains(last, "4800") {
		t.Errorf("the last line is %q, want the number of accounts left out", last)
	}
	l.flush()
	if n := len(lines()); n != 201 {
		t.Errorf("the calls that were left out come again: %d lines", n)
	}
}

// keepingInitializer keeps the functions that the module registers.
type keepingInitializer struct {
	runtime.Initializer
	rpc    map[string]func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error)
	rt     map[string]func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *rtapi.Envelope) (*rtapi.Envelope, error)
	groups func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.ListGroupsRequest) (*api.ListGroupsRequest, error)

	deleteAccount func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule) error
	deletedGroup  func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.DeleteGroupRequest) error
}

func (k *keepingInitializer) RegisterBeforeDeleteAccount(fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule) error) error {
	k.deleteAccount = fn
	return nil
}

func (k *keepingInitializer) RegisterAfterDeleteGroup(fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.DeleteGroupRequest) error) error {
	k.deletedGroup = fn
	return nil
}

func (k *keepingInitializer) RegisterRpc(id string, fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error)) error {
	k.rpc[id] = fn
	return nil
}

func (k *keepingInitializer) RegisterBeforeRt(id string, fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *rtapi.Envelope) (*rtapi.Envelope, error)) error {
	k.rt[id] = fn
	return errors.New("rt error")
}

func (k *keepingInitializer) RegisterBeforeListGroups(fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.ListGroupsRequest) (*api.ListGroupsRequest, error)) error {
	k.groups = fn
	return nil
}

func TestCallLogWrapKeepsTheAnswer(t *testing.T) {
	l, lines, _ := newTestCallLog()
	l.watch(callLogUser)
	k := &keepingInitializer{
		rpc: map[string]func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error){},
		rt:  map[string]func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *rtapi.Envelope) (*rtapi.Envelope, error){},
	}
	in := l.wrap(k)
	refusal := runtime.NewError("no", 7)
	ctx := ctxWithUser(callLogUser)

	if err := in.RegisterRpc("crew_feed", func(_ context.Context, _ runtime.Logger, _ *sql.DB, _ runtime.NakamaModule, payload string) (string, error) {
		if payload == "bad" {
			return "partial", refusal
		}
		return "answer to " + payload, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := k.rpc["crew_feed"](ctx, nil, nil, nil, "p"); got != "answer to p" || err != nil {
		t.Errorf("rpc = %q, %v", got, err)
	}
	if got, err := k.rpc["crew_feed"](ctx, nil, nil, nil, "bad"); got != "partial" || err != error(refusal) {
		t.Errorf("refused rpc = %q, %v", got, err)
	}

	request := &api.ListGroupsRequest{Name: "a"}
	if err := in.RegisterBeforeListGroups(func(_ context.Context, _ runtime.Logger, _ *sql.DB, _ runtime.NakamaModule, in *api.ListGroupsRequest) (*api.ListGroupsRequest, error) {
		return in, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := k.groups(ctx, nil, nil, nil, request); got != request || err != nil {
		t.Errorf("hook = %v, %v", got, err)
	}

	if err := in.RegisterBeforeRt("ChannelJoin", func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *rtapi.Envelope) (*rtapi.Envelope, error) {
		return nil, refusal
	}); err == nil || err.Error() != "rt error" {
		t.Errorf("the error of the registration is %v", err)
	}
	if got, err := k.rt["ChannelJoin"](ctx, nil, nil, nil, &rtapi.Envelope{}); got != nil || err != error(refusal) {
		t.Errorf("rt hook = %v, %v", got, err)
	}

	l.flush()
	want := []string{"info calls: account=" + callLogUser + " ok=crew_feed:1,ListGroups:1 refused=crew_feed:1,rt.ChannelJoin:1"}
	if got := lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// Every built-in call that a client may make counts under its own name. The
// list comes from the source of the module, so a new hook cannot be missed.
// Sign-in and link have lines of their own (sign_in.go).
func TestCallLogCountsTheBuiltinCalls(t *testing.T) {
	counts, err := os.ReadFile("call_log.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := regexp.MustCompile(`initializer\.RegisterBefore(\w+)\(Before\w+\)`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range registered.FindAllStringSubmatch(string(src), -1) {
			call := m[1]
			if strings.HasPrefix(call, "Authenticate") || strings.HasPrefix(call, "Link") {
				continue
			}
			// These two are always refused, and that has a line of its own.
			if call == "ListStorageObjects" || call == "DeleteStorageObjects" {
				continue
			}
			found++
			if !strings.Contains(string(counts), "c.Initializer.RegisterBefore"+call+"(counted(c.log, \""+call+"\", fn))") &&
				!strings.Contains(string(counts), "c.log.note(builtinCaller(ctx), \""+call+"\"") {
				t.Errorf("%s does not count", call)
			}
		}
	}
	if found < 13 {
		t.Errorf("the test found only %d hooks", found)
	}
}

func TestCallLogCountsWhatDeletes(t *testing.T) {
	l, lines, _ := newTestCallLog()
	l.watch(callLogUser)
	k := &keepingInitializer{}
	in := l.wrap(k)
	refusal := runtime.NewError("no", 7)
	ctx := ctxWithUser(callLogUser)

	var answer error
	if err := in.RegisterBeforeDeleteAccount(func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule) error { return answer }); err != nil {
		t.Fatal(err)
	}
	if err := in.RegisterAfterDeleteGroup(func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.DeleteGroupRequest) error {
		return answer
	}); err != nil {
		t.Fatal(err)
	}
	for _, answer = range []error{nil, refusal} {
		if err := k.deleteAccount(ctx, nil, nil, nil); err != answer {
			t.Errorf("delete account = %v, want %v", err, answer)
		}
		if err := k.deletedGroup(ctx, nil, nil, nil, &api.DeleteGroupRequest{}); err != answer {
			t.Errorf("delete group = %v, want %v", err, answer)
		}
	}
	l.flush()
	// After the delete of a group the call was made, whatever our hook says.
	want := []string{"info calls: account=" + callLogUser + " ok=DeleteAccount:1,DeleteGroup:2 refused=DeleteAccount:1"}
	if got := lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// InitModule needs a full Nakama initializer, so this test reads the source.
func TestCallLogIsWired(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	wrap := strings.Index(src, "initializer = accountCalls.wrap(initializer)")
	first := strings.Index(src, "initializer.Register")
	events := strings.Index(src, "startServiceEvents(")
	if wrap < 0 || wrap > first || wrap > events {
		t.Error("main.go does not wrap the initializer before the first registration")
	}
	for _, call := range []string{"go accountCalls.run(ctx)", "accountCalls.watchNewAccounts(ctx, db)"} {
		if !strings.Contains(src, call) {
			t.Errorf("main.go has no %s", call)
		}
	}
}

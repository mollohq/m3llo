package main

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

// holdServiceEvents gives a sender that only keeps the events, and a function
// that reads them as "kind detail user n".
func holdServiceEvents(t *testing.T) func() []string {
	t.Helper()
	s := newServiceEvents(quickEvents("http://events.test"), newFakeGuestNk(), testLogger())
	serviceEventSender = s
	t.Cleanup(func() { serviceEventSender = nil })
	return func() []string {
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []string
		for _, e := range s.queue {
			out = append(out, fmt.Sprintf("%s %s %s %d", e.kind, e.detail, e.userID, e.n))
		}
		return out
	}
}

func TestServiceEventsCalls(t *testing.T) {
	const user = "11111111-1111-4111-8111-111111111111"
	asUser := ctxWithUser(user)
	log := testLogger()
	withHeader := func(ctx context.Context, value string) context.Context {
		return context.WithValue(ctx, runtime.RUNTIME_CTX_HEADERS, map[string][]string{serverRPCSecretHeader: {value}})
	}
	write := func(objects ...*api.WriteStorageObject) {
		if _, err := BeforeWriteStorageObjects(asUser, log, nil, newStorageWriteNk(), swWrite(objects...)); err == nil {
			t.Error("the write was not refused")
		}
	}

	for _, tc := range []struct {
		name   string
		secret string
		do     func()
		want   []string
	}{
		{"server call with a user session", "s", func() { _ = requireServerCaller(asUser, "crew_state") },
			[]string{"refused_server_call crew_state " + user + " 1"}},
		{"server call with a user session, install with no secret", "", func() { _ = requireServerCaller(asUser, "crew_state") },
			[]string{"refused_server_call crew_state " + user + " 1"}},
		{"server call with no secret in it", "s", func() { _ = requireServerCaller(context.Background(), "crew_state") },
			[]string{"refused_server_call crew_state  1"}},
		{"server call with a wrong secret", "s", func() { _ = requireServerCaller(withHeader(context.Background(), "x"), "crew_state") },
			[]string{"refused_server_call crew_state  1"}},
		{"server call with the secret", "s", func() { _ = requireServerCaller(withHeader(context.Background(), "s"), "crew_state") }, nil},
		{"server call, install with no secret", "", func() { _ = requireServerCaller(context.Background(), "crew_state") }, nil},

		{"built-in call", "", func() {
			hook := refuseBuiltinCall[*api.AddFriendsRequest]("AddFriends")
			_, _ = hook(asUser, log, nil, nil, nil)
			_, _ = hook(asUser, log, nil, nil, nil)
		}, []string{"trap_call AddFriends " + user + " 2"}},
		{"realtime message", "", func() { _, _ = refuseBuiltinRt("MatchCreate")(asUser, log, nil, nil, &rtapi.Envelope{}) },
			[]string{"trap_call rt.MatchCreate " + user + " 1"}},

		{"storage read", "", func() {
			_, _ = BeforeReadStorageObjects(asUser, log, nil, nil, &api.ReadStorageObjectsRequest{ObjectIds: []*api.ReadStorageObjectId{
				{Collection: "evil-collection", Key: "evil-key", UserId: "evil-user"}, {Collection: "evil-collection"},
			}})
		}, []string{"trap_call ReadStorageObjects " + user + " 1"}},
		{"storage read of the caller's own object", "", func() {
			_, _ = BeforeReadStorageObjects(asUser, log, nil, nil, &api.ReadStorageObjectsRequest{ObjectIds: []*api.ReadStorageObjectId{{Collection: "chat_read", UserId: user}}})
		}, nil},
		{"storage list", "", func() {
			_, _ = BeforeListStorageObjects(asUser, log, nil, nil, &api.ListStorageObjectsRequest{Collection: "evil-collection"})
		}, []string{"trap_call ListStorageObjects " + user + " 1"}},
		{"storage delete", "", func() {
			_, _ = BeforeDeleteStorageObjects(asUser, log, nil, nil, &api.DeleteStorageObjectsRequest{})
		}, []string{"trap_call DeleteStorageObjects " + user + " 1"}},
		{"storage write to another collection", "", func() { write(swObject("evil-collection", "evil-key", "{}", 1, 1)) },
			[]string{"trap_call WriteStorageObjects " + user + " 1"}},
		{"storage write of too many objects", "", func() { write(make([]*api.WriteStorageObject, clientStorageWriteMaxObjects+1)...) },
			[]string{"trap_call WriteStorageObjects " + user + " 1"}},
		{"storage write with no user", "", func() {
			_, _ = BeforeWriteStorageObjects(context.Background(), log, nil, nil, &api.WriteStorageObjectsRequest{})
		}, []string{"trap_call WriteStorageObjects  1"}},
		{"avatar value that is not accepted", "", func() { write(swObject("avatars", "current", "{", 2, 1)) }, nil},
		{"chat cursor value that is not accepted", "", func() { write(swObject("chat_read", swOtherCrew, "{", 1, 1)) }, nil},
		{"chat cursor of a crew of others", "", func() { write(swObject("chat_read", swOtherCrew, swCursorValue(t), 1, 1)) }, nil},

		{"invite codes over the shared limit", "", func() {
			l := newInviteGuessLimiter(time.Now)
			_ = l.refuseShared(log)
			_ = l.refuseShared(log)
		}, []string{"invite_codes_limited   1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(serverRPCSecretEnv, tc.secret)
			t.Setenv(serverRPCOpenEnv, "")
			events := holdServiceEvents(t)
			tc.do()
			got := events()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("events = %q, want %q", got, tc.want)
			}
			if strings.Contains(strings.Join(got, " "), "evil") {
				t.Errorf("an event has text of the caller: %q", got)
			}
		})
	}
}

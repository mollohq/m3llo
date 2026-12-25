package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

// A new version of Nakama can bring new API calls and realtime messages. A
// client can use them at once. These tests compare the module with the whole
// interface of the Nakama version in go.mod: each call and each message has a
// hook, or a line here that says why it has none.

// openCalls are the API calls with no before hook.
var openCalls = map[string]string{
	"AuthenticateDevice": "a sign-in that the client uses, logged by the after hook",
	"AuthenticateEmail":  "a sign-in that the client uses, logged by the after hook",
	"LinkDevice":         "adds a device to the own account, logged by the after hook",
	"LinkEmail":          "adds an email to the own account, logged by the after hook",
	"SessionRefresh":     "takes the refresh token of the caller",
	"SessionLogout":      "ends the session of the caller",
	"GetAccount":         "gives the account of the caller",
	"DeleteGroup":        "Nakama lets the owner only. AfterDeleteCrew removes the data",
}

// openMessages are the realtime messages of a client with no before hook.
var openMessages = map[string]string{
	"ChannelLeave":         "leaves a channel of the caller",
	"ChannelMessageUpdate": "Nakama lets the sender only",
	"ChannelMessageRemove": "Nakama lets the sender only",
	"MatchDataSend":        "Nakama has no hook for it, and no client can be in a match",
	"PartyDataSend":        "Nakama has no hook for it, and no client can be in a party",
	"Ping":                 "keeps the connection open",
	"Pong":                 "keeps the connection open",
	"Rpc":                  "each RPC has its own checks",
}

// serverMessages are the realtime messages that the server sends. Nakama
// takes none of them from a client.
var serverMessages = map[string]bool{
	"Channel": true, "ChannelMessage": true, "ChannelMessageAck": true, "ChannelPresenceEvent": true,
	"Error": true, "Match": true, "MatchData": true, "MatchPresenceEvent": true,
	"MatchmakerMatched": true, "MatchmakerTicket": true, "Notifications": true,
	"Party": true, "PartyData": true, "PartyJoinRequest": true, "PartyLeader": true,
	"PartyMatchmakerTicket": true, "PartyPresenceEvent": true,
	"Status": true, "StatusPresenceEvent": true, "StreamData": true, "StreamPresenceEvent": true,
}

// moduleSource is the source of the module without its tests.
func moduleSource(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(raw)
	}
	return all.String()
}

func TestEveryNakamaCallHasAHookOrAReason(t *testing.T) {
	src := moduleSource(t)
	initializer := reflect.TypeOf((*runtime.Initializer)(nil)).Elem()
	for call := range openCalls {
		if _, exists := initializer.MethodByName("RegisterBefore" + call); !exists {
			t.Errorf("Nakama has no API call %s. Remove it from openCalls", call)
		}
	}
	seen := 0
	for i := 0; i < initializer.NumMethod(); i++ {
		call, isBefore := strings.CutPrefix(initializer.Method(i).Name, "RegisterBefore")
		if !isBefore || call == "Rt" {
			continue
		}
		seen++
		hooked := strings.Contains(src, "initializer.RegisterBefore"+call+"(")
		_, open := openCalls[call]
		if !hooked && !open {
			t.Errorf("the API call %s has no before hook and no reason in openCalls", call)
		}
		if hooked && open {
			t.Errorf("the API call %s has a before hook. Remove it from openCalls", call)
		}
	}
	if seen < 80 {
		t.Fatalf("only %d calls found in runtime.Initializer", seen)
	}
}

func TestEveryRealtimeMessageHasAHookOrAReason(t *testing.T) {
	src := moduleSource(t)
	envelope := (&rtapi.Envelope{}).ProtoReflect().Descriptor()
	fields := envelope.Oneofs().ByName("message").Fields()
	if fields.Len() < 45 {
		t.Fatalf("only %d messages found in rtapi.Envelope", fields.Len())
	}
	for i := 0; i < fields.Len(); i++ {
		// The hook name is the field name in camel case: channel_join is
		// ChannelJoin.
		name := ""
		for _, part := range strings.Split(string(fields.Get(i).Name()), "_") {
			name += strings.ToUpper(part[:1]) + part[1:]
		}
		if serverMessages[name] {
			continue
		}
		hooked := strings.Contains(src, `"`+name+`",`)
		_, open := openMessages[name]
		if !hooked && !open {
			t.Errorf("the realtime message %s has no before hook and no reason in openMessages", name)
		}
	}
}

package main

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The actions that the receiver of the service events can ask for
// (account_guard.go).

// notedEvents holds the events back. The function gives them, as "kind detail
// user n", and forgets them.
func notedEvents(t *testing.T) func() []string {
	t.Helper()
	held := holdServiceEvents(t)
	return func() []string {
		out := held()
		serviceEventSender.take()
		return out
	}
}

func testUserID(n int) string { return fmt.Sprintf("ffffffff-1111-4000-8000-%012d", n) }

// actingGuard has both switches on and knows the accounts of the last day.
// noted gives the events since the last call: "kind detail user count".
func actingGuard(t *testing.T, recent ...string) (g *accountGuard, nk *operatorNk, clock *testClock, noted func() []string) {
	t.Helper()
	noted = notedEvents(t)
	nk = newOperatorNk()
	g, clock = useGuard(t, nk)
	if err := g.change(context.Background(), func(s *accountGuardState) error { s.Block, s.Pause = true, true; return nil }); err != nil {
		t.Fatal(err)
	}
	g.recent = func(context.Context, time.Time) ([]recentAccount, error) {
		var out []recentAccount
		for _, id := range recent {
			out = append(out, recentAccount{ID: id, Banned: nk.banned[id]})
		}
		return out, nil
	}
	return g, nk, clock, noted
}

func testWho(userID string) string { return serviceEventSender.who(userID) }

func block(userID string) guardAction {
	return guardAction{Do: "block", Who: testWho(userID), Why: "word"}
}

func applied(g *accountGuard, actions ...guardAction) {
	g.apply(context.Background(), actions, testWho)
}

func TestActionBlocksANewAccount(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opOther, opUser)
	applied(g, block(opUser))
	if !reflect.DeepEqual(nk.bans, []string{opUser}) {
		t.Fatalf("bans = %v", nk.bans)
	}
	if b := nk.banRecord(t, opUser); b == nil || b.By != "system" || b.Reason != "word" || b.At == "" {
		t.Fatalf("the record is %+v", b)
	}
	if got, want := noted(), []string{"account_blocked  " + opUser + " 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestActionNeverBlocksAnOldAccount(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opOther)
	applied(g, block(opUser))
	if len(nk.bans) != 0 {
		t.Fatalf("bans = %v", nk.bans)
	}
	if got, want := noted(), []string{"action_refused unknown_account  1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// The database gives the accounts of the last 24 hours and never the system
// user.
func TestRecentAccounts(t *testing.T) {
	db := &scriptedDB{scripts: []scriptedRows{{match: "FROM users", columns: 2, rows: [][]driver.Value{{opUser, false}, {opOther, true}}}}}
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	got, err := recentAccounts(context.Background(), db.open(t), now)
	if err != nil || !reflect.DeepEqual(got, []recentAccount{{ID: opUser}, {ID: opOther, Banned: true}}) {
		t.Fatalf("%+v, %v", got, err)
	}
	s := db.got[0]
	if !strings.Contains(s.query, "create_time > $1") || !strings.Contains(s.query, "id != $2") || !strings.Contains(s.query, "ORDER BY create_time DESC") {
		t.Errorf("the statement is %s", s.query)
	}
	if !reflect.DeepEqual(s.args, []driver.Value{now.Add(-24 * time.Hour), systemUserID, int64(20000)}) {
		t.Errorf("values = %v", s.args)
	}
	if _, err := recentAccounts(context.Background(), (&scriptedDB{err: errors.New("down")}).open(t), now); err == nil {
		t.Error("a read that fails gives no error")
	}
	if _, err := recentAccounts(context.Background(), nil, now); err == nil {
		t.Error("no database gives no error")
	}
}

func TestActionWithTheSwitchOff(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opUser)
	set := func(block, pause bool) {
		if err := g.change(context.Background(), func(s *accountGuardState) error { s.Block, s.Pause = block, pause; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	both := []guardAction{block(opUser), {Do: "pause", Minutes: 30}}
	set(false, false)
	applied(g, both...)
	if len(nk.bans) != 0 || g.paused() || len(noted()) != 0 {
		t.Fatalf("with both switches off: bans %v, paused %v", nk.bans, g.paused())
	}
	set(false, true)
	applied(g, both...)
	if len(nk.bans) != 0 || !g.paused() {
		t.Fatalf("with the pause only: bans %v, paused %v", nk.bans, g.paused())
	}
	if err := g.endPause(context.Background()); err != nil {
		t.Fatal(err)
	}
	set(true, false)
	applied(g, both...)
	if len(nk.bans) != 1 || g.paused() {
		t.Fatalf("with the block only: bans %v, paused %v", nk.bans, g.paused())
	}
	// An install with no guard ignores every action.
	var none *accountGuard
	none.apply(context.Background(), both, testWho)
}

func TestTheSameActionTwice(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opUser)
	applied(g, block(opUser), block(opUser))
	applied(g, block(opUser))
	if len(nk.bans) != 1 {
		t.Fatalf("bans = %v, want one", nk.bans)
	}
	if got, want := noted(), []string{"account_blocked  " + opUser + " 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if len(g.blockedAt) != 1 {
		t.Fatalf("the limit counts %d bans", len(g.blockedAt))
	}
}

// The operator has the last word: an account that the operator unbanned is not
// blocked by itself again. The receiver hears why.
func TestAnUnbanHolds(t *testing.T) {
	unsetServerSecretT(t)
	g, nk, _, noted := actingGuard(t, opUser)
	nk.addMember(opCrew, opUser, "Kim")
	applied(g, block(opUser))
	if _, err := opRPC(t, AdminUnbanUserRPC, nk, `{"user_id":"`+opUser+`","reason":"a mistake","actor":"admin"}`); err != nil {
		t.Fatal(err)
	}
	noted()
	applied(g, block(opUser))
	if nk.banned[opUser] {
		t.Fatal("the system blocked a person that the operator let in")
	}
	if got, want := noted(), []string{"action_refused unbanned  1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// An account that the operator banned first is not banned over it: the record
// of the operator stays.
func TestActionLeavesABanOfTheOperator(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opUser)
	if err := banAccount(context.Background(), testLogger(), nk, opUser, accountBan{By: banByAdmin, Reason: "spam"}); err != nil {
		t.Fatal(err)
	}
	applied(g, block(opUser))
	if b := nk.banRecord(t, opUser); b == nil || b.By != banByAdmin || len(nk.bans) != 1 || len(noted()) != 0 {
		t.Fatalf("record %+v, bans %v", b, nk.bans)
	}
}

func TestTheLimitOfBlocks(t *testing.T) {
	var ids []string
	var actions []guardAction
	g, nk, clock, noted := actingGuard(t)
	for i := 0; i < 23; i++ {
		ids = append(ids, testUserID(i))
		actions = append(actions, block(testUserID(i)))
	}
	g.recent = func(context.Context, time.Time) ([]recentAccount, error) {
		var out []recentAccount
		for _, id := range ids {
			out = append(out, recentAccount{ID: id, Banned: nk.banned[id]})
		}
		return out, nil
	}
	if err := g.change(context.Background(), func(s *accountGuardState) error { s.Pause = false; return nil }); err != nil {
		t.Fatal(err)
	}
	applied(g, actions[:15]...)
	clock.forward(30 * time.Minute)
	applied(g, actions[15:22]...)
	if len(nk.bans) != 20 || g.paused() {
		t.Fatalf("%d bans, paused %v, want 20 and no pause", len(nk.bans), g.paused())
	}
	if got := noted(); len(got) != 21 || got[20] != "action_refused limit  2" {
		t.Fatalf("events = %v", got)
	}

	// Over the limit it is a flood: with the switch on, new accounts stop.
	if err := g.change(context.Background(), func(s *accountGuardState) error { s.Pause = true; return nil }); err != nil {
		t.Fatal(err)
	}
	applied(g, actions[20])
	if len(nk.bans) != 20 || g.state().PausedBy != banBySystem {
		t.Fatalf("%d bans, the state is %+v", len(nk.bans), g.state())
	}
	if got, want := noted(), []string{"action_refused limit  1", "accounts_paused   1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}

	// One hour after the first 15, there is room for 15.
	clock.forward(30 * time.Minute)
	applied(g, actions[20:]...)
	if len(nk.bans) != 23 {
		t.Fatalf("%d bans after the hour, want 23", len(nk.bans))
	}
	if n := g.blocksInLastHour(); n != 8 {
		t.Fatalf("the last hour has %d bans, want the 5 of before and 3 new ones", n)
	}
}

func TestActionPauseIsAtMost30Minutes(t *testing.T) {
	g, _, clock, noted := actingGuard(t)
	applied(g, guardAction{Do: "pause", Minutes: 600})
	end := clock.at.Add(30 * time.Minute).Unix()
	if s := g.state(); s.PausedUntil != end || s.PausedBy != banBySystem {
		t.Fatalf("the state is %+v", s)
	}
	clock.forward(10 * time.Minute)
	applied(g, guardAction{Do: "pause", Minutes: 30})
	if s := g.state(); s.PausedUntil != end {
		t.Fatal("a pause that runs is longer now")
	}
	if got, want := noted(), []string{"accounts_paused   1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	clock.forward(20 * time.Minute)
	applied(g, guardAction{Do: "pause", Minutes: 5})
	if s := g.state(); s.PausedUntil != clock.at.Add(5*time.Minute).Unix() {
		t.Fatalf("a pause of 5 minutes: %+v", s)
	}
}

// After the operator ended a pause the receiver can still ask for one. Nothing
// starts, and the receiver hears why.
func TestActionPauseAfterTheOperatorEndedOne(t *testing.T) {
	g, _, _, noted := actingGuard(t)
	if err := g.endPause(context.Background()); err != nil {
		t.Fatal(err)
	}
	applied(g, guardAction{Do: "pause", Minutes: 30})
	if g.paused() {
		t.Fatal("a pause started")
	}
	if got, want := noted(), []string{"action_refused held  1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestActionsThatFail(t *testing.T) {
	g, nk, _, noted := actingGuard(t, opUser)
	nk.banErr = errors.New("database down")
	nk.failWrite[accountGuardCollection] = true
	applied(g, block(opUser), guardAction{Do: "pause", Minutes: 30})
	if got, want := noted(), []string{"action_refused failed  2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	// It is not done, so the next try can do it.
	nk.banErr = nil
	applied(g, block(opUser))
	if len(nk.bans) != 1 {
		t.Fatal("a second try does nothing")
	}
	g.recent = func(context.Context, time.Time) ([]recentAccount, error) { return nil, errors.New("database down") }
	noted()
	applied(g, block(opOther))
	if got, want := noted(), []string{"action_refused failed  1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestBadAnswers(t *testing.T) {
	good := `{"do":"block","who":"Zk3v9QxT1mLb7RsA","why":"word"}`
	for name, body := range map[string]string{
		"empty":             "",
		"null":              "null",
		"HTML":              "<html>502</html>",
		"a cut JSON":        `{"actions":[` + good,
		"no actions":        `{"actions":[]}`,
		"an unknown do":     `{"actions":[{"do":"delete","who":"Zk3v9QxT1mLb7RsA"}]}`,
		"no who":            `{"actions":[{"do":"block"}]}`,
		"a short who":       `{"actions":[{"do":"block","who":"abc"}]}`,
		"a user id":         `{"actions":[{"do":"block","who":"` + opUser + `"}]}`,
		"a pause of 0":      `{"actions":[{"do":"pause"}]}`,
		"a pause before":    `{"actions":[{"do":"pause","minutes":-5}]}`,
		"201 actions":       `{"actions":[` + strings.TrimSuffix(strings.Repeat(good+",", 201), ",") + `]}`,
		"an array":          `[` + good + `]`,
		"the wrong type":    `{"actions":"block"}`,
		"two JSON values":   `{"actions":[` + good + `]}{"actions":[` + good + `]}`,
		"a number as minut": `{"actions":[{"do":"pause","minutes":"30"}]}`,
	} {
		if got := readActions([]byte(body)); len(got) != 0 {
			t.Errorf("%s gives %+v", name, got)
		}
	}
	// One action that is not right does not take the others with it.
	got := readActions([]byte(`{"v":2,"actions":[{"do":"sing"},` + good + `,{"do":"pause","minutes":30},{"do":"block","who":"Zk3v9QxT1mLb7RsB","why":"Text of a caller"}]}`))
	want := []guardAction{{Do: "block", Who: "Zk3v9QxT1mLb7RsA", Why: "word"}, {Do: "pause", Minutes: 30}, {Do: "block", Who: "Zk3v9QxT1mLb7RsB"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// ---------------------------------------------------------------------------
// Over the wire
// ---------------------------------------------------------------------------

// actingSender sends to a receiver that answers with a body.
func actingSender(t *testing.T, recent ...string) (*eventsReceiver, *serviceEvents, *accountGuard, *operatorNk) {
	t.Helper()
	g, nk, _, _ := actingGuard(t, recent...)
	r := newEventsReceiver(t)
	s := newServiceEvents(quickEvents(r.URL), nk, testLogger())
	serviceEventSender = s
	return r, s, g, nk
}

func startSender(t *testing.T, s *serviceEvents) {
	t.Helper()
	go s.run(context.Background())
	t.Cleanup(func() { s.stop(context.Background()) })
}

func TestTheSenderCarriesOutTheAnswer(t *testing.T) {
	r, s, g, nk := actingSender(t, opUser)
	r.reply(`{"actions":[{"do":"block","who":"` + s.who(opUser) + `","why":"word"},{"do":"pause","minutes":30}]}`)
	startSender(t, s)
	eventually(t, "the actions are reported", func() bool { return len(r.events("account_blocked")) == 1 && len(r.events("accounts_paused")) == 1 })
	if e := r.events("account_blocked")[0]; e.Who != s.who(opUser) {
		t.Fatalf("the event is %+v", e)
	}
	s.stop(context.Background())
	if len(nk.bans) != 1 || !g.paused() {
		t.Fatalf("bans %v, paused %v", nk.bans, g.paused())
	}
}

func TestBadAnswersStopNoBatch(t *testing.T) {
	for name, body := range map[string]string{
		"HTML":  "<html>",
		"65 KB": `{"actions":[{"do":"pause","minutes":30}],"x":"` + strings.Repeat("a", 65<<10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r, s, g, _ := actingSender(t)
			r.reply(body)
			startSender(t, s)
			eventually(t, "the first batch arrives", func() bool { return len(r.batches()) == 1 })
			s.note("trap_call", "AddFriends", "")
			eventually(t, "the next batch arrives", func() bool { return len(r.events("trap_call")) == 1 })
			s.stop(context.Background())
			if g.paused() {
				t.Fatal("the answer started a pause")
			}
		})
	}
}

func TestAPanicInAnActionStopsNothing(t *testing.T) {
	r, s, g, _ := actingSender(t)
	g.recent = func(context.Context, time.Time) ([]recentAccount, error) { panic("a bug") }
	r.reply(`{"actions":[{"do":"block","who":"Zk3v9QxT1mLb7RsA"}]}`)
	startSender(t, s)
	eventually(t, "the first batch arrives", func() bool { return len(r.batches()) == 1 })
	s.note("trap_call", "AddFriends", "")
	eventually(t, "the next batch arrives", func() bool { return len(r.events("trap_call")) == 1 })
	if n := len(r.events("start")); n != 1 {
		t.Fatalf("the first batch arrived %d times", n)
	}
	if last := r.batches()[len(r.batches())-1]; last.Dropped != 0 {
		t.Fatalf("a batch that arrived counts as lost: %d", last.Dropped)
	}
}

func TestNoActionAfterTheStop(t *testing.T) {
	r, s, g, _ := actingSender(t)
	r.reply(`{"actions":[{"do":"pause","minutes":30}]}`)
	s.halt()
	go s.run(context.Background())
	s.stop(context.Background())
	if len(r.batches()) != 1 {
		t.Fatalf("%d batches, want the last one", len(r.batches()))
	}
	if g.paused() {
		t.Fatal("an action ran after the stop")
	}
}

func TestTheBatchNamesTheSwitches(t *testing.T) {
	r, s, g, _ := actingSender(t)
	if err := g.change(context.Background(), func(s *accountGuardState) error { s.Pause = false; return nil }); err != nil {
		t.Fatal(err)
	}
	startSender(t, s)
	eventually(t, "a batch arrives", func() bool { return len(r.batches()) > 0 })
	var body struct {
		Guard json.RawMessage `json:"guard"`
	}
	if err := json.Unmarshal([]byte(r.batches()[0].raw), &body); err != nil || string(body.Guard) != `{"block":true,"pause":false}` {
		t.Fatalf("guard = %s, %v", body.Guard, err)
	}
}

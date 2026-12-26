package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The tests of the sender of service events (service_events.go). They do not
// run in parallel: some of them set serviceEventSender.

const testEventsKey = "test-events-key"

type sentEvent struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Who    string `json:"who"`
	New    bool   `json:"new"`
	N      int64  `json:"n"`
	At     int64  `json:"at"`
}

type sentBatch struct {
	V       int         `json:"v"`
	Service string      `json:"service"`
	Boot    string      `json:"boot"`
	Version string      `json:"version"`
	Dropped int64       `json:"dropped"`
	Events  []sentEvent `json:"events"`
	raw     string
}

// eventsReceiver is the other side. It answers status and keeps the batches
// that it accepts.
type eventsReceiver struct {
	*httptest.Server
	mu       sync.Mutex
	status   int
	body     string // of an answer with status 200
	accepted []sentBatch
	largest  int
	requests int
}

func newEventsReceiver(t *testing.T) *eventsReceiver {
	r := &eventsReceiver{status: http.StatusNoContent}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var b sentBatch
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Errorf("the body is not JSON: %v", err)
		}
		b.raw = string(raw)
		if got := req.Header.Get("Authorization"); got != "Bearer "+testEventsKey {
			t.Errorf("Authorization = %q", got)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.requests++
		r.largest = max(r.largest, len(b.Events))
		if r.status == http.StatusNoContent || r.status == http.StatusOK {
			r.accepted = append(r.accepted, b)
		}
		w.WriteHeader(r.status)
		if r.status == http.StatusOK {
			_, _ = io.WriteString(w, r.body)
		}
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *eventsReceiver) answer(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

// reply answers status 200 with a body from now on.
func (r *eventsReceiver) reply(body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status, r.body = http.StatusOK, body
}

func (r *eventsReceiver) batches() []sentBatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sentBatch(nil), r.accepted...)
}

// events gives the accepted events of one kind.
func (r *eventsReceiver) events(kind string) []sentEvent {
	var out []sentEvent
	for _, b := range r.batches() {
		for _, e := range b.Events {
			if e.Kind == kind {
				out = append(out, e)
			}
		}
	}
	return out
}

// eventually waits for a state that the sender reaches by itself.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("this did not happen in 3 seconds: %s", what)
}

func quickEvents(url string) serviceEventsConfig {
	return serviceEventsConfig{
		url: url, key: testEventsKey, version: "f5e765a0",
		group: 5 * time.Millisecond, gap: 5 * time.Millisecond,
		aliveEvery: time.Hour, timeout: 300 * time.Millisecond, lookup: 50 * time.Millisecond,
	}
}

func usersMade(ages map[string]time.Duration) *fakeGuestNk {
	nk := newFakeGuestNk()
	for id, age := range ages {
		nk.users[id] = &api.User{Id: id, CreateTime: timestamppb.New(time.Now().Add(-age))}
	}
	return nk
}

func runServiceEvents(t *testing.T, cfg serviceEventsConfig, users userReader, logger runtime.Logger) *serviceEvents {
	s := newServiceEvents(cfg, users, logger)
	go s.run(context.Background())
	t.Cleanup(func() { s.stop(context.Background()) })
	return s
}

func TestServiceEventsAreGroupedAndSent(t *testing.T) {
	r := newEventsReceiver(t)
	s := newServiceEvents(quickEvents(r.URL), usersMade(map[string]time.Duration{"user_1": time.Hour}), testLogger())
	for i := 0; i < 3; i++ {
		s.note("trap_call", "AddFriends", "user_1")
	}
	go s.run(context.Background())
	t.Cleanup(func() { s.stop(context.Background()) })

	eventually(t, "the event arrives", func() bool { return len(r.events("trap_call")) > 0 })
	b := r.batches()[0]
	if b.V != 1 || b.Service != "nakama" || b.Version != "f5e765a0" || b.Dropped != 0 {
		t.Errorf("batch = %+v", b)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(b.Boot) {
		t.Errorf("boot = %q", b.Boot)
	}
	got := r.events("trap_call")
	if len(got) != 1 {
		t.Fatalf("%d events, want one: %+v", len(got), got)
	}
	e := got[0]
	if e.Detail != "AddFriends" || e.N != 3 || !e.New || !regexp.MustCompile(`^[A-Za-z0-9_-]{16}$`).MatchString(e.Who) {
		t.Errorf("event = %+v", e)
	}
	if d := time.Now().Unix() - e.At; d < 0 || d > 5 {
		t.Errorf("at is %d seconds ago", d)
	}
	if strings.Contains(b.raw, "user_1") {
		t.Errorf("the body has the user id: %s", b.raw)
	}
}

func TestServiceEventsWhoIsStableAndKeyed(t *testing.T) {
	who := func(key, userID string) string {
		cfg := quickEvents("http://events.test")
		cfg.key = key
		return newServiceEvents(cfg, newFakeGuestNk(), testLogger()).who(userID)
	}
	if who("k1", "user_1") != who("k1", "user_1") {
		t.Error("the same user gives two values")
	}
	if who("k1", "user_1") == who("k2", "user_1") {
		t.Error("the value does not depend on the key")
	}
	if who("k1", "user_1") == who("k1", "user_2") {
		t.Error("two users give the same value")
	}
	if got := who("k1", ""); got != "" {
		t.Errorf("no user gives %q", got)
	}
}

type failingUsers struct{}

func (failingUsers) UsersGetId(context.Context, []string, []string) ([]*api.User, error) {
	return nil, errors.New("no database")
}

// slowUsers is a database that gives no answer.
type slowUsers struct{}

func (slowUsers) UsersGetId(ctx context.Context, _, _ []string) ([]*api.User, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestServiceEventsASlowDatabaseStopsNoEvent(t *testing.T) {
	r := newEventsReceiver(t)
	cfg := quickEvents(r.URL)
	cfg.aliveEvery = 20 * time.Millisecond
	s := runServiceEvents(t, cfg, slowUsers{}, testLogger())
	s.note("trap_call", "AddFriends", "user_1")
	eventually(t, "the event arrives", func() bool { return len(r.events("trap_call")) == 1 })
	if e := r.events("trap_call")[0]; e.New || e.Who == "" {
		t.Errorf("event = %+v", e)
	}
	eventually(t, "the sign of life arrives", func() bool { return len(r.events("alive")) > 0 })
}

func TestServiceEventsAnOldOrUnknownAccountIsNotNew(t *testing.T) {
	for name, users := range map[string]userReader{
		"made 25 hours ago": usersMade(map[string]time.Duration{"user_1": 25 * time.Hour}),
		"not found":         newFakeGuestNk(),
		"an error":          failingUsers{},
	} {
		t.Run(name, func(t *testing.T) {
			r := newEventsReceiver(t)
			s := runServiceEvents(t, quickEvents(r.URL), users, testLogger())
			s.note("trap_call", "AddFriends", "user_1")
			eventually(t, "the event arrives", func() bool { return len(r.events("trap_call")) > 0 })
			if e := r.events("trap_call")[0]; e.New || e.Who == "" {
				t.Errorf("event = %+v", e)
			}
		})
	}
}

func TestServiceEventsStartAliveAndStopping(t *testing.T) {
	r := newEventsReceiver(t)
	cfg := quickEvents(r.URL)
	cfg.aliveEvery = 30 * time.Millisecond
	s := newServiceEvents(cfg, newFakeGuestNk(), testLogger())
	go s.run(context.Background())
	eventually(t, "two signs of life", func() bool { return len(r.events("alive")) >= 2 })
	first := r.batches()[0]
	if first.Events[0].Kind != "start" {
		t.Errorf("the first batch is %+v", first)
	}

	// What waits goes out with the last batch.
	r.answer(http.StatusServiceUnavailable)
	s.note("trap_call", "AddFriends", "")
	time.Sleep(20 * time.Millisecond)
	r.answer(http.StatusNoContent)
	s.stop(context.Background())
	if len(r.events("trap_call")) != 1 || len(r.events("stopping")) != 1 {
		t.Errorf("trap_call %v, stopping %v", r.events("trap_call"), r.events("stopping"))
	}
	if len(r.events("start")) != 1 {
		t.Errorf("start %v", r.events("start"))
	}
	for _, b := range r.batches() {
		if b.Boot != first.Boot {
			t.Errorf("boot %q and %q in one process", first.Boot, b.Boot)
		}
	}
	// A second stop and a late note do nothing.
	s.stop(context.Background())
	s.note("trap_call", "AddFriends", "")
}

func TestServiceEventsNoReceiverSendsNothing(t *testing.T) {
	t.Cleanup(func() { serviceEventSender = nil })
	for _, set := range [][2]string{{"", ""}, {"http://events.test", ""}, {"", testEventsKey}, {"not an address", testEventsKey}} {
		t.Setenv(serviceEventsURLEnv, set[0])
		t.Setenv(serviceEventsKeyEnv, set[1])
		// The nil initializer shows that nothing is registered.
		if err := startServiceEvents(context.Background(), testLogger(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if serviceEventSender != nil {
			t.Fatalf("a sender with URL %q and key %q", set[0], set[1])
		}
		noteEvent("trap_call", "AddFriends", "user_1")
	}
}

func TestServiceEventsAFullQueueDropsAndCounts(t *testing.T) {
	r := newEventsReceiver(t)
	r.answer(http.StatusInternalServerError)
	s := runServiceEvents(t, quickEvents(r.URL), newFakeGuestNk(), testLogger())
	for i := 0; i < 10_000; i++ {
		s.note("new_account", "device", fmt.Sprintf("user_%d", i))
	}
	r.answer(http.StatusNoContent)

	total := func() (n int64) {
		for _, b := range r.batches() {
			n += b.Dropped
		}
		for _, e := range r.events("new_account") {
			n += e.N
		}
		return n
	}
	eventually(t, "all are sent or counted", func() bool { return total() == 10_000 })
	if r.largest > 200 {
		t.Errorf("a batch of %d events", r.largest)
	}
	before := len(r.batches())
	s.note("trap_call", "AddFriends", "")
	eventually(t, "one more batch", func() bool { return len(r.batches()) > before })
	if last := r.batches()[before]; last.Dropped != 0 {
		t.Errorf("the lost events are counted two times: %d", last.Dropped)
	}
}

func TestServiceEventsTheReceiverHangs(t *testing.T) {
	free := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		<-free
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(free) })
	cfg := quickEvents(server.URL)
	s := newServiceEvents(cfg, newFakeGuestNk(), testLogger())
	go s.run(context.Background())
	time.Sleep(30 * time.Millisecond) // the first send hangs now

	begin := time.Now()
	for i := 0; i < 1000; i++ {
		s.note("trap_call", "AddFriends", fmt.Sprintf("user_%d", i))
	}
	if took := time.Since(begin); took > 50*time.Millisecond {
		t.Errorf("1000 notes took %s", took)
	}
	begin = time.Now()
	s.stop(context.Background())
	if took := time.Since(begin); took > cfg.timeout+200*time.Millisecond {
		t.Errorf("stop took %s", took)
	}
}

type panickingUsers struct{}

func (panickingUsers) UsersGetId(context.Context, []string, []string) ([]*api.User, error) {
	panic("a bug")
}

func TestServiceEventsAPanicStaysInTheSender(t *testing.T) {
	r := newEventsReceiver(t)
	s := runServiceEvents(t, quickEvents(r.URL), panickingUsers{}, testLogger())
	s.note("trap_call", "AddFriends", "user_1")
	time.Sleep(20 * time.Millisecond)
	s.note("trap_call", "ListFriends", "")
	eventually(t, "a later event arrives", func() bool {
		for _, e := range r.events("trap_call") {
			if e.Detail == "ListFriends" {
				return true
			}
		}
		return false
	})
}

func TestServiceEventsARedirectIsNotFollowed(t *testing.T) {
	second := newEventsReceiver(t)
	asked := make(chan struct{}, 100)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked <- struct{}{}
		http.Redirect(w, req, second.URL, http.StatusFound)
	}))
	t.Cleanup(first.Close)
	runServiceEvents(t, quickEvents(first.URL), newFakeGuestNk(), testLogger())
	<-asked
	<-asked // the redirect was a failed send, so it tries again
	second.mu.Lock()
	defer second.mu.Unlock()
	if second.requests != 0 {
		t.Errorf("the second server got %d requests", second.requests)
	}
}

// eventsLog is a signInLog that two goroutines can use.
type eventsLog struct {
	noopLogger
	mu    *sync.Mutex
	lines *[]string
}

func newEventsLog() eventsLog { return eventsLog{mu: &sync.Mutex{}, lines: &[]string{}} }
func (l eventsLog) add(level, format string, v []interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.lines = append(*l.lines, level+" "+fmt.Sprintf(format, v...))
}
func (l eventsLog) Info(format string, v ...interface{})  { l.add("info", format, v) }
func (l eventsLog) Warn(format string, v ...interface{})  { l.add("warn", format, v) }
func (l eventsLog) Error(format string, v ...interface{}) { l.add("error", format, v) }
func (l eventsLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), *l.lines...)
}

func TestServiceEventsTheLogHasOneLine(t *testing.T) {
	r := newEventsReceiver(t)
	r.answer(http.StatusInternalServerError)
	log := newEventsLog()
	cfg := quickEvents(r.URL)
	cfg.gap = time.Millisecond
	runServiceEvents(t, cfg, newFakeGuestNk(), log)
	eventually(t, "5 failed sends", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.requests >= 5
	})
	lines := log.all()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "warn ") {
		t.Fatalf("the log has %q, want one warning", lines)
	}
	host := strings.TrimPrefix(r.URL, "http://")
	if strings.Contains(lines[0], testEventsKey) || strings.Contains(lines[0], host) {
		t.Errorf("the line shows the key or the address: %s", lines[0])
	}
	r.answer(http.StatusNoContent)
	eventually(t, "the line that it works again", func() bool { return len(log.all()) == 2 })
	if last := log.all()[1]; !strings.HasPrefix(last, "info ") {
		t.Errorf("the second line is %q", last)
	}
}

// A body that the receiver will never accept must not block the later ones.
func TestServiceEventsARefusedBodyIsDropped(t *testing.T) {
	r := newEventsReceiver(t)
	r.answer(http.StatusBadRequest)
	s := runServiceEvents(t, quickEvents(r.URL), newFakeGuestNk(), testLogger())
	eventually(t, "the refused batch", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.requests > 0
	})
	r.answer(http.StatusNoContent)
	s.note("trap_call", "AddFriends", "")
	eventually(t, "the next batch", func() bool { return len(r.events("trap_call")) == 1 })
	if len(r.events("start")) != 0 || r.batches()[0].Dropped == 0 {
		t.Errorf("batches = %+v", r.batches())
	}
}

func TestServiceEventsVersion(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "f5e765a0": "f5e765a0", "main": "", "F5E765A0": "",
		strings.Repeat("a", 40): strings.Repeat("a", 40), strings.Repeat("a", 41): "",
	} {
		if got := serviceVersion(in); got != want {
			t.Errorf("serviceVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// InitModule needs a full Nakama initializer, so this test reads the source.
func TestServiceEventsAreWired(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(mainSrc), "startServiceEvents(ctx, logger, nk, initializer)")
	first := strings.Index(string(mainSrc), "registerSignInHooks(initializer)")
	if start < 0 || first < 0 || start > first {
		t.Error("main.go does not start the service events before the first hook")
	}
	// Nakama runs the shutdown function only with a value above 0.
	for _, file := range []string{"../nakama.yml", "../local.yml"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`(?m)^shutdown_grace_sec: 5$`).Match(raw) {
			t.Errorf("%s has no shutdown_grace_sec: 5", file)
		}
	}
}

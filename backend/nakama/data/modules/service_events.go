package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// Service events (specs/04-BACKEND.md section 11.1).
//
// An install can send small events about itself to a receiver of its own:
// that it started, that it runs, and that it refused a call. It sends nothing
// until both variables below are set.
//
// An event has a kind and a detail, both words from this code, a count and a
// time. It has no name, email, address or message. An account is a keyed hash
// of its id, so the receiver can count accounts and cannot look one up.
//
// The receiver can answer a batch with actions for the account guard
// (account_guard.go). The guard decides what it does with them.
//
// The sender works in the background. A call from a player never waits for
// it, and an event that cannot be sent is counted and dropped at some point.

const (
	// serviceEventsURLEnv names the variable with the full address that gets
	// the events.
	serviceEventsURLEnv = "MELLO_EVENTS_URL"
	// serviceEventsKeyEnv names the variable with the key of the receiver.
	// The hash of an account uses it too.
	serviceEventsKeyEnv = "MELLO_EVENTS_KEY"

	// serviceEventsMax is the most events in the queue and in one batch.
	serviceEventsMax = 200
	// serviceEventsReserved is the part of the queue that only the events of
	// the sender itself can take: start, alive and stopping.
	serviceEventsReserved = 5
	// serviceEventsMaxCount is the highest count of one event.
	serviceEventsMaxCount = 1_000_000
	// serviceEventsAnswer is the most bytes of an answer that are read.
	serviceEventsAnswer = 64 << 10
	// newAccountAge is how long an account counts as new.
	newAccountAge = 24 * time.Hour
)

// serviceEventSender is the sender of this install. Nil: it sends nothing.
// InitModule sets it before the first hook, and it does not change after.
var serviceEventSender *serviceEvents

// noteEvent notes one event for the receiver. It never waits. The kind and
// the detail must be words from this code and never text of a caller. The user
// id is empty for a call with no account.
func noteEvent(kind, detail, userID string) {
	// The call log needs no receiver.
	if kind == "trap_call" || kind == "refused_server_call" {
		accountCalls.watch(userID)
	}
	if s := serviceEventSender; s != nil {
		s.note(kind, detail, userID)
	}
}

// userReader is the part of runtime.NakamaModule that the sender needs.
type userReader interface {
	UsersGetId(ctx context.Context, userIDs []string, facebookIDs []string) ([]*api.User, error)
}

type serviceEventsConfig struct {
	url, key, version string
	// group is the wait after the first event, so that events of one moment
	// go out together. gap is the shortest time between two sends.
	group, gap time.Duration
	// aliveEvery is the time between two signs of life.
	aliveEvery time.Duration
	// timeout is the longest time of one send. lookup is the part of it that
	// the look at the accounts can take.
	timeout, lookup time.Duration
}

type eventKey struct{ kind, detail, userID string }

// pendingEvent is one line of the queue. Events with the same key share it.
type pendingEvent struct {
	eventKey
	n        int64
	at       int64
	isNew    bool
	resolved bool // isNew is known
}

type serviceEvents struct {
	cfg    serviceEventsConfig
	users  userReader
	logger runtime.Logger
	boot   string
	client *http.Client

	live context.Context // ends when stop is called
	halt context.CancelFunc
	wake chan struct{} // there is something in the queue
	done chan struct{} // run has returned

	failing bool // the last send failed. Only run uses it

	mu      sync.Mutex
	queue   []*pendingEvent
	index   map[eventKey]*pendingEvent
	dropped int64 // events lost since the last batch that arrived
}

func newServiceEvents(cfg serviceEventsConfig, users userReader, logger runtime.Logger) *serviceEvents {
	boot := make([]byte, 8)
	_, _ = rand.Read(boot) // never fails, see crypto/rand
	live, halt := context.WithCancel(context.Background())
	return &serviceEvents{
		cfg: cfg, users: users, logger: logger,
		boot: hex.EncodeToString(boot),
		client: &http.Client{
			// The key goes to the configured address only.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		live: live, halt: halt,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		index: make(map[eventKey]*pendingEvent),
	}
}

// ---- the queue ----

func (s *serviceEvents) note(kind, detail, userID string) {
	s.add(eventKey{kind, detail, userID}, serviceEventsMax-serviceEventsReserved)
}

func (s *serviceEvents) add(key eventKey, room int) {
	s.mu.Lock()
	s.merge(&pendingEvent{eventKey: key, n: 1, at: time.Now().Unix()}, room)
	s.mu.Unlock()
	s.signal()
}

// merge puts one event into the queue or counts it as lost. The caller holds
// the lock.
func (s *serviceEvents) merge(e *pendingEvent, room int) {
	if have := s.index[e.eventKey]; have != nil {
		take := min(e.n, serviceEventsMaxCount-have.n)
		have.n += take
		s.dropped += e.n - take
		return
	}
	if len(s.queue) >= room {
		s.dropped += e.n
		return
	}
	s.queue = append(s.queue, e)
	s.index[e.eventKey] = e
}

// take empties the queue for one send.
func (s *serviceEvents) take() ([]*pendingEvent, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := s.queue
	s.queue, s.index = nil, make(map[eventKey]*pendingEvent)
	return batch, s.dropped
}

// putBack returns the batch of a failed send. It is older than what came in
// after it, so it keeps its place.
func (s *serviceEvents) putBack(batch []*pendingEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	later := s.queue
	s.queue, s.index = nil, make(map[eventKey]*pendingEvent)
	for _, e := range append(batch, later...) {
		s.merge(e, serviceEventsMax)
	}
}

func (s *serviceEvents) lose(batch []*pendingEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range batch {
		s.dropped += e.n
	}
}

func (s *serviceEvents) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// ---- the loop ----

// run sends until stop is called or ctx ends.
func (s *serviceEvents) run(ctx context.Context) {
	defer close(s.done)
	s.add(eventKey{kind: "start"}, serviceEventsMax)

	alive := time.NewTicker(s.cfg.aliveEvery)
	defer alive.Stop()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	timer.Stop()

	var next time.Time // no send before this
	waiting := false
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.live.Done():
			s.add(eventKey{kind: "stopping"}, serviceEventsMax)
			s.send(context.Background())
			return
		case <-alive.C:
			s.add(eventKey{kind: "alive"}, serviceEventsMax)
		case <-s.wake:
			if !waiting {
				waiting = true
				timer.Reset(max(s.cfg.group, time.Until(next)))
			}
		case <-timer.C:
			waiting = false
			if s.send(s.live) {
				failures = 0
				next = time.Now().Add(s.cfg.gap)
			} else {
				next = time.Now().Add(s.cfg.gap * retryAfter[min(failures, len(retryAfter)-1)])
				failures++
				s.signal()
			}
		}
	}
}

// retryAfter is the wait after a failed send, as a multiple of the gap.
var retryAfter = []time.Duration{1, 2, 4, 8, 12}

// stop sends what waits, says that this process ends, and returns. It takes
// no longer than one send.
func (s *serviceEvents) stop(ctx context.Context) {
	s.halt()
	select {
	case <-s.done:
	case <-ctx.Done():
	case <-time.After(s.cfg.timeout + s.cfg.timeout/10):
	}
}

// ---- one send ----

type eventLine struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
	Who    string `json:"who,omitempty"`
	New    bool   `json:"new,omitempty"`
	N      int64  `json:"n"`
	At     int64  `json:"at"`
}

// eventGuard tells the receiver which actions this install carries out.
type eventGuard struct {
	Block bool `json:"block"`
	Pause bool `json:"pause"`
}

type eventBatch struct {
	V       int         `json:"v"`
	Service string      `json:"service"`
	Guard   eventGuard  `json:"guard"`
	Boot    string      `json:"boot"`
	Version string      `json:"version"`
	Dropped int64       `json:"dropped"`
	Events  []eventLine `json:"events"`
}

// send sends the queue as one batch. False: it failed.
func (s *serviceEvents) send(ctx context.Context) (ok bool) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.timeout)
	defer cancel()
	batch, dropped := s.take()
	if len(batch) == 0 {
		return true
	}
	// A bug here must not stop Nakama. The batch that caused it is lost.
	defer func() {
		if r := recover(); r != nil {
			s.lose(batch)
			s.failed("a bug in the sender")
			ok = false
		}
	}()

	s.resolve(ctx, batch)
	switches := guard.state()
	out := eventBatch{V: 1, Service: "nakama", Guard: eventGuard{Block: switches.Block, Pause: switches.Pause}, Boot: s.boot, Version: s.cfg.version, Dropped: dropped}
	for _, e := range batch {
		out.Events = append(out.Events, eventLine{Kind: e.kind, Detail: e.detail, Who: s.who(e.userID), New: e.isNew, N: e.n, At: e.at})
	}
	body, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	status, answer, err := s.post(ctx, body)
	switch {
	case err != nil:
		s.putBack(batch)
		s.failed("no answer")
		return false
	case status == http.StatusBadRequest:
		// The receiver will never take this body.
		s.lose(batch)
		s.failed("status 400")
		return false
	case status < 200 || status > 299:
		s.putBack(batch)
		s.failed(fmt.Sprintf("status %d", status))
		return false
	}
	s.mu.Lock()
	s.dropped -= dropped
	s.mu.Unlock()
	if s.failing {
		s.failing = false
		s.logger.Info("service events: the receiver answers again")
	}
	// The batch has arrived, whatever the actions do. After stop there is no
	// time for one.
	if s.live.Err() == nil {
		guard.apply(s.live, readActions(answer), s.who)
	}
	return true
}

// failed writes one line for a series of failed sends. The line has neither
// the address nor the key.
func (s *serviceEvents) failed(why string) {
	if !s.failing {
		s.failing = true
		s.logger.Warn("service events: a send failed: %s. The sender tries again", why)
	}
}

// post sends one body and gives the status and the answer. An answer that is
// too long or not complete comes cut: it is no valid JSON then.
func (s *serviceEvents) post(ctx context.Context, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, serviceEventsAnswer))
	return resp.StatusCode, answer, nil
}

// who is the name of an account in the events: a keyed hash of its id.
func (s *serviceEvents) who(userID string) string {
	if userID == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(s.cfg.key))
	mac.Write([]byte(userID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:16]
}

// resolve finds out which accounts of the batch are new. An account that it
// cannot read is not new. A slow database must not hold the events back.
func (s *serviceEvents) resolve(ctx context.Context, batch []*pendingEvent) {
	defer func() { _ = recover() }()
	ctx, cancel := context.WithTimeout(ctx, s.cfg.lookup)
	defer cancel()
	var ids []string
	for _, e := range batch {
		if e.userID != "" && !e.resolved {
			ids = append(ids, e.userID)
		}
	}
	if len(ids) == 0 {
		return
	}
	users, err := s.users.UsersGetId(ctx, ids, nil)
	if err != nil {
		return
	}
	isNew := make(map[string]bool)
	for _, u := range users {
		isNew[u.GetId()] = u.GetCreateTime().IsValid() && time.Since(u.GetCreateTime().AsTime()) < newAccountAge
	}
	for _, e := range batch {
		e.isNew = e.isNew || isNew[e.userID]
		e.resolved = true
	}
}

// ---- the start ----

var gitCommit = regexp.MustCompile(`^[0-9a-f]{1,40}$`)

// serviceVersion is the commit of a deploy, or empty.
func serviceVersion(commit string) string {
	if gitCommit.MatchString(commit) {
		return commit
	}
	return ""
}

// startServiceEvents starts the sender when the install has a receiver. It
// must run before the first hook is registered.
func startServiceEvents(ctx context.Context, logger runtime.Logger, nk userReader, initializer runtime.Initializer) error {
	serviceEventSender = nil
	target, key := strings.TrimSpace(os.Getenv(serviceEventsURLEnv)), strings.TrimSpace(os.Getenv(serviceEventsKeyEnv))
	if target == "" && key == "" {
		return nil
	}
	u, err := url.Parse(target)
	if key == "" || err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		logger.Warn("service events: off. They need an address in %s and a key in %s", serviceEventsURLEnv, serviceEventsKeyEnv)
		return nil
	}
	s := newServiceEvents(serviceEventsConfig{
		url: target, key: key,
		// Render sets it on every deploy.
		version: serviceVersion(os.Getenv("RENDER_GIT_COMMIT")),
		group:   time.Second, gap: 5 * time.Second, aliveEvery: time.Minute, timeout: 3 * time.Second, lookup: time.Second,
	}, nk, logger)
	serviceEventSender = s
	go s.run(ctx)
	logger.Info("service events: on")
	return initializer.RegisterShutdown(func(ctx context.Context, _ runtime.Logger, _ *sql.DB, _ runtime.NakamaModule) {
		s.stop(ctx)
	})
}

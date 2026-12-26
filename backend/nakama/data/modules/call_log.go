package main

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/rtapi"
	"github.com/heroiclabs/nakama-common/runtime"
)

// The call log (specs/04-BACKEND.md section 11.2).
//
// It writes which calls an account makes, for a new account and for an
// account that made a call that no app of ours makes. So one search for the
// id in the log of the install answers what the account reached. All other
// accounts have no line.
//
// A line has the id of the account, the names of the calls and how many. It
// has no payload, no crew and no name. It stays in the log of the install.

const (
	// callLogTime is how long an account is watched.
	callLogTime = 24 * time.Hour
	// callLogAccounts is the most accounts that are watched at a time.
	callLogAccounts = 5000
	// callLogLines is the most lines in one minute.
	callLogLines = 200
)

// accountCalls is the call log of this install. InitModule sets it before the
// first hook.
var accountCalls *callLog

type watchedAccount struct {
	until       time.Time
	ok, refused map[string]int
}

func (a *watchedAccount) calls() int {
	n := 0
	for _, side := range []map[string]int{a.ok, a.refused} {
		for _, c := range side {
			n += c
		}
	}
	return n
}

type callLog struct {
	logger runtime.Logger
	now    func() time.Time

	mu       sync.RWMutex
	accounts map[string]*watchedAccount
}

func newCallLog(logger runtime.Logger, now func() time.Time) *callLog {
	return &callLog{logger: logger, now: now, accounts: make(map[string]*watchedAccount)}
}

// watch writes the calls of an account to the log for one day from now.
func (l *callLog) watch(userID string) {
	if l == nil {
		return
	}
	l.watchUntil(userID, l.now().Add(callLogTime))
}

func (l *callLog) watchUntil(userID string, until time.Time) {
	if userID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.accounts[userID]; a != nil {
		if until.After(a.until) {
			a.until = until
		}
		return
	}
	if len(l.accounts) < callLogAccounts {
		l.accounts[userID] = &watchedAccount{until: until, ok: make(map[string]int), refused: make(map[string]int)}
	}
}

// note counts one call. For an account that is not watched it costs one read
// of a map.
func (l *callLog) note(userID, call string, ok bool) {
	if l == nil || userID == "" {
		return
	}
	l.mu.RLock()
	_, watched := l.accounts[userID]
	l.mu.RUnlock()
	if !watched {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.accounts[userID]
	if a == nil || l.now().After(a.until) {
		return
	}
	if ok {
		a.ok[call]++
	} else {
		a.refused[call]++
	}
}

// flush writes one line for each account with calls, the most calls first,
// and forgets the accounts whose day has ended.
func (l *callLog) flush() {
	if l == nil {
		return
	}
	type entry struct {
		userID string
		*watchedAccount
		n int
	}
	var busy []entry
	l.mu.Lock()
	for userID, a := range l.accounts {
		if n := a.calls(); n > 0 {
			busy = append(busy, entry{userID, a, n})
			l.accounts[userID] = &watchedAccount{until: a.until, ok: make(map[string]int), refused: make(map[string]int)}
		}
		if l.now().After(a.until) {
			delete(l.accounts, userID)
		}
	}
	l.mu.Unlock()

	sort.Slice(busy, func(i, j int) bool {
		if busy[i].n != busy[j].n {
			return busy[i].n > busy[j].n
		}
		return busy[i].userID < busy[j].userID
	})
	for i, e := range busy {
		if i == callLogLines {
			l.logger.Warn("calls: %d more accounts made calls in this minute", len(busy)-i)
			return
		}
		l.logger.Info("calls: account=%s%s%s", e.userID, callList("ok", e.ok), callList("refused", e.refused))
	}
}

// callList gives " ok=crew_feed:3,ListGroups:1", or nothing for no calls.
func callList(side string, calls map[string]int) string {
	if len(calls) == 0 {
		return ""
	}
	list := make([]string, 0, len(calls))
	for name, n := range calls {
		list = append(list, fmt.Sprintf("%s:%d", name, n))
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i]) < strings.ToLower(list[j]) })
	return " " + side + "=" + strings.Join(list, ",")
}

// run writes the log once a minute until ctx ends.
func (l *callLog) run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.flush()
			return
		case <-ticker.C:
			l.flush()
		}
	}
}

// watchNewAccounts watches the accounts of the last day after a start, for
// what is left of their day.
func (l *callLog) watchNewAccounts(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `
		SELECT id, create_time
		FROM users
		WHERE create_time > now() - interval '24 hours'
		ORDER BY create_time DESC
		LIMIT $1`, callLogAccounts)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var userID string
		var made time.Time
		if err := rows.Scan(&userID, &made); err != nil {
			return err
		}
		l.watchUntil(userID, made.Add(callLogTime))
	}
	return rows.Err()
}

// ---- counting ----

type beforeHook[T any] = func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, T) (T, error)

// counted gives a hook that does the same as fn and counts the call.
func counted[T any](l *callLog, call string, fn beforeHook[T]) beforeHook[T] {
	return func(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in T) (T, error) {
		out, err := fn(ctx, logger, db, nk, in)
		l.note(builtinCaller(ctx), call, err == nil)
		return out, err
	}
}

// callCounter is an initializer whose RPCs and hooks count their calls.
type callCounter struct {
	runtime.Initializer
	log *callLog
}

// wrap gives an initializer that counts every RPC, the built-in calls that a
// client may make and every realtime message with a before hook. A sign-in and
// a refused call have a line of their own.
func (l *callLog) wrap(initializer runtime.Initializer) runtime.Initializer {
	if l == nil {
		return initializer
	}
	return callCounter{Initializer: initializer, log: l}
}

func (c callCounter) RegisterRpc(id string, fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, string) (string, error)) error {
	return c.Initializer.RegisterRpc(id, counted(c.log, id, fn))
}

func (c callCounter) RegisterBeforeRt(id string, fn beforeHook[*rtapi.Envelope]) error {
	return c.Initializer.RegisterBeforeRt(id, counted(c.log, "rt."+id, fn))
}

func (c callCounter) RegisterBeforeCreateGroup(fn beforeHook[*api.CreateGroupRequest]) error {
	return c.Initializer.RegisterBeforeCreateGroup(counted(c.log, "CreateGroup", fn))
}

func (c callCounter) RegisterBeforeJoinGroup(fn beforeHook[*api.JoinGroupRequest]) error {
	return c.Initializer.RegisterBeforeJoinGroup(counted(c.log, "JoinGroup", fn))
}

func (c callCounter) RegisterBeforeLeaveGroup(fn beforeHook[*api.LeaveGroupRequest]) error {
	return c.Initializer.RegisterBeforeLeaveGroup(counted(c.log, "LeaveGroup", fn))
}

func (c callCounter) RegisterBeforeListGroupUsers(fn beforeHook[*api.ListGroupUsersRequest]) error {
	return c.Initializer.RegisterBeforeListGroupUsers(counted(c.log, "ListGroupUsers", fn))
}

func (c callCounter) RegisterBeforeListUserGroups(fn beforeHook[*api.ListUserGroupsRequest]) error {
	return c.Initializer.RegisterBeforeListUserGroups(counted(c.log, "ListUserGroups", fn))
}

func (c callCounter) RegisterBeforeListGroups(fn beforeHook[*api.ListGroupsRequest]) error {
	return c.Initializer.RegisterBeforeListGroups(counted(c.log, "ListGroups", fn))
}

func (c callCounter) RegisterBeforeGetUsers(fn beforeHook[*api.GetUsersRequest]) error {
	return c.Initializer.RegisterBeforeGetUsers(counted(c.log, "GetUsers", fn))
}

func (c callCounter) RegisterBeforeListChannelMessages(fn beforeHook[*api.ListChannelMessagesRequest]) error {
	return c.Initializer.RegisterBeforeListChannelMessages(counted(c.log, "ListChannelMessages", fn))
}

func (c callCounter) RegisterBeforeKickGroupUsers(fn beforeHook[*api.KickGroupUsersRequest]) error {
	return c.Initializer.RegisterBeforeKickGroupUsers(counted(c.log, "KickGroupUsers", fn))
}

func (c callCounter) RegisterBeforeUpdateAccount(fn beforeHook[*api.UpdateAccountRequest]) error {
	return c.Initializer.RegisterBeforeUpdateAccount(counted(c.log, "UpdateAccount", fn))
}

func (c callCounter) RegisterBeforeDeleteAccount(fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule) error) error {
	return c.Initializer.RegisterBeforeDeleteAccount(func(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule) error {
		err := fn(ctx, logger, db, nk)
		c.log.note(builtinCaller(ctx), "DeleteAccount", err == nil)
		return err
	})
}

// The delete of a group has no before hook. It counts after it was done.
func (c callCounter) RegisterAfterDeleteGroup(fn func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.DeleteGroupRequest) error) error {
	return c.Initializer.RegisterAfterDeleteGroup(func(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.DeleteGroupRequest) error {
		c.log.note(builtinCaller(ctx), "DeleteGroup", true)
		return fn(ctx, logger, db, nk, in)
	})
}

func (c callCounter) RegisterBeforeReadStorageObjects(fn beforeHook[*api.ReadStorageObjectsRequest]) error {
	return c.Initializer.RegisterBeforeReadStorageObjects(counted(c.log, "ReadStorageObjects", fn))
}

func (c callCounter) RegisterBeforeWriteStorageObjects(fn beforeHook[*api.WriteStorageObjectsRequest]) error {
	return c.Initializer.RegisterBeforeWriteStorageObjects(counted(c.log, "WriteStorageObjects", fn))
}

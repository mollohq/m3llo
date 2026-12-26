package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The account guard (specs/04-BACKEND.md section 4.9): a pause of new accounts
// and two switches for the automatic actions. An install has both switches off
// until its operator turns them on.
//
// During a pause everybody with an account signs in as usual. Only a sign-in
// that would make an account is refused.

const (
	accountGuardCollection = "account_guard"
	accountGuardKey        = "state"

	// guardPauseTime is the length of a pause, and the most that an automatic
	// one can have.
	guardPauseTime = 30 * time.Minute
	// guardNoAutoPause is how long no automatic pause starts after the
	// operator ended one.
	guardNoAutoPause = 60 * time.Minute
)

var (
	// The apps show this text to the person as it is.
	errNewAccountsPaused = runtime.NewError("New accounts are closed for a short time. Try again later.", 14) // UNAVAILABLE

	errAutoPauseHeld = errors.New("the operator ended a pause a short time ago")
)

// accountGuardState is stored as it is. The times are Unix seconds, and 0 is
// none.
type accountGuardState struct {
	// Block and Pause allow the automatic actions: a ban of a new account,
	// and a pause of new accounts.
	Block            bool   `json:"block"`
	Pause            bool   `json:"pause"`
	PausedUntil      int64  `json:"paused_until"`
	PausedBy         string `json:"paused_by"` // banByAdmin or banBySystem
	NoAutoPauseUntil int64  `json:"no_auto_pause_until"`
}

// accountGuard keeps the state in memory: a sign-in never waits for a read.
type accountGuard struct {
	nk     runtime.NakamaModule
	logger runtime.Logger
	now    func() time.Time

	mu      sync.Mutex // held by a change, over the write to the storage
	current atomic.Pointer[accountGuardState]
}

// guard is the account guard of this install. InitModule sets it before the
// first hook, and it does not change after.
var guard *accountGuard

// startAccountGuard reads the stored state, so a pause goes on over a restart.
func startAccountGuard(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule) error {
	g := &accountGuard{nk: nk, logger: logger, now: time.Now}
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{{Collection: accountGuardCollection, Key: accountGuardKey, UserID: SystemUserID}})
	if err != nil {
		return err
	}
	s := accountGuardState{}
	if len(objects) > 0 {
		if err := json.Unmarshal([]byte(objects[0].GetValue()), &s); err != nil {
			logger.Error("account guard: the stored state is not valid, everything is off: %v", err)
			s = accountGuardState{}
		}
	}
	g.current.Store(&s)
	guard = g
	return nil
}

// state is the state now: a time that is over reads as 0.
func (g *accountGuard) state() accountGuardState {
	if g == nil {
		return accountGuardState{}
	}
	s := *g.current.Load()
	now := g.now().Unix()
	if s.PausedUntil <= now {
		s.PausedUntil, s.PausedBy = 0, ""
	}
	if s.NoAutoPauseUntil <= now {
		s.NoAutoPauseUntil = 0
	}
	return s
}

func (g *accountGuard) paused() bool { return g.state().PausedUntil != 0 }

// change stores a new state and then uses it. A state that is not stored is
// not used: a restart would forget it.
func (g *accountGuard) change(ctx context.Context, edit func(*accountGuardState) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.state()
	if err := edit(&s); err != nil {
		return err
	}
	value, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := g.nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: accountGuardCollection, Key: accountGuardKey, UserID: SystemUserID,
		Value: string(value), PermissionRead: 0, PermissionWrite: 0,
	}}); err != nil {
		return err
	}
	g.current.Store(&s)
	return nil
}

// pause closes new accounts for a time. by is banByAdmin or banBySystem.
func (g *accountGuard) pause(ctx context.Context, by string, length time.Duration) error {
	return g.change(ctx, func(s *accountGuardState) error {
		if by == banBySystem && s.NoAutoPauseUntil != 0 {
			return errAutoPauseHeld
		}
		s.PausedUntil, s.PausedBy = g.now().Add(length).Unix(), by
		return nil
	})
}

// endPause opens new accounts again. No automatic pause starts for a while:
// the operator has just said that it was wrong or is over.
func (g *accountGuard) endPause(ctx context.Context) error {
	return g.change(ctx, func(s *accountGuardState) error {
		s.PausedUntil, s.PausedBy = 0, ""
		s.NoAutoPauseUntil = g.now().Add(guardNoAutoPause).Unix()
		return nil
	})
}

// ---------------------------------------------------------------------------
// The sign-ins
// ---------------------------------------------------------------------------

// createInPause is the create field of a sign-in with an account of a
// provider or with an email. In a pause it is false, and Nakama refuses a
// person with no account. The apps never make an account in these ways.
func createInPause(asked *wrapperspb.BoolValue) *wrapperspb.BoolValue {
	if guard.paused() {
		return wrapperspb.Bool(false)
	}
	return asked
}

// BeforeAuthenticateDevice refuses a device with no account during a pause.
func BeforeAuthenticateDevice(ctx context.Context, logger runtime.Logger, db *sql.DB, _ runtime.NakamaModule, in *api.AuthenticateDeviceRequest) (*api.AuthenticateDeviceRequest, error) {
	makesNone := in.GetCreate() != nil && !in.GetCreate().GetValue()
	if makesNone || !guard.paused() {
		return in, nil
	}
	var known bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM user_device WHERE id = $1)`, in.GetAccount().GetId()).Scan(&known); err != nil {
		logger.Warn("account guard: a device is not looked up, the sign-in makes no account: %v", err)
		in.Create = wrapperspb.Bool(false)
		return in, nil
	}
	if !known {
		logger.Info("sign-in refused: call=AuthenticateDevice: new accounts are paused")
		return nil, errNewAccountsPaused
	}
	return in, nil
}

func BeforeAuthenticateEmail(_ context.Context, _ runtime.Logger, _ *sql.DB, _ runtime.NakamaModule, in *api.AuthenticateEmailRequest) (*api.AuthenticateEmailRequest, error) {
	in.Create = createInPause(in.GetCreate())
	return in, nil
}

// ---------------------------------------------------------------------------
// The calls of the operator
// ---------------------------------------------------------------------------

// AdminAccountGuard is the answer of admin_account_guard_get.
type AdminAccountGuard struct {
	accountGuardState
	Banned []AdminBannedUser `json:"banned"`
}

// AdminAccountGuardGetRPC gives the switches, the pause and the banned
// accounts.
func AdminAccountGuardGetRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, _ runtime.NakamaModule, _ string) (string, error) {
	if err := requireServerCaller(ctx, "admin_account_guard_get"); err != nil {
		return "", err
	}
	banned, err := listBannedAccounts(ctx, db)
	if err != nil {
		return "", adminReadFailed(logger, "admin_account_guard_get", err)
	}
	return adminReadAnswer(AdminAccountGuard{accountGuardState: guard.state(), Banned: banned})
}

// AdminAccountGuardSetRPC sets both switches. {block, pause, actor} -> the
// state. A pause that runs goes on.
func AdminAccountGuardSetRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, _ runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_account_guard_set"); err != nil {
		return "", err
	}
	var req struct {
		Block *bool  `json:"block"`
		Pause *bool  `json:"pause"`
		Actor string `json:"actor"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	req.Actor = strings.TrimSpace(req.Actor)
	if req.Block == nil || req.Pause == nil || req.Actor == "" {
		return "", runtime.NewError("block, pause and actor required", 3) // INVALID_ARGUMENT
	}
	err := guard.change(ctx, func(s *accountGuardState) error {
		s.Block, s.Pause = *req.Block, *req.Pause
		return nil
	})
	return guardAnswer(logger, "admin_account_guard_set", req.Actor, err)
}

// AdminNewAccountsPauseRPC starts a pause of 30 minutes or ends one. {on,
// actor} -> the state.
func AdminNewAccountsPauseRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, _ runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_new_accounts_pause"); err != nil {
		return "", err
	}
	var req struct {
		On    *bool  `json:"on"`
		Actor string `json:"actor"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	req.Actor = strings.TrimSpace(req.Actor)
	if req.On == nil || req.Actor == "" {
		return "", runtime.NewError("on and actor required", 3) // INVALID_ARGUMENT
	}
	var err error
	if *req.On {
		err = guard.pause(ctx, banByAdmin, guardPauseTime)
	} else {
		err = guard.endPause(ctx)
	}
	return guardAnswer(logger, "admin_new_accounts_pause", req.Actor, err)
}

func guardAnswer(logger runtime.Logger, rpc, actor string, err error) (string, error) {
	if err != nil {
		logger.Error("%s: %v", rpc, err)
		return "", runtime.NewError("the change is not stored", 13) // INTERNAL
	}
	s := guard.state()
	logger.Info("%s: actor=%s block=%t pause=%t paused_until=%d", rpc, actor, s.Block, s.Pause, s.PausedUntil)
	return adminReadAnswer(s)
}

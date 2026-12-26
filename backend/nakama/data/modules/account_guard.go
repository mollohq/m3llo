package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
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

	// guardBlocksPerHour is the most automatic bans in one hour. More than
	// that is a flood or a fault, and a person must look.
	guardBlocksPerHour = 20
	// guardAccounts is how many of the newest accounts an action can name.
	guardAccounts = 20_000
	// guardActionsMax is the most actions in one answer.
	guardActionsMax = 200
	// guardActionTime is the longest time that the actions of one answer take.
	guardActionTime = 10 * time.Second
)

var (
	// The text is for a person: an app can show it as it is.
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

	// recent reads the accounts that an automatic ban can be for.
	recent func(ctx context.Context, now time.Time) ([]recentAccount, error)
	// Only apply uses these two, and only the sender of the service events
	// calls it: the times of the automatic bans, and the accounts that got
	// one. An account that the operator unbanned is not banned again.
	blockedAt []time.Time
	blocked   map[string]bool
}

// guard is the account guard of this install. InitModule sets it before the
// first hook, and it does not change after.
var guard *accountGuard

// startAccountGuard reads the stored state, so a pause goes on over a restart.
func startAccountGuard(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule) error {
	g := &accountGuard{nk: nk, logger: logger, now: time.Now, blocked: make(map[string]bool)}
	g.recent = func(ctx context.Context, now time.Time) ([]recentAccount, error) {
		return recentAccounts(ctx, globalDb, now)
	}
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
// The actions of the receiver
// ---------------------------------------------------------------------------

// The receiver of the service events can answer a batch with actions
// (specs/04-BACKEND.md section 11.1). It is not trusted with more than its
// job needs: it can ban an account of the last 24 hours, it can pause new
// accounts for 30 minutes, and both only when the operator turned the switch
// on.

type guardAction struct {
	Do      string `json:"do"` // "block" or "pause"
	Who     string `json:"who"`
	Why     string `json:"why"`
	Minutes int    `json:"minutes"`
}

var (
	guardWho = regexp.MustCompile(`^[A-Za-z0-9_-]{16}$`)
	guardWhy = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// readActions reads an answer. Anything that is not right gives no action.
func readActions(body []byte) []guardAction {
	var answer struct {
		Actions []json.RawMessage `json:"actions"`
	}
	if json.Unmarshal(body, &answer) != nil || len(answer.Actions) > guardActionsMax {
		return nil
	}
	var out []guardAction
	for _, raw := range answer.Actions {
		var a guardAction
		if json.Unmarshal(raw, &a) != nil {
			continue
		}
		if !guardWhy.MatchString(a.Why) {
			a.Why = ""
		}
		if (a.Do == "block" && guardWho.MatchString(a.Who)) || (a.Do == "pause" && a.Minutes > 0) {
			out = append(out, a)
		}
	}
	return out
}

type recentAccount struct {
	ID     string
	Banned bool
}

// recentAccounts reads the accounts of the last 24 hours, the newest first.
func recentAccounts(ctx context.Context, db *sql.DB, now time.Time) ([]recentAccount, error) {
	if db == nil {
		return nil, errors.New("no database")
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, disable_time > to_timestamp(0)
		FROM users
		WHERE create_time > $1 AND id != $2
		ORDER BY create_time DESC
		LIMIT $3`, now.Add(-newAccountAge), systemUserID, guardAccounts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []recentAccount
	for rows.Next() {
		var a recentAccount
		if err := rows.Scan(&a.ID, &a.Banned); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// apply carries out the actions of one answer. who gives the name of an
// account in the events. A bug here must not stop the events.
func (g *accountGuard) apply(ctx context.Context, actions []guardAction, who func(string) string) {
	if g == nil || len(actions) == 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			g.logger.Error("account guard: a bug in an action: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, guardActionTime)
	defer cancel()

	var blocks []guardAction
	pause := 0 // minutes
	for _, a := range actions {
		if a.Do == "block" {
			blocks = append(blocks, a)
		} else {
			pause = max(pause, a.Minutes)
		}
	}
	if len(blocks) > 0 && g.state().Block && g.block(ctx, blocks, who) {
		// More bans than the limit is a flood.
		pause = int(guardPauseTime / time.Minute)
	}
	if pause > 0 && g.state().Pause && !g.paused() {
		g.pauseBySystem(ctx, min(time.Duration(pause)*time.Minute, guardPauseTime))
	}
}

// block bans the accounts that the actions name. True: the limit stopped it.
func (g *accountGuard) block(ctx context.Context, actions []guardAction, who func(string) string) (limited bool) {
	accounts, err := g.recent(ctx, g.now())
	if err != nil {
		g.logger.Error("account guard: the new accounts are not read: %v", err)
		noteEvent("action_refused", "failed", "")
		return false
	}
	byWho := make(map[string]recentAccount, len(accounts))
	for _, a := range accounts {
		byWho[who(a.ID)] = a
	}
	for _, action := range actions {
		account, known := byWho[action.Who]
		switch {
		case !known:
			g.logger.Warn("account guard: an action names no account of the last 24 hours")
			noteEvent("action_refused", "unknown_account", "")
		case account.Banned:
			// Done before.
		case g.blocked[account.ID]:
			// The operator took the ban of the system back.
			noteEvent("action_refused", "unbanned", "")
		case g.blocksInLastHour() >= guardBlocksPerHour:
			limited = true
			g.logger.Warn("account guard: %d automatic bans in one hour is the limit, user=%s stays", guardBlocksPerHour, account.ID)
			noteEvent("action_refused", "limit", "")
		default:
			if err := banAccount(ctx, g.logger, g.nk, account.ID, accountBan{By: banBySystem, Reason: action.Why}); err != nil {
				g.logger.Error("account guard: user=%s is not banned: %v", account.ID, err)
				noteEvent("action_refused", "failed", "")
				continue
			}
			g.blocked[account.ID] = true
			account.Banned = true // the same account can be in the answer again
			byWho[action.Who] = account
			g.blockedAt = append(g.blockedAt, g.now())
			g.logger.Info("account guard: user=%s is banned, reason=%s", account.ID, action.Why)
			noteEvent("account_blocked", "", account.ID)
		}
	}
	return limited
}

func (g *accountGuard) blocksInLastHour() int {
	since := g.now().Add(-time.Hour)
	for len(g.blockedAt) > 0 && !g.blockedAt[0].After(since) {
		g.blockedAt = g.blockedAt[1:]
	}
	return len(g.blockedAt)
}

func (g *accountGuard) pauseBySystem(ctx context.Context, length time.Duration) {
	switch err := g.pause(ctx, banBySystem, length); {
	case errors.Is(err, errAutoPauseHeld):
		g.logger.Info("account guard: no automatic pause: %v", err)
		noteEvent("action_refused", "held", "")
	case err != nil:
		g.logger.Error("account guard: no pause: %v", err)
		noteEvent("action_refused", "failed", "")
	default:
		g.logger.Info("account guard: new accounts are paused for %v", length)
		noteEvent("accounts_paused", "", "")
	}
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

// AdminAccountGuardSetRPC sets the switches. {block, pause, actor} -> the
// state. A switch that is not in the request stays as it is, so an old page
// does not turn it back. A pause that runs goes on.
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
	if (req.Block == nil && req.Pause == nil) || req.Actor == "" {
		return "", runtime.NewError("actor and block or pause required", 3) // INVALID_ARGUMENT
	}
	err := guard.change(ctx, func(s *accountGuardState) error {
		if req.Block != nil {
			s.Block = *req.Block
		}
		if req.Pause != nil {
			s.Pause = *req.Pause
		}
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

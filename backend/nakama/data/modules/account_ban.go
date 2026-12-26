package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// The ban of an account (specs/04-BACKEND.md section 4.9). Nakama refuses the
// sign-in of a banned account and ends its sessions. The record says who
// banned it, why and when. The admin page shows it.

const (
	// accountBansCollection holds one record for each banned account. The
	// account owns it, so it goes with the account. No client reads it.
	accountBansCollection = "account_bans"
	accountBanKey         = "ban"

	// banByAdmin and banBySystem are the values of accountBan.By.
	banByAdmin  = "admin"
	banBySystem = "system"

	// operatorReasonMax is the longest reason of an operator, in characters.
	operatorReasonMax = 500
)

// accountBan is the record of one ban.
type accountBan struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
	At     string `json:"at"` // RFC 3339
}

// AdminBannedUser is one banned account in the list of the admin page.
type AdminBannedUser struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Created     string `json:"created"`
	By          string `json:"by"`
	Reason      string `json:"reason"`
	BannedAt    string `json:"banned_at"`
}

// operatorAction has what every action of the operator carries.
type operatorAction struct {
	Reason string `json:"reason"`
	Actor  string `json:"actor"`
}

func (a *operatorAction) clean() error {
	a.Reason, a.Actor = strings.TrimSpace(a.Reason), strings.TrimSpace(a.Actor)
	if a.Reason == "" || a.Actor == "" {
		return runtime.NewError("reason and actor required", 3) // INVALID_ARGUMENT
	}
	if utf8.RuneCountInString(a.Reason) > operatorReasonMax {
		return runtime.NewError("the reason is too long", 3) // INVALID_ARGUMENT
	}
	return nil
}

// operatorAccount finds the account of an operator action. The system user is
// no account.
func operatorAccount(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, rpc, userID string) (*api.User, error) {
	if !builtinUUID.MatchString(userID) || userID == systemUserID {
		return nil, runtime.NewError("user_id must be a user id", 3) // INVALID_ARGUMENT
	}
	users, err := nk.UsersGetId(ctx, []string{userID}, nil)
	if err != nil {
		return nil, adminReadFailed(logger, rpc, err)
	}
	if len(users) == 0 {
		return nil, runtime.NewError("user not found", 5) // NOT_FOUND
	}
	return users[0], nil
}

// banAccount bans the account, ends its voice and its streams, and writes the
// record. The ban stands when the record cannot be written.
func banAccount(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, userID string, ban accountBan) error {
	if err := nk.UsersBanId(ctx, []string{userID}); err != nil {
		return err
	}
	endVoiceAndStreams(ctx, logger, nk, userID)
	showOffline(ctx, logger, nk, userID)
	ban.At = adminTime(time.Now())
	value, _ := json.Marshal(ban)
	if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: accountBansCollection, Key: accountBanKey, UserID: userID,
		Value: string(value), PermissionRead: 0, PermissionWrite: 0,
	}}); err != nil {
		logger.Warn("account ban: user=%s: the record is not written: %v", userID, err)
	}
	return nil
}

// endVoiceAndStreams takes an account out of voice and ends the streams that
// it hosts. A web guest is in the voice of a crew and is no member of it, so
// the voice part does not look at the crews.
func endVoiceAndStreams(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, userID string) {
	// The sessions of the account end too, and that writes "offline".
	voiceLeaveInternal(ctx, logger, nk, userID, voiceLeaveInternalOpts{skipPresenceWrite: true})
	forgetGuestSession(userID)
	crews, err := adminUserCrews(ctx, nk, userID)
	if err != nil {
		logger.Warn("user=%s: the crews are not read, a stream can go on: %v", userID, err)
		return
	}
	for _, c := range crews {
		endStreamOnCrewExit(ctx, logger, nk, userID, c.ID)
	}
}

// showOffline writes "offline" for a banned account. The end of its sessions
// writes it too, but the end of a stream can write the old status after that,
// and a person with no session has nothing that writes it.
func showOffline(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, userID string) {
	p, err := ReadPresence(ctx, nk, userID)
	if err == nil && p.Status == StatusOffline {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	p = &UserPresence{UserID: userID, Status: StatusOffline, LastSeen: now, Activity: &Activity{Type: ActivityNone}, UpdatedAt: now}
	if err := WritePresence(ctx, nk, p); err != nil {
		logger.Warn("user=%s: the presence is not written, the account can show as online: %v", userID, err)
		return
	}
	NotifyPresenceChanged(ctx, logger, nk, userID, p)
}

// AdminBanUserRPC bans one account. {user_id, reason, actor} ->
// {"success":true}.
func AdminBanUserRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_ban_user"); err != nil {
		return "", err
	}
	var req struct {
		operatorAction
		UserID string `json:"user_id"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if err := req.clean(); err != nil {
		return "", err
	}
	if _, err := operatorAccount(ctx, logger, nk, "admin_ban_user", req.UserID); err != nil {
		return "", err
	}
	if err := banAccount(ctx, logger, nk, req.UserID, accountBan{By: banByAdmin, Reason: req.Reason}); err != nil {
		logger.Error("admin_ban_user: user=%s: %v", req.UserID, err)
		return "", runtime.NewError("ban failed", 13) // INTERNAL
	}
	logger.Info("admin_ban_user: user=%s actor=%s", req.UserID, req.Actor)
	return `{"success":true}`, nil
}

// readAccountBan reads the record of a banned account. A ban with no record
// has only its time.
func readAccountBan(ctx context.Context, nk runtime.NakamaModule, userID string, at time.Time) *accountBan {
	return banFromRecord(readStorageValue(ctx, nk, accountBansCollection, accountBanKey, userID), at)
}

func banFromRecord(record []byte, at time.Time) *accountBan {
	ban := accountBan{}
	if json.Unmarshal(record, &ban) != nil {
		ban = accountBan{}
	}
	if ban.At == "" {
		ban.At = adminTime(at)
	}
	return &ban
}

// listBannedAccounts gives the banned accounts, the newest ban first.
func listBannedAccounts(ctx context.Context, db *sql.DB) ([]AdminBannedUser, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT u.id, u.username, COALESCE(u.display_name, ''), COALESCE(u.avatar_url, ''), u.create_time, u.disable_time,
			COALESCE(s.value::text, '')
		FROM users u
		LEFT JOIN storage s ON s.collection = $1 AND s.key = $2 AND s.user_id = u.id
		WHERE u.disable_time > to_timestamp(0)
		ORDER BY u.disable_time DESC, u.id
		LIMIT 200`, accountBansCollection, accountBanKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminBannedUser{}
	for rows.Next() {
		var u AdminBannedUser
		var created, banned time.Time
		var record string
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarURL, &created, &banned, &record); err != nil {
			return nil, err
		}
		ban := banFromRecord([]byte(record), banned)
		u.Created, u.By, u.Reason, u.BannedAt = adminTime(created), ban.By, ban.Reason, ban.At
		out = append(out, u)
	}
	return out, rows.Err()
}

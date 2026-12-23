package main

// Blocks (specs/features/MODERATION.md section 3). A block is the friend
// edge of Nakama with state 3, from the user who blocks to the blocked user.
// The client cannot call the friend API (builtin_api_hooks.go), so these RPCs
// are the only way to make or remove a block. The apps hide what a blocked
// user writes (mello-core). The server skips the pushes between the two and
// leaves each out of the user search of the other.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heroiclabs/nakama-common/runtime"
)

// friendStateBlocked is the state of a block in the user_edge table of Nakama.
const friendStateBlocked = 3

// blockedListMax bounds the list of one user. A user with more blocks gets
// the first page only.
const blockedListMax = 1000

// blockStore reads the block edges of the user_edge table. The runtime of
// Nakama lists the edges of one user only, and a push to many members needs
// both directions in one read.
type blockStore interface {
	// BlockedWith returns the ids among others that have a block with
	// userID, in either direction.
	BlockedWith(ctx context.Context, userID string, others []string) (map[string]bool, error)
}

// blocks returns the store of this install, or nil when the module has no
// database handle. A var so a test gives a fake.
var blocks = func() blockStore {
	if globalDb == nil {
		return nil
	}
	return sqlBlocks{db: globalDb}
}

type sqlBlocks struct {
	db *sql.DB
}

func (s sqlBlocks) BlockedWith(ctx context.Context, userID string, others []string) (map[string]bool, error) {
	out := map[string]bool{}
	if !builtinUUID.MatchString(userID) {
		return out, nil
	}
	args := []interface{}{userID, friendStateBlocked}
	marks := make([]string, 0, len(others))
	for _, id := range others {
		// The statement casts each id to UUID: a test id or a guest id is
		// no account and has no block.
		if !builtinUUID.MatchString(id) {
			continue
		}
		args = append(args, id)
		marks = append(marks, fmt.Sprintf("$%d::UUID", len(args)))
	}
	if len(marks) == 0 {
		return out, nil
	}
	in := strings.Join(marks, ", ")
	rows, err := s.db.QueryContext(ctx,
		`SELECT destination_id FROM user_edge WHERE source_id = $1::UUID AND state = $2 AND destination_id IN (`+in+`)
		 UNION
		 SELECT source_id FROM user_edge WHERE destination_id = $1::UUID AND state = $2 AND source_id IN (`+in+`)`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// withoutBlocked returns ids without the ids that have a block with userID,
// in either direction. When the store cannot answer, it returns nothing: a
// push that may reach a user who blocked the sender is not sent.
func withoutBlocked(ctx context.Context, logger runtime.Logger, userID string, ids []string) []string {
	if len(ids) == 0 || userID == "" {
		return ids
	}
	store := blocks()
	if store == nil {
		return ids
	}
	blocked, err := store.BlockedWith(ctx, userID, ids)
	if err != nil {
		logger.Warn("blocks: read for %s failed, the push goes to nobody: %v", userID, err)
		return nil
	}
	if len(blocked) == 0 {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !blocked[id] {
			out = append(out, id)
		}
	}
	return out
}

// blockedEither reports whether a and b have a block in either direction. A
// failed read counts as a block (withoutBlocked).
func blockedEither(ctx context.Context, logger runtime.Logger, a, b string) bool {
	return len(withoutBlocked(ctx, logger, a, []string{b})) == 0
}

// parseBlockTarget reads the user id of a block request.
func parseBlockTarget(logger runtime.Logger, rpc, callerID, payload string) (string, error) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || !reportID(req.UserID) || req.UserID == callerID {
		return "", rpcFail(logger, errBadRequest, "%s: bad request from %s", rpc, callerID)
	}
	return req.UserID, nil
}

// BlockUserRPC blocks a user for the caller. It also stores a report row of
// kind block, so the operator learns of it. The blocked user is not told.
func BlockUserRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || callerID == "" {
		return "", errNoSession
	}
	target, err := parseBlockTarget(logger, "block_user", callerID, payload)
	if err != nil {
		return "", err
	}
	users, err := nk.UsersGetId(ctx, []string{target}, nil)
	if err != nil {
		return "", rpcFail(logger, errInternal, "block_user: user read: %v", err)
	}
	if len(users) == 0 {
		return "", errUserNotFound
	}
	if err := nk.FriendsBlock(ctx, callerID, "", []string{target}, nil); err != nil {
		return "", rpcFail(logger, errInternal, "block_user: %v", err)
	}
	logger.Info("block: %s blocked %s", callerID, target)

	// The report row. A failure here keeps the block: the block is what the
	// member asked for.
	r := MediaReport{
		Kind: reportKindBlock, ReporterID: callerID, TargetUserID: target,
		Excerpt: displayNameOrUsername(users[0].GetDisplayName(), users[0].GetUsername()),
		Ts:      reportNow().UnixMilli(),
	}
	r.Target = reportTarget(r)
	if all, err := listMediaReports(ctx, nk); err != nil {
		logger.Warn("block_user: reports read: %v", err)
	} else if openID, _ := reportGate(all, callerID, r.Target, r.Ts); openID == "" {
		if _, err := writeMediaReport(ctx, nk, r, nil); err != nil {
			logger.Warn("block_user: report write: %v", err)
		}
	}
	return `{"success":true}`, nil
}

// UnblockUserRPC removes the block of the caller. A block that the other
// user made stays: Nakama deletes the edge of the caller only.
func UnblockUserRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || callerID == "" {
		return "", errNoSession
	}
	target, err := parseBlockTarget(logger, "unblock_user", callerID, payload)
	if err != nil {
		return "", err
	}
	if err := nk.FriendsDelete(ctx, callerID, "", []string{target}, nil); err != nil {
		return "", rpcFail(logger, errInternal, "unblock_user: %v", err)
	}
	logger.Info("block: %s unblocked %s", callerID, target)
	return `{"success":true}`, nil
}

// BlockedUser is one row of the blocked_list response.
type BlockedUser struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
}

// blockedByUser returns the users that userID blocked, up to blockedListMax.
func blockedByUser(ctx context.Context, nk runtime.NakamaModule, userID string) ([]BlockedUser, error) {
	state := friendStateBlocked
	out := []BlockedUser{}
	cursor := ""
	for len(out) < blockedListMax {
		friends, next, err := nk.FriendsList(ctx, userID, 100, &state, cursor)
		if err != nil {
			return nil, err
		}
		for _, f := range friends {
			u := f.GetUser()
			if u == nil || u.GetId() == "" {
				continue
			}
			out = append(out, BlockedUser{
				UserID:      u.GetId(),
				DisplayName: displayNameOrUsername(u.GetDisplayName(), u.GetUsername()),
				AvatarURL:   u.GetAvatarUrl(),
			})
		}
		if next == "" || len(friends) == 0 {
			break
		}
		cursor = next
	}
	return out, nil
}

// BlockedListRPC lists the users the caller blocked. The users who blocked
// the caller are not in it.
func BlockedListRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	callerID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || callerID == "" {
		return "", errNoSession
	}
	users, err := blockedByUser(ctx, nk, callerID)
	if err != nil {
		return "", rpcFail(logger, errInternal, "blocked_list: %v", err)
	}
	out, _ := json.Marshal(map[string]interface{}{"users": users})
	return string(out), nil
}

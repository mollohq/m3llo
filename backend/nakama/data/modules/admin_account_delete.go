package main

import (
	"context"
	"database/sql"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The delete of an account by the operator (specs/04-BACKEND.md section 4.9).
//
// Nakama runs no hook when the server deletes an account. So this call runs
// the two steps of the account hooks itself (ledger_user_scrub.go): a crew
// gets a new owner before the delete, and the scrub starts after it.

var errOperatorDeleteHandover = runtime.NewError("The account was not deleted. A crew of this person could not be handed to another member.", 14) // UNAVAILABLE

// AdminDeleteUserRPC deletes one account for good. {user_id, username,
// reason, actor} -> {"success":true}. The username must be the one of the
// account: the operator typed it.
func AdminDeleteUserRPC(ctx context.Context, logger runtime.Logger, _ *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_delete_user"); err != nil {
		return "", err
	}
	var req struct {
		operatorAction
		UserID   string `json:"user_id"`
		Username string `json:"username"`
	}
	if err := parseAdminRead(payload, &req); err != nil {
		return "", err
	}
	if err := req.clean(); err != nil {
		return "", err
	}
	user, err := operatorAccount(ctx, logger, nk, "admin_delete_user", req.UserID)
	if err != nil {
		return "", err
	}
	if req.Username != user.GetUsername() {
		return "", runtime.NewError("the username is not the one of the account", 9) // FAILED_PRECONDITION
	}
	if err := deleteAccountByOperator(ctx, logger, nk, req.UserID); err != nil {
		return "", err
	}
	logger.Info("admin_delete_user: user=%s actor=%s", req.UserID, req.Actor)
	return `{"success":true}`, nil
}

func deleteAccountByOperator(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, userID string) error {
	if err := prepareAccountDelete(ctx, logger, nk, userID); err != nil {
		return errOperatorDeleteHandover
	}
	endVoiceAndStreams(ctx, logger, nk, userID)
	if err := nk.AccountDeleteId(ctx, userID, false); err != nil {
		logger.Error("admin_delete_user: user=%s: %v", userID, err)
		return runtime.NewError("delete failed", 13) // INTERNAL
	}
	finishAccountDelete(ctx, logger, nk, userID)
	return nil
}

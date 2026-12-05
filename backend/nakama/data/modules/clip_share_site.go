package main

import (
	"context"
	"database/sql"
	"errors"

	"github.com/heroiclabs/nakama-common/runtime"
)

const mediaReportKindClip = "clip"

func ResolveClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "", errInternal
}

func ReportClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "", errInternal
}

func purgeCrewClipShares(ctx context.Context, nk runtime.NakamaModule, res *crewPurgeResult, crewID string) {
	res.fail("not built")
}

func scrubClipShares(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID, userID string) error {
	return errors.New("not built")
}

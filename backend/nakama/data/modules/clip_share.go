package main

import (
	"context"
	"database/sql"
	"errors"

	"github.com/heroiclabs/nakama-common/runtime"
)

// Sharing a game clip outside the crew (specs/features/CLIPS.md section 16).

const (
	ClipSharesCollection = "clip_shares"
	clipShareIDLen       = 10

	clipShareLive    = "live"
	clipShareOff     = "off"
	clipShareBlocked = "blocked"

	clipShareEndStopped  = "stopped"
	clipShareEndTakedown = "taken_down"
)

var (
	errClipNotShareable      = runtime.NewError("CLIP_NOT_SHAREABLE", 9)
	errClipShareClipperOnly  = runtime.NewError("CLIP_SHARE_CLIPPER_ONLY", 7)
	errClipShareBlocked      = runtime.NewError("CLIP_SHARE_BLOCKED", 9)
	errClipUnshareNotAllowed = runtime.NewError("CLIP_UNSHARE_NOT_ALLOWED", 7)
)

type ClipShare struct {
	ShareID   string         `json:"share_id"`
	CrewID    string         `json:"crew_id"`
	ClipID    string         `json:"clip_id"`
	ClipperID string         `json:"clipper_id,omitempty"`
	SharedBy  string         `json:"shared_by,omitempty"`
	InClip    []string       `json:"in_clip,omitempty"`
	State     string         `json:"state"`
	EndedBy   string         `json:"ended_by,omitempty"`
	EndedAt   int64          `json:"ended_at,omitempty"`
	EndReason string         `json:"end_reason,omitempty"`
	Used      map[string]int `json:"used,omitempty"`
}

var (
	clipShareReady  = func() bool { return false }
	clipShareCopy   = func(ctx context.Context, src, dst, contentType string) error { return errors.New("not built") }
	clipShareDelete = func(ctx context.Context, keys []string) error { return errors.New("not built") }
)

func newClipShareID() (string, error) { return "", errors.New("not built") }
func validClipShareID(id string) bool { return false }

func readClipShare(ctx context.Context, nk runtime.NakamaModule, id string) (*ClipShare, string, error) {
	return nil, "", errors.New("not built")
}

func ClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "", errInternal
}

func ClipUnshareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "", errInternal
}

func ClipShareUsedRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "", errInternal
}

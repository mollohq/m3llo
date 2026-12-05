package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// Sharing a game clip outside the crew (specs/features/CLIPS.md section 16).
//
// A share is a record of its own with its own copy of the two objects of the
// clip. The address of the original holds the crew id and is cached for a
// year, so a page on it could never be taken back. The copy has a short cache
// and is deleted when the share ends. The crew keeps the clip.

const (
	// ClipSharesCollection holds one record for each share, system-owned,
	// key share id. No client reads it.
	ClipSharesCollection = "clip_shares"
	// ClipShareIndexCollection holds the share ids of a crew, system-owned,
	// key crew id: the delete of a crew and of an account find the shares
	// through it.
	ClipShareIndexCollection = "clip_share_index"

	clipShareIDLen = 10
	// clipShareIDAlphabet has no characters that read alike (0 O, 1 l I).
	clipShareIDAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	clipShareKeyPrefix  = "shared/"
	// clipShareCacheControl is set on both copies. A deleted copy leaves the
	// edge within this time.
	clipShareCacheControl = "public, max-age=300"

	clipShareLive    = "live"
	clipShareOff     = "off"
	clipShareBlocked = "blocked"

	// Why a share ended.
	clipShareEndStopped  = "stopped"         // the member who shared it stopped
	clipShareEndTakedown = "taken_down"      // a member in the clip, the clipper or an admin
	clipShareEndReported = "reported"        // the operator, after a report
	clipShareEndAccount  = "account_deleted" // the clipper or a member in the clip deleted the account

	// clipShareSiteEnv names the environment variable with the address of
	// the site, for the link of a share.
	clipShareSiteEnv     = "MELLO_SITE_URL"
	clipShareSiteDefault = "https://m3llo.app"

	clipShareFirstEvent = "clip_share_first"
	clipShareFirstBody  = "Heads up, clips from this crew can be shared outside m3llo now. If you're in one, you can take its link down."
)

var (
	// errClipNotShareable: not a game clip, or its video is not uploaded.
	errClipNotShareable = runtime.NewError("CLIP_NOT_SHAREABLE", 9)
	// errClipShareClipperOnly: the clip has no roster, so only its clipper
	// shares it.
	errClipShareClipperOnly = runtime.NewError("CLIP_SHARE_CLIPPER_ONLY", 7)
	// errClipShareBlocked: the link was taken down. The clip is not shared again.
	errClipShareBlocked = runtime.NewError("CLIP_SHARE_BLOCKED", 9)
	// errClipUnshareNotAllowed: the member did not share the clip, is not in
	// it and is not an admin.
	errClipUnshareNotAllowed = runtime.NewError("CLIP_UNSHARE_NOT_ALLOWED", 7)
	errClipNotFound          = runtime.NewError("CLIP_NOT_FOUND", 5)
	// errClipShareGone is the answer for a share that ended and for an id
	// that never was one. The two are the same to a caller.
	errClipShareGone = runtime.NewError("CLIP_SHARE_GONE", 5)

	clipShareIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{10}$`)

	// clipShareTargets are the share targets a client counts a press of.
	clipShareTargets = map[string]bool{"copy": true}
	clipShareClients = map[string]bool{"desktop": true, "ios": true}
)

// ClipShare is clip_shares/{share_id}.
type ClipShare struct {
	ShareID string `json:"share_id"`
	CrewID  string `json:"crew_id"`
	ClipID  string `json:"clip_id"`
	// ClipperID, SharedBy, InClip and EndedBy are user ids. The scrub of a
	// deleted account clears them (scrubClipShares).
	ClipperID string `json:"clipper_id,omitempty"`
	SharedBy  string `json:"shared_by,omitempty"`
	SharedAt  int64  `json:"shared_at"`
	// InClip is the roster of the clip at the share: who may take the link
	// down. Empty for a clip with no roster.
	InClip    []string `json:"in_clip,omitempty"`
	State     string   `json:"state"`
	EndedBy   string   `json:"ended_by,omitempty"`
	EndedAt   int64    `json:"ended_at,omitempty"`
	EndReason string   `json:"end_reason,omitempty"`
	// What the page shows, copied from the clip at the share.
	Game            string  `json:"game,omitempty"`
	DurationSeconds float64 `json:"duration_seconds"`
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
	ClipTs          int64   `json:"clip_ts"`
	HasPoster       bool    `json:"has_poster,omitempty"`
	// Used counts the presses of a share target, key "client:target".
	Used map[string]int `json:"used,omitempty"`
}

// ClipShareIndex is clip_share_index/{crew_id}.
type ClipShareIndex struct {
	ShareIDs []string `json:"share_ids"`
	// Announced: the crew chat got the one message about sharing.
	Announced bool `json:"announced,omitempty"`
}

// The three calls to the clips bucket. Vars, so a test has a bucket in memory.
var (
	clipShareReady = func() bool { return S3IsConfigured() }
	clipShareCopy  = func(ctx context.Context, src, dst, contentType string) error {
		return copyObject(ctx, s3Client, s3Bucket, src, dst, contentType, clipShareCacheControl)
	}
	clipShareDelete = func(ctx context.Context, keys []string) error {
		var first error
		for _, k := range keys {
			if err := deleteObject(ctx, s3Client, s3Bucket, k); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
)

// newClipShareID returns 10 random characters.
func newClipShareID() (string, error) {
	n := big.NewInt(int64(len(clipShareIDAlphabet)))
	b := make([]byte, clipShareIDLen)
	for i := range b {
		k, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", err
		}
		b[i] = clipShareIDAlphabet[k.Int64()]
	}
	return string(b), nil
}

// validClipShareID reports whether id has the form of a share id. The id is
// part of two object keys.
func validClipShareID(id string) bool {
	return clipShareIDPattern.MatchString(id)
}

// clipShareKeys returns the object keys of the copies of a share.
func clipShareKeys(shareID string) (posterKey, videoKey string) {
	return clipShareKeyPrefix + shareID + ".jpg", clipShareKeyPrefix + shareID + ".mp4"
}

// clipShareURL is the public address of a share.
func clipShareURL(shareID string) string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(clipShareSiteEnv)), "/")
	if base == "" {
		base = clipShareSiteDefault
	}
	return base + "/c/" + shareID
}

func readClipShare(ctx context.Context, nk runtime.NakamaModule, id string) (*ClipShare, string, error) {
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{
		{Collection: ClipSharesCollection, Key: id, UserID: SystemUserID},
	})
	if err != nil {
		return nil, "", err
	}
	if len(objects) == 0 {
		return nil, "", nil
	}
	var rec ClipShare
	if err := json.Unmarshal([]byte(objects[0].GetValue()), &rec); err != nil {
		return nil, "", err
	}
	return &rec, objects[0].GetVersion(), nil
}

func writeClipShare(ctx context.Context, nk runtime.NakamaModule, rec *ClipShare, version string) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: ClipSharesCollection, Key: rec.ShareID, UserID: SystemUserID,
		Value: string(data), Version: version, PermissionRead: 0, PermissionWrite: 0,
	}})
	return err
}

// updateClipShare changes a share record with the version retry of the other
// document writers. change returns false to leave the record as it is. It
// returns the record after the change, nil when there is none.
func updateClipShare(ctx context.Context, nk runtime.NakamaModule, id string, change func(*ClipShare) bool) (*ClipShare, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		rec, version, err := readClipShare(ctx, nk, id)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, nil
		}
		if !change(rec) {
			return rec, nil
		}
		if last = writeClipShare(ctx, nk, rec, version); last == nil {
			return rec, nil
		}
		retryWait(attempt)
	}
	return nil, fmt.Errorf("clip share %s: %w", id, last)
}

func readClipShareIndex(ctx context.Context, nk runtime.NakamaModule, crewID string) (*ClipShareIndex, string, error) {
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{
		{Collection: ClipShareIndexCollection, Key: crewID, UserID: SystemUserID},
	})
	if err != nil {
		return nil, "", err
	}
	idx := &ClipShareIndex{}
	if len(objects) == 0 {
		return idx, "", nil
	}
	if err := json.Unmarshal([]byte(objects[0].GetValue()), idx); err != nil {
		return nil, "", err
	}
	return idx, objects[0].GetVersion(), nil
}

// updateClipShareIndex changes the index of a crew with the version retry of
// the other document writers. change returns false to leave it as it is.
func updateClipShareIndex(ctx context.Context, nk runtime.NakamaModule, crewID string, change func(*ClipShareIndex) bool) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		idx, version, rerr := readClipShareIndex(ctx, nk, crewID)
		if rerr != nil {
			return rerr
		}
		if !change(idx) {
			return nil
		}
		data, _ := json.Marshal(idx)
		if version == "" {
			version = "*"
		}
		if _, err = nk.StorageWrite(ctx, []*runtime.StorageWrite{{
			Collection: ClipShareIndexCollection, Key: crewID, UserID: SystemUserID,
			Value: string(data), Version: version, PermissionRead: 0, PermissionWrite: 0,
		}}); err == nil {
			return nil
		}
		retryWait(attempt)
	}
	return err
}

// addToClipShareIndex adds a share id to the index of its crew. The delete
// of a crew and of an account find a share only through the index, so a
// share id goes in before the clip takes the link. An id of a share that
// did not happen does no harm: it has no record.
func addToClipShareIndex(ctx context.Context, nk runtime.NakamaModule, crewID, shareID string) error {
	return updateClipShareIndex(ctx, nk, crewID, func(idx *ClipShareIndex) bool {
		idx.ShareIDs = append(idx.ShareIDs, shareID)
		return true
	})
}

// announceClipSharing reports whether the crew chat did not get the message
// about sharing yet, and marks it as sent.
func announceClipSharing(ctx context.Context, nk runtime.NakamaModule, crewID string) bool {
	first := false
	err := updateClipShareIndex(ctx, nk, crewID, func(idx *ClipShareIndex) bool {
		first = !idx.Announced
		idx.Announced = true
		return first
	})
	return err == nil && first
}

// crewStateOf returns the group_edge state of a user in a crew. member is
// false for a user with no membership: a stranger, an open join request, a ban.
func crewStateOf(ctx context.Context, nk runtime.NakamaModule, crewID, userID string) (state int32, member bool) {
	if crewID == "" || userID == "" {
		return 0, false
	}
	cursor := ""
	for {
		members, next, err := nk.GroupUsersList(ctx, crewID, 100, nil, cursor)
		if err != nil {
			return 0, false
		}
		for _, m := range members {
			if m.GetUser().GetId() == userID {
				st := m.GetState().GetValue()
				return st, isMemberState(st)
			}
		}
		if next == "" || len(members) == 0 {
			return 0, false
		}
		cursor = next
	}
}

// gameClipWithID picks the game clip with a clip_id from the clips of a
// crew. The pointer is into clips.
func gameClipWithID(clips []StoredClip, clipID string) *StoredClip {
	for i := range clips {
		if clips[i].ClipID == clipID && clips[i].ClipType == clipTypeGame {
			return &clips[i]
		}
	}
	return nil
}

// clipShareRole says what a member may do with the link of a clip.
type clipShareRole int

const (
	clipShareRoleNone   clipShareRole = iota
	clipShareRoleSharer               // stops the share; the clip can be shared again
	clipShareRoleInClip               // takes the link down for good
)

// clipShareRoleOf is the rule of who may end a share. The member who shared
// it stops it. The clipper, a member in the clip and an owner or admin of
// the crew take it down. For a clip with no roster nobody knows who is in
// it, so every member takes it down. Pure, so the rule is testable.
func clipShareRoleOf(rec ClipShare, userID string, crewState int32) clipShareRole {
	switch {
	case userID == "":
		return clipShareRoleNone
	case userID == rec.SharedBy:
		return clipShareRoleSharer
	case userID == rec.ClipperID, crewState == groupStateSuperadmin, crewState == groupStateAdmin, len(rec.InClip) == 0:
		return clipShareRoleInClip
	}
	for _, id := range rec.InClip {
		if id == userID {
			return clipShareRoleInClip
		}
	}
	return clipShareRoleNone
}

// errClipShareNoBucket: the copies of a share cannot be deleted, because the
// server has no clips bucket now. The share stays as it is.
var errClipShareNoBucket = errors.New("the clips bucket is not configured")

// endClipShare ends a share: the record gets the state, the two copies are
// deleted, and the clip loses its link. state blocked also marks the clip,
// so it is not shared again. The record changes first: the page then
// answers gone while the copies go.
//
// A live share takes either state. A share that was stopped (off) still
// takes a takedown (blocked): a stop by the member who shared it must not
// keep the clip shareable when a member in it, an admin or the operator
// takes it down a moment later. Nothing changes a blocked share. It can run
// again on a share that ended: the copies are deleted again, in case an
// earlier delete failed. It returns the record as it is after the call.
func endClipShare(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, shareID, state, reason, by string) (*ClipShare, error) {
	if !clipShareReady() {
		return nil, errClipShareNoBucket
	}
	rec, err := updateClipShare(ctx, nk, shareID, func(r *ClipShare) bool {
		if r.State != clipShareLive && (r.State != clipShareOff || state != clipShareBlocked) {
			return false
		}
		r.State, r.EndReason, r.EndedBy, r.EndedAt = state, reason, by, time.Now().UnixMilli()
		return true
	})
	if err != nil || rec == nil {
		return rec, err
	}
	posterKey, videoKey := clipShareKeys(shareID)
	if err := clipShareDelete(ctx, []string{posterKey, videoKey}); err != nil {
		// The record is ended and the page is gone. The copies stay until a
		// later call: the caller gets the error and tries again.
		return rec, fmt.Errorf("delete of the copies of share %s: %w", shareID, err)
	}
	find := func(clips []StoredClip) *StoredClip { return gameClipWithID(clips, rec.ClipID) }
	if err := updateStoredClip(ctx, nk, rec.CrewID, rec.ClipID, find, func(c *StoredClip) {
		if c.ShareID == shareID {
			c.ShareID, c.SharedBy, c.SharedByName, c.SharedAt = "", "", "", 0
		}
		if rec.State == clipShareBlocked {
			c.ShareBlocked = true
		}
	}); err != nil {
		// The clip can be gone already (the account of its clipper was deleted).
		logger.Warn("clip share %s: clip %s of crew %s not updated: %v", shareID, rec.ClipID, rec.CrewID, err)
	}
	PushFeedChanged(ctx, logger, nk, rec.CrewID, "clip_share")
	return rec, nil
}

// ---------------------------------------------------------------------------
// RPC: clip_share
// ---------------------------------------------------------------------------

type clipShareRequest struct {
	CrewID string `json:"crew_id"`
	ClipID string `json:"clip_id"`
}

func clipShareResponse(c StoredClip) string {
	out, _ := json.Marshal(map[string]interface{}{
		"share_id":  c.ShareID,
		"url":       clipShareURL(c.ShareID),
		"shared_by": c.SharedBy,
		"shared_at": c.SharedAt,
	})
	return string(out)
}

// ClipShareRPC makes the link of a game clip. Any member of the crew shares a
// clip with a roster. A clip that is shared already answers with its link.
func ClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if userID == "" {
		return "", errNoSession
	}
	var req clipShareRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil || req.CrewID == "" || !validGameClipID(req.ClipID) {
		return "", rpcFail(logger, errBadRequest, "clip_share: crew_id and a valid clip_id required")
	}
	if !isCrewMember(ctx, nk, req.CrewID, userID) {
		return "", errNotAMember
	}
	clip := gameClipWithID(crewClipsWithID(ctx, nk, req.CrewID, req.ClipID), req.ClipID)
	if clip == nil {
		for _, c := range crewClipsWithID(ctx, nk, req.CrewID, req.ClipID) {
			if c.ClipID == req.ClipID {
				return "", errClipNotShareable // a voice clip
			}
		}
		return "", errClipNotFound
	}
	if clip.ShareBlocked {
		return "", errClipShareBlocked
	}
	if clip.ShareID != "" {
		if rec, _, err := readClipShare(ctx, nk, clip.ShareID); err == nil && rec != nil && rec.State == clipShareLive {
			return clipShareResponse(*clip), nil
		}
	}
	if clip.MediaURL == "" {
		return "", errClipNotShareable
	}
	if len(clip.Participants) == 0 && clip.ActorID != userID {
		return "", errClipShareClipperOnly
	}
	if !clipShareReady() {
		return "", rpcFail(logger, errMediaOff, "clip_share: the clips bucket is not configured")
	}

	shareID, err := newClipShareID()
	if err != nil {
		return "", rpcFail(logger, errInternal, "clip_share: share id: %v", err)
	}
	posterKey, videoKey := gameClipKeys(req.CrewID, req.ClipID)
	sharedPoster, sharedVideo := clipShareKeys(shareID)
	s3ctx, cancel := context.WithTimeout(ctx, gameClipS3Timeout)
	defer cancel()
	drop := func() {
		if err := clipShareDelete(context.WithoutCancel(ctx), []string{sharedPoster, sharedVideo}); err != nil {
			logger.Error("clip_share: delete of the copies of %s failed: %v", shareID, err)
		}
	}
	if err := clipShareCopy(s3ctx, videoKey, sharedVideo, gameClipVideoType); err != nil {
		drop()
		return "", rpcFail(logger, errInternal, "clip_share: video copy: %v", err)
	}
	hasPoster := clip.PosterURL != ""
	if hasPoster {
		if err := clipShareCopy(s3ctx, posterKey, sharedPoster, gameClipPosterType); err != nil {
			drop()
			return "", rpcFail(logger, errInternal, "clip_share: poster copy: %v", err)
		}
	}

	now := time.Now().UnixMilli()
	rec := &ClipShare{
		ShareID: shareID, CrewID: req.CrewID, ClipID: req.ClipID,
		ClipperID: clip.ActorID, SharedBy: userID, SharedAt: now,
		InClip: clip.Participants, State: clipShareLive,
		Game: clip.Game, DurationSeconds: clip.DurationSeconds, Width: clip.Width, Height: clip.Height,
		ClipTs: clip.Ts, HasPoster: hasPoster,
	}
	// Create-only: an id that is taken fails the write.
	if err := writeClipShare(ctx, nk, rec, "*"); err != nil {
		drop()
		return "", rpcFail(logger, errInternal, "clip_share: record write: %v", err)
	}
	undo := func() {
		drop()
		if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{{Collection: ClipSharesCollection, Key: shareID, UserID: SystemUserID}}); err != nil {
			logger.Error("clip_share: delete of record %s failed: %v", shareID, err)
		}
	}

	// The index first: without it the delete of the crew and of an account
	// do not find the share.
	if err := addToClipShareIndex(ctx, nk, req.CrewID, shareID); err != nil {
		undo()
		return "", rpcFail(logger, errInternal, "clip_share: index write: %v", err)
	}

	// The clip takes the link only when it has none: two members who share
	// at the same moment get one link. The update runs on both stores of the
	// dual write (ledgerWriteOrdered), so what the clip holds afterwards is
	// read from the store that is the truth, not taken from the update.
	name := resolveUsername(ctx, nk, userID)
	find := func(clips []StoredClip) *StoredClip { return gameClipWithID(clips, req.ClipID) }
	if err := updateStoredClip(ctx, nk, req.CrewID, req.ClipID, find, func(c *StoredClip) {
		if !c.ShareBlocked && c.ShareID == "" {
			c.ShareID, c.SharedBy, c.SharedByName, c.SharedAt = shareID, userID, name, now
		}
	}); err != nil {
		undo()
		return "", rpcFail(logger, errInternal, "clip_share: clip update: %v", err)
	}
	after := gameClipWithID(crewClipsWithID(ctx, nk, req.CrewID, req.ClipID), req.ClipID)
	if after == nil {
		undo()
		return "", rpcFail(logger, errInternal, "clip_share: the clip is gone after the update")
	}
	won := *after
	if won.ShareBlocked {
		undo()
		return "", errClipShareBlocked
	}
	if won.ShareID != shareID {
		undo()
		return clipShareResponse(won), nil
	}
	logger.Info("clip_share: crew=%s clip=%s share=%s by=%s in_clip=%d", req.CrewID, req.ClipID, shareID, userID, len(rec.InClip))

	PushFeedChanged(ctx, logger, nk, req.CrewID, "clip_share")
	// The client of a member in the clip shows a corner toast. Ids only.
	PushCrewEvent(ctx, logger, nk, req.CrewID, "clip_shared", map[string]interface{}{
		"clip_id":   req.ClipID,
		"shared_by": userID,
		"in_clip":   rec.InClip,
	})
	if announceClipSharing(ctx, nk, req.CrewID) {
		if channelID, err := nk.ChannelIdBuild(ctx, "", req.CrewID, runtime.Group); err == nil {
			SendSystemMessage(ctx, logger, nk, channelID, clipShareFirstEvent, clipShareFirstBody, nil)
		}
	}
	return clipShareResponse(won), nil
}

// ---------------------------------------------------------------------------
// RPC: clip_unshare
// ---------------------------------------------------------------------------

// ClipUnshareRPC ends the link of a clip. The member who shared it stops it.
// The clipper, a member in the clip and an admin take it down for good
// (clipShareRoleOf). A clip with no link answers with its state and no error.
func ClipUnshareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if userID == "" {
		return "", errNoSession
	}
	var req clipShareRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil || req.CrewID == "" || !validGameClipID(req.ClipID) {
		return "", rpcFail(logger, errBadRequest, "clip_unshare: crew_id and a valid clip_id required")
	}
	crewState, member := crewStateOf(ctx, nk, req.CrewID, userID)
	if !member {
		return "", errNotAMember
	}
	clip := gameClipWithID(crewClipsWithID(ctx, nk, req.CrewID, req.ClipID), req.ClipID)
	if clip == nil {
		return "", errClipNotFound
	}
	if !clipShareReady() {
		return "", rpcFail(logger, errMediaOff, "clip_unshare: the clips bucket is not configured")
	}
	answer := func(state string) (string, error) {
		out, _ := json.Marshal(map[string]interface{}{"success": true, "state": state})
		return string(out), nil
	}
	if clip.ShareID == "" {
		if clip.ShareBlocked {
			return answer(clipShareBlocked)
		}
		return answer(clipShareOff)
	}
	rec, _, err := readClipShare(ctx, nk, clip.ShareID)
	if err != nil {
		return "", rpcFail(logger, errInternal, "clip_unshare: record read: %v", err)
	}
	if rec == nil {
		// A link with no record cannot be served. The clip loses it.
		rec = &ClipShare{ShareID: clip.ShareID, CrewID: req.CrewID, ClipID: req.ClipID, ClipperID: clip.ActorID,
			SharedBy: clip.SharedBy, InClip: clip.Participants}
	}
	state, reason := clipShareOff, clipShareEndStopped
	switch clipShareRoleOf(*rec, userID, crewState) {
	case clipShareRoleSharer:
	case clipShareRoleInClip:
		state, reason = clipShareBlocked, clipShareEndTakedown
	default:
		return "", errClipUnshareNotAllowed
	}
	ended, err := endClipShare(ctx, logger, nk, clip.ShareID, state, reason, userID)
	if err != nil {
		return "", rpcFail(logger, errInternal, "clip_unshare: %v", err)
	}
	if ended == nil {
		// No record: clear the clip here.
		find := func(clips []StoredClip) *StoredClip { return gameClipWithID(clips, req.ClipID) }
		if err := updateStoredClip(ctx, nk, req.CrewID, req.ClipID, find, func(c *StoredClip) {
			c.ShareID, c.SharedBy, c.SharedByName, c.SharedAt = "", "", "", 0
			c.ShareBlocked = c.ShareBlocked || state == clipShareBlocked
		}); err != nil {
			return "", rpcFail(logger, errInternal, "clip_unshare: clip update: %v", err)
		}
		PushFeedChanged(ctx, logger, nk, req.CrewID, "clip_share")
	}
	if ended != nil {
		// What the record holds: a takedown that came first stays.
		state = ended.State
	}
	logger.Info("clip_unshare: crew=%s clip=%s share=%s by=%s state=%s", req.CrewID, req.ClipID, clip.ShareID, userID, state)
	return answer(state)
}

// ---------------------------------------------------------------------------
// RPC: clip_share_used
// ---------------------------------------------------------------------------

// ClipShareUsedRPC counts one press of a share target, for the funnel. It
// names no person: the count is per client and target.
func ClipShareUsedRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, _ := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if userID == "" {
		return "", errNoSession
	}
	var req struct {
		ShareID string `json:"share_id"`
		Target  string `json:"target"`
		Client  string `json:"client"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || !validClipShareID(req.ShareID) ||
		!clipShareTargets[req.Target] || !clipShareClients[req.Client] {
		return "", rpcFail(logger, errBadRequest, "clip_share_used: share_id, target and client required")
	}
	rec, _, err := readClipShare(ctx, nk, req.ShareID)
	if err != nil {
		return "", rpcFail(logger, errInternal, "clip_share_used: record read: %v", err)
	}
	if rec == nil {
		return "", errClipShareGone
	}
	if !isCrewMember(ctx, nk, rec.CrewID, userID) {
		return "", errNotAMember
	}
	if _, err := updateClipShare(ctx, nk, req.ShareID, func(r *ClipShare) bool {
		if r.Used == nil {
			r.Used = map[string]int{}
		}
		r.Used[req.Client+":"+req.Target]++
		return true
	}); err != nil {
		return "", rpcFail(logger, errInternal, "clip_share_used: %v", err)
	}
	return `{"success":true}`, nil
}

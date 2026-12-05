package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The calls of the site for a shared clip (clip_share.go), and what the
// delete of a crew and of an account do with the shares. The two RPCs are
// server-to-server only: the page function of the site calls them, never a
// browser and never a client.

// mediaReportKindClip is the kind of a report of a shared clip in
// media_reports. Name holds the share id, URL the address of the copy.
const mediaReportKindClip = "clip"

// clipSharePublicURL is the public address of an object of the clips bucket.
// A var, so a test has addresses without a bucket.
var clipSharePublicURL = S3PublicURL

// liveClipShare reads the share of a request. Every miss is the same answer:
// a wrong id, an id that never was a share, a share that ended.
func liveClipShare(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, rpc, payload string) (*ClipShare, error) {
	var req struct {
		ShareID string `json:"share_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || !validClipShareID(req.ShareID) {
		return nil, errClipShareGone
	}
	rec, _, err := readClipShare(ctx, nk, req.ShareID)
	if err != nil {
		return nil, rpcFail(logger, errInternal, "%s: record read: %v", rpc, err)
	}
	if rec == nil || rec.State != clipShareLive {
		return nil, errClipShareGone
	}
	return rec, nil
}

// ClipSharePage is the resolve_clip_share answer: what the public page of a
// shared clip shows. It has no user id, no crew id and no list of who is in
// the clip, on purpose: a browser reads everything the page function gets.
type ClipSharePage struct {
	ClipperName     string  `json:"clipper_name"`
	CrewName        string  `json:"crew_name"`
	Game            string  `json:"game"`
	DurationSeconds float64 `json:"duration_seconds"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	MediaURL        string  `json:"media_url"`
	PosterURL       string  `json:"poster_url"`
	Ts              int64   `json:"ts"`
}

// ResolveClipShareRPC returns the page data of a live share.
func ResolveClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "resolve_clip_share"); err != nil {
		return "", err
	}
	rec, err := liveClipShare(ctx, logger, nk, "resolve_clip_share", payload)
	if err != nil {
		return "", err
	}
	posterKey, videoKey := clipShareKeys(rec.ShareID)
	page := ClipSharePage{
		Game: rec.Game, DurationSeconds: rec.DurationSeconds, Width: rec.Width, Height: rec.Height,
		MediaURL: clipSharePublicURL(videoKey), Ts: rec.ClipTs,
	}
	if rec.HasPoster {
		page.PosterURL = clipSharePublicURL(posterKey)
	}
	if rec.ClipperID != "" {
		page.ClipperName = resolveUsername(ctx, nk, rec.ClipperID)
	}
	if groups, err := nk.GroupsGetId(ctx, []string{rec.CrewID}); err == nil && len(groups) > 0 {
		page.CrewName = groups[0].GetName()
	}
	out, _ := json.Marshal(page)
	return string(out), nil
}

// ReportClipShareRPC records a report of a shared clip from its page. The
// crew keeps at most one open report for a share: a second report of the
// same link adds nothing.
func ReportClipShareRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "report_clip_share"); err != nil {
		return "", err
	}
	rec, err := liveClipShare(ctx, logger, nk, "report_clip_share", payload)
	if err != nil {
		return "", err
	}
	all, err := listMediaReports(ctx, nk)
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_clip_share: reports read: %v", err)
	}
	for _, r := range all {
		if r.Kind == mediaReportKindClip && r.Name == rec.ShareID && r.Status == "" {
			return `{"success":true}`, nil
		}
	}
	id, err := newMediaID()
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_clip_share: report id: %v", err)
	}
	_, videoKey := clipShareKeys(rec.ShareID)
	data, _ := json.Marshal(MediaReport{
		CrewID: rec.CrewID, Kind: mediaReportKindClip, Name: rec.ShareID,
		URL: clipSharePublicURL(videoKey), Ts: time.Now().UnixMilli(),
	})
	if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection: MediaReportsCollection, Key: id, UserID: SystemUserID,
		Value: string(data), PermissionRead: 0, PermissionWrite: 0,
	}}); err != nil {
		return "", rpcFail(logger, errInternal, "report_clip_share: %v", err)
	}
	logger.Info("media report %s: crew %s clip share %s", id, rec.CrewID, rec.ShareID)
	return `{"success":true}`, nil
}

// clipShareIsLive reports whether a share id names a live share.
func clipShareIsLive(ctx context.Context, nk runtime.NakamaModule, shareID string) bool {
	rec, _, err := readClipShare(ctx, nk, shareID)
	return err == nil && rec != nil && rec.State == clipShareLive
}

// ---------------------------------------------------------------------------
// The delete of a crew
// ---------------------------------------------------------------------------

// purgeCrewClipShares removes every share of a deleted crew: the copies, the
// records, then the index. The copies are not under the prefix of the crew,
// so purgeCrewMedia does not find them. The index goes last and only when
// the rest is gone, so a run that fails finds the shares again.
func purgeCrewClipShares(ctx context.Context, nk runtime.NakamaModule, res *crewPurgeResult, crewID string) {
	idx, version, err := readClipShareIndex(ctx, nk, crewID)
	if err != nil {
		res.fail("clip shares: index read: %v", err)
		return
	}
	if version == "" && len(idx.ShareIDs) == 0 {
		return
	}
	failed := false
	for _, id := range idx.ShareIDs {
		if !validClipShareID(id) {
			continue
		}
		rec, _, err := readClipShare(ctx, nk, id)
		if err != nil {
			res.fail("clip share %s: read: %v", id, err)
			failed = true
			continue
		}
		if rec == nil {
			continue
		}
		if rec.CrewID != crewID {
			// The index of a crew never deletes the share of another one.
			res.fail("clip share %s: not a share of this crew", id)
			failed = true
			continue
		}
		// Also for a share that ended: a delete of its copies can have
		// failed then.
		if !clipShareReady() {
			res.MediaSkipped = append(res.MediaSkipped, "clip shares: not configured")
			failed = true
			continue
		}
		posterKey, videoKey := clipShareKeys(id)
		if err := clipShareDelete(ctx, []string{posterKey, videoKey}); err != nil {
			res.fail("clip share %s: copies: %v", id, err)
			failed = true
			continue
		}
		if rec.State == clipShareLive {
			res.MediaDeleted += 2
		}
		if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{{Collection: ClipSharesCollection, Key: id, UserID: SystemUserID}}); err != nil {
			res.fail("clip share %s: record: %v", id, err)
			failed = true
			continue
		}
		res.DocsDeleted++
	}
	if failed {
		return
	}
	if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{{Collection: ClipShareIndexCollection, Key: crewID, UserID: SystemUserID}}); err != nil {
		res.fail("clip shares: index: %v", err)
		return
	}
	res.DocsDeleted++
}

// ---------------------------------------------------------------------------
// The delete of an account
// ---------------------------------------------------------------------------

// scrubClipShares applies the delete of an account to the shares of one crew.
//
//   - A live share of a clip the user clipped or is in ends, for good: the
//     user can no longer take it down. The copies are deleted.
//   - Every record loses the id of the user. A share the user only made
//     stays, with no sharer.
//
// It can run again: a second run finds nothing to change.
func scrubClipShares(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID, userID string) error {
	if userID == "" {
		return nil
	}
	idx, _, err := readClipShareIndex(ctx, nk, crewID)
	if err != nil {
		return err
	}
	for _, id := range idx.ShareIDs {
		rec, _, err := readClipShare(ctx, nk, id)
		if err != nil {
			return err
		}
		if rec == nil || rec.CrewID != crewID {
			continue
		}
		inClip := rec.ClipperID == userID
		for _, m := range rec.InClip {
			inClip = inClip || m == userID
		}
		if inClip && rec.State == clipShareLive {
			if _, err := endClipShare(ctx, logger, nk, id, clipShareBlocked, clipShareEndAccount, ""); err != nil {
				return err
			}
		}
		if _, err := updateClipShare(ctx, nk, id, func(r *ClipShare) bool {
			changed := false
			for _, f := range []*string{&r.ClipperID, &r.SharedBy, &r.EndedBy} {
				if *f == userID {
					*f, changed = "", true
				}
			}
			kept := make([]string, 0, len(r.InClip))
			for _, m := range r.InClip {
				if m != userID {
					kept = append(kept, m)
				}
			}
			if len(kept) != len(r.InClip) {
				changed = true
				// A roster that held only the user must not turn into "no
				// roster", which would let every member end the share.
				// The share ended above, so the list only keeps who is left.
				r.InClip = kept
			}
			return changed
		}); err != nil {
			return err
		}
	}
	return nil
}

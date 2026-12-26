package main

// The actions of the operator on the reports from the apps
// (specs/features/MODERATION.md section 6). Server to server only, as the
// other admin RPCs (spec 04 section 4). A banner, an emoji and a clip share
// keep admin_media_takedown (admin_media_reports.go).
//
// admin_report_action {report_id, action, reason, actor}:
//
//   - remove_message: deletes the reported message, its images and its
//     reactions (kind message).
//   - delete_clip: deletes the reported clip from the crew, its media and
//     its share (kind crew_clip).
//   - clear_avatar: deletes the avatar of the reported person (kind user) or
//     of the reported crew (kind crew).
//   - rename_crew: gives the reported crew its id as name (kind crew).
//   - ban_user: bans the account of the reported person, of the sender of a
//     reported message or of the clipper of a reported clip (Nakama ban: no
//     sign-in, the sessions end).
//
// Each action closes the report and every other open report of the same
// target with the status taken_down. admin_unban_user lifts a ban.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The actions of admin_report_action, with the report kinds each one takes.
var reportActionKinds = map[string]map[string]bool{
	"remove_message": {reportKindMessage: true},
	"delete_clip":    {reportKindCrewClip: true},
	"clear_avatar":   {reportKindUser: true, reportKindCrew: true},
	"rename_crew":    {reportKindCrew: true},
	"ban_user":       {reportKindUser: true, reportKindMessage: true, reportKindCrewClip: true, reportKindBlock: true},
}

// clipMediaDelete deletes the video and the poster of a game clip. A var so
// a test sees the keys.
var clipMediaDelete = func(ctx context.Context, crewID, clipID string) error {
	if !validGameClipID(crewID) || !validGameClipID(clipID) {
		return nil
	}
	clips, _ := mediaOrphanBuckets()
	if clips.client == nil || clips.bucket == "" {
		return nil
	}
	poster, video := gameClipKeys(crewID, clipID)
	for _, key := range []string{video, poster} {
		if err := deleteObject(ctx, clips.client, clips.bucket, key); err != nil {
			return err
		}
	}
	return nil
}

// AdminReportActionRequest is the request of admin_report_action.
type AdminReportActionRequest struct {
	AdminMediaReportActionRequest
	Action string `json:"action"`
}

// closeReportsOfTarget sets status on the report id and on every other open
// report of the same target (reportTarget). It returns how many it closed.
func closeReportsOfTarget(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, id string, target MediaReport, status, action string, req AdminMediaReportActionRequest) int {
	ids := []string{id}
	if all, err := listMediaReports(ctx, nk); err == nil {
		for _, r := range all {
			if r.ID != id && r.Status == "" && r.Kind == target.Kind && r.Target != "" && r.Target == target.Target {
				ids = append(ids, r.ID)
			}
		}
	}
	now := time.Now().UnixMilli()
	closed := 0
	for _, rid := range ids {
		r, version, err := readMediaReport(ctx, nk, rid)
		if err != nil || r == nil || r.Status != "" {
			continue
		}
		r.Status, r.Reason, r.Actor, r.DoneMs, r.Action = status, req.Reason, req.Actor, now, action
		data, _ := json.Marshal(r)
		if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
			Collection: MediaReportsCollection, Key: rid, UserID: SystemUserID,
			Value: string(data), Version: version, PermissionRead: 0, PermissionWrite: 0,
		}}); err != nil {
			logger.Warn("report %s: close failed: %v", rid, err)
			continue
		}
		closed++
	}
	return closed
}

// AdminReportActionRPC runs one action on a report from the apps.
func AdminReportActionRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_report_action"); err != nil {
		return "", err
	}
	var req AdminReportActionRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	base, err := parseMediaReportAction(payload)
	if err != nil {
		return "", err
	}
	kinds, ok := reportActionKinds[req.Action]
	if !ok {
		return "", runtime.NewError("unknown action", 3)
	}
	r, _, err := readMediaReport(ctx, nk, base.ReportID)
	if err != nil {
		logger.Error("admin_report_action: %v", err)
		return "", runtime.NewError("report read failed", 13)
	}
	if r == nil {
		return "", runtime.NewError("no such report", 5)
	}
	if !kinds[r.Kind] {
		return "", runtime.NewError(fmt.Sprintf("action %s does not take a report of kind %s", req.Action, r.Kind), 3)
	}

	var removed bool
	switch req.Action {
	case "remove_message":
		removed, err = removeReportedMessage(ctx, logger, nk, r)
	case "delete_clip":
		removed, err = deleteCrewClip(ctx, logger, nk, r.CrewID, r.ClipID)
	case "clear_avatar":
		removed, err = clearReportedAvatar(ctx, logger, nk, r)
	case "rename_crew":
		removed, err = renameReportedCrew(ctx, logger, nk, r.CrewID)
	case "ban_user":
		if r.TargetUserID == "" {
			return "", runtime.NewError("the report names no user", 3)
		}
		err = banAccount(ctx, logger, nk, r.TargetUserID, accountBan{By: banByAdmin, Reason: base.Reason})
		removed = err == nil
	}
	if err != nil {
		logger.Error("admin_report_action: report=%s action=%s: %v", base.ReportID, req.Action, err)
		return "", runtime.NewError("action failed", 13)
	}
	closed := closeReportsOfTarget(ctx, logger, nk, base.ReportID, *r, "taken_down", req.Action, base)
	logger.Info("admin_report_action: report=%s crew=%s kind=%s action=%s removed=%v closed=%d actor=%s",
		base.ReportID, r.CrewID, r.Kind, req.Action, removed, closed, base.Actor)
	out, _ := json.Marshal(map[string]interface{}{"removed": removed, "closed": closed})
	return string(out), nil
}

// removeReportedMessage deletes the message of a report, its chat images and
// its reactions. A message that is gone already removes nothing.
func removeReportedMessage(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, r *MediaReport) (bool, error) {
	reader := crewMessages()
	if reader == nil {
		return false, fmt.Errorf("no database handle")
	}
	msg, err := reader.CrewMessage(ctx, r.CrewID, r.MessageID)
	if err != nil {
		return false, err
	}
	if msg == nil {
		return false, nil
	}
	channelID, err := nk.ChannelIdBuild(ctx, "", r.CrewID, runtime.Group)
	if err != nil {
		return false, err
	}
	// The remove sends the remove event to the members in the channel, so
	// the apps take the message away at once.
	if _, err := nk.ChannelMessageRemove(ctx, channelID, r.MessageID, msg.SenderID, msg.Username, true); err != nil {
		return false, err
	}
	var env messageEnvelope
	if json.Unmarshal([]byte(msg.Content), &env) == nil && len(env.Images) > 0 {
		base := strings.TrimRight(ChatPublicBase(), "/") + "/"
		var keys []string
		for _, img := range env.Images {
			key := strings.TrimPrefix(img.URL, base)
			if _, _, _, ok := parseChatImageKey(key); ok && key != img.URL {
				keys = append(keys, key)
			}
		}
		if len(keys) > 0 {
			if err := mediaDelete(ctx, keys); err != nil {
				logger.Warn("remove message %s: image delete: %v", r.MessageID, err)
			}
		}
	}
	if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{
		{Collection: ChatReactionsCollection, Key: r.MessageID, UserID: SystemUserID},
	}); err != nil {
		logger.Warn("remove message %s: reactions delete: %v", r.MessageID, err)
	}
	return true, nil
}

// deleteCrewClip deletes a clip from a crew: its share ends, its row and its
// entry of the clips document go, and its media is deleted. A recap that
// counted the clip keeps the count. A clip that is gone already removes
// nothing.
func deleteCrewClip(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID, clipID string) (bool, error) {
	clips := crewClipsWithID(ctx, nk, crewID, clipID)
	if len(clips) == 0 {
		return false, nil
	}
	for _, c := range clips {
		if c.ShareID == "" {
			continue
		}
		if _, err := endClipShare(ctx, logger, nk, c.ShareID, clipShareBlocked, clipShareEndReported, ""); err != nil {
			return false, fmt.Errorf("share %s: %w", c.ShareID, err)
		}
	}
	truth := historyTruthStore(ctx, nk)
	err := ledgerWriteOrdered(truth, "clip_delete", crewID, clipID,
		func(store ledgerStore) error {
			rows := clips
			if truth != nil {
				// The store is the truth: read the rows from it.
				stored, err := store.ByRef(ctx, crewID, ledgerTypeClip, clipID)
				if err != nil {
					return err
				}
				rows = clipsFromRows(stored)
			}
			for _, c := range rows {
				if id := clipRowIDOf(c); id != "" {
					// Delete remembers the id: no reconcile brings it back.
					if err := store.Delete(ctx, crewID, id); err != nil {
						return err
					}
				}
			}
			return nil
		},
		func() error { return removeClipFromDoc(ctx, nk, crewID, clipID) })
	if err != nil {
		return false, err
	}
	if err := clipMediaDelete(ctx, crewID, clipID); err != nil {
		logger.Warn("delete clip %s of crew %s: media delete: %v", clipID, crewID, err)
	}
	PushFeedChanged(ctx, logger, nk, crewID, "clip")
	return true, nil
}

// removeClipFromDoc removes every clip with the clip id from the clips
// document of the crew, with the version retry of the other writers.
func removeClipFromDoc(ctx context.Context, nk runtime.NakamaModule, crewID, clipID string) error {
	for attempt := 0; attempt < 3; attempt++ {
		doc, version := readClipsDoc(ctx, nk, crewID)
		kept := doc.Clips[:0:0]
		for _, c := range doc.Clips {
			if c.ClipID != clipID {
				kept = append(kept, c)
			}
		}
		if len(kept) == len(doc.Clips) {
			return nil
		}
		doc.Clips = kept
		doc.UpdatedAt = time.Now().UnixMilli()
		if err := writeClipsDoc(ctx, nk, crewID, doc, version); err == nil {
			return nil
		}
		jitter, _ := rand.Int(rand.Reader, big.NewInt(50))
		time.Sleep(time.Duration(50*(attempt+1)+int(jitter.Int64())) * time.Millisecond)
	}
	return fmt.Errorf("crew_clips write failed after 3 retries for crew %s", crewID)
}

// clearReportedAvatar deletes the avatar object of the reported person or
// crew. The apps then draw the default avatar.
func clearReportedAvatar(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, r *MediaReport) (bool, error) {
	del := &runtime.StorageDelete{Collection: UserAvatarCollection, Key: UserAvatarKey, UserID: r.TargetUserID}
	if r.Kind == reportKindCrew {
		del = &runtime.StorageDelete{Collection: CrewAvatarCollection, Key: r.CrewID, UserID: SystemUserID}
	}
	if del.UserID == "" {
		return false, fmt.Errorf("the report names no user")
	}
	if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{del}); err != nil {
		return false, err
	}
	if r.Kind == reportKindCrew {
		InvalidateCrewState(r.CrewID)
		pushCrewGiftsChanged(ctx, logger, nk, r.CrewID, "avatar")
	}
	return true, nil
}

// renameReportedCrew gives the crew its id as name. The id is unique, so the
// name is free. The owner can pick a new name later.
func renameReportedCrew(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string) (bool, error) {
	groups, err := nk.GroupsGetId(ctx, []string{crewID})
	if err != nil {
		return false, err
	}
	if len(groups) == 0 {
		return false, nil
	}
	g := groups[0]
	if err := nk.GroupUpdate(ctx, crewID, "", crewID, "", "", "", "", g.GetOpen().GetValue(), nil, 0); err != nil {
		return false, err
	}
	InvalidateCrewState(crewID)
	pushCrewGiftsChanged(ctx, logger, nk, crewID, "name")
	return true, nil
}

// AdminUnbanUserRPC lifts the account ban of ban_user. Request {user_id,
// reason, actor}.
func AdminUnbanUserRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_unban_user"); err != nil {
		return "", err
	}
	var req struct {
		UserID string `json:"user_id"`
		Reason string `json:"reason"`
		Actor  string `json:"actor"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	if !reportID(req.UserID) || strings.TrimSpace(req.Reason) == "" || strings.TrimSpace(req.Actor) == "" {
		return "", runtime.NewError("user_id, reason and actor required", 3)
	}
	if err := nk.UsersUnbanId(ctx, []string{req.UserID}); err != nil {
		logger.Error("admin_unban_user: %v", err)
		return "", runtime.NewError("unban failed", 13)
	}
	// A record that stays says nothing: only a banned account shows it.
	if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{{Collection: accountBansCollection, Key: accountBanKey, UserID: req.UserID}}); err != nil {
		logger.Warn("admin_unban_user: user=%s: the record of the ban is not deleted: %v", req.UserID, err)
	}
	logger.Info("admin_unban_user: user=%s actor=%s", req.UserID, strings.TrimSpace(req.Actor))
	return `{"success":true}`, nil
}

// openReportCount counts the open reports: the reports with no status.
func openReportCount(ctx context.Context, db *sql.DB) (int, error) {
	var n int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM storage WHERE collection = $1 AND user_id = $2::UUID AND NOT (value ? 'status')`,
		MediaReportsCollection, SystemUserID,
	).Scan(&n)
	return n, err
}

// reportedMessageLive reports whether the message of a report is still in
// the chat.
func reportedMessageLive(ctx context.Context, r MediaReport) bool {
	reader := crewMessages()
	if reader == nil || !builtinUUID.MatchString(r.CrewID) || !builtinUUID.MatchString(r.MessageID) {
		return false
	}
	msg, err := reader.CrewMessage(ctx, r.CrewID, r.MessageID)
	return err == nil && msg != nil
}

// AdminReportEvidenceRPC returns the copy of the avatar of a report
// (has_evidence). Request {report_id}. Response {"avatar": {...}}, the
// avatar object as storage held it: format and data.
func AdminReportEvidenceRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "admin_report_evidence"); err != nil {
		return "", err
	}
	var req struct {
		ReportID string `json:"report_id"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || req.ReportID == "" {
		return "", runtime.NewError("report_id required", 3)
	}
	ev := readStorageValue(ctx, nk, ReportEvidenceCollection, req.ReportID, SystemUserID)
	if ev == nil {
		return "", runtime.NewError("no evidence", 5)
	}
	return string(ev), nil
}

package main

// Reports from the apps (specs/features/MODERATION.md section 2). A member
// reports a person, a chat message, a clip or the crew. The server copies the
// evidence when the report is made, so a later edit or delete does not lose
// it. The report goes to media_reports, next to the reports of a banner, an
// emoji and a shared clip, for the Reports page of the operator
// (admin_media_reports.go).

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The kinds that report_content writes. The kinds banner, emoji and clip (a
// clip share) are older (crew_gifts.go, clip_share_site.go).
const (
	reportKindUser     = "user"
	reportKindMessage  = "message"
	reportKindCrewClip = "crew_clip" // a clip of the crew feed, not a share
	reportKindCrew     = "crew"
	reportKindBlock    = "block" // written by block_user (moderation_blocks.go)
)

// reportReasons are the reasons a member can pick.
var reportReasons = map[string]bool{
	"spam": true, "harassment": true, "sexual": true, "violence": true, "hate": true, "other": true,
}

const (
	// reportNoteMaxRunes bounds the optional note of the reporter.
	reportNoteMaxRunes = 500
	// reportExcerptMaxRunes bounds the copied text. A chat message has 2000
	// characters at most (chat_validation.go), so a message is copied whole.
	reportExcerptMaxRunes = 2000
	// reportRateLimit is the most reports one member makes in reportRateWindow.
	reportRateLimit  = 20
	reportRateWindow = time.Hour
	// ReportEvidenceCollection holds the copy of an avatar for a report of a
	// person or a crew: media_report_evidence/{report_id}, system owned.
	ReportEvidenceCollection = "media_report_evidence"
)

// reportNow is the clock of the reports. Tests change it.
var reportNow = time.Now

// ReportContentRequest is the request of report_content.
type ReportContentRequest struct {
	CrewID       string `json:"crew_id"`
	Kind         string `json:"kind"` // user | message | clip | crew
	Reason       string `json:"reason"`
	TargetUserID string `json:"target_user_id,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	ClipID       string `json:"clip_id,omitempty"`
	// Media names one image of the crew for kind crew: banner or emoji. Empty
	// reports the crew itself (its name and its avatar).
	Media string `json:"media,omitempty"`
	Emoji string `json:"emoji,omitempty"`
	Note  string `json:"note,omitempty"`
}

// reportEvidence is media_report_evidence/{report_id}: the copy of an
// avatar object, as Nakama storage held it when the report was made.
type reportEvidence struct {
	Avatar json.RawMessage `json:"avatar,omitempty"`
}

// chatMessageRecord is one row of the message table of Nakama.
type chatMessageRecord struct {
	SenderID string
	Username string
	Content  string
	Created  time.Time
}

// crewMessageReader reads one chat message of a crew. The runtime of Nakama
// has no call that reads a message by id.
type crewMessageReader interface {
	CrewMessage(ctx context.Context, crewID, messageID string) (*chatMessageRecord, error)
}

// crewMessages returns the message table of this install, or nil when the
// module has no database handle. A var so a test gives a fake.
var crewMessages = func() crewMessageReader {
	if globalDb == nil {
		return nil
	}
	return sqlCrewMessages{db: globalDb}
}

type sqlCrewMessages struct {
	db *sql.DB
}

// CrewMessage returns the message, or nil when the group channel of the crew
// has no message with this id. The stream mode and the crew id are in the
// statement: an id of another channel finds nothing.
func (s sqlCrewMessages) CrewMessage(ctx context.Context, crewID, messageID string) (*chatMessageRecord, error) {
	var r chatMessageRecord
	var content []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT sender_id, username, content, create_time FROM message
		 WHERE id = $1::UUID AND stream_mode = $2 AND stream_subject = $3::UUID`,
		messageID, chatStreamModeGroup, crewID,
	).Scan(&r.SenderID, &r.Username, &content, &r.Created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Content = string(content)
	return &r, nil
}

// parseReportContent checks the request and returns it cleaned.
func parseReportContent(payload string) (ReportContentRequest, bool) {
	var req ReportContentRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return req, false
	}
	req.Note = strings.TrimSpace(req.Note)
	if !utf8.ValidString(req.Note) {
		return req, false
	}
	req.Note = truncateRunes(req.Note, reportNoteMaxRunes)
	if !reportID(req.CrewID) || !reportReasons[req.Reason] {
		return req, false
	}
	switch req.Kind {
	case reportKindUser:
		return req, reportID(req.TargetUserID)
	case reportKindMessage:
		// The message read casts both ids to UUID.
		return req, builtinUUID.MatchString(req.CrewID) && builtinUUID.MatchString(req.MessageID)
	case "clip":
		return req, reportID(req.ClipID)
	case reportKindCrew:
		switch req.Media {
		case "", "banner":
			return req, true
		case "emoji":
			return req, req.Emoji != "" && len(req.Emoji) <= 64
		}
	}
	return req, false
}

// reportID reports whether an id of a request has a sane length.
func reportID(id string) bool {
	return id != "" && len(id) <= 128
}

// reportTarget is the dedupe key of a report: one open report per reporter
// and target.
func reportTarget(r MediaReport) string {
	switch r.Kind {
	case reportKindUser, reportKindBlock:
		return r.Kind + ":" + r.TargetUserID
	case reportKindMessage:
		return "message:" + r.MessageID
	case reportKindCrewClip:
		return "crew_clip:" + r.CrewID + "/" + r.ClipID
	case reportKindCrew:
		return "crew:" + r.CrewID
	case "banner":
		return "banner:" + r.CrewID + "/" + r.URL
	case "emoji":
		return "emoji:" + r.CrewID + "/" + r.Name + "/" + r.URL
	}
	return r.Kind + ":" + r.CrewID
}

// reportGate decides from the reports of the install whether the reporter may
// make a report of target now. It returns the id of an open report of the
// same reporter and target (a dedupe), or limited when the reporter made
// reportRateLimit reports in the window.
func reportGate(all []AdminMediaReport, reporterID, target string, nowMs int64) (openID string, limited bool) {
	recent := 0
	for _, r := range all {
		if r.ReporterID != reporterID {
			continue
		}
		if r.Status == "" && r.Target == target {
			return r.ID, false
		}
		if nowMs-r.Ts < reportRateWindow.Milliseconds() {
			recent++
		}
	}
	return "", recent >= reportRateLimit
}

// writeMediaReport stores a new report and, when evidence is set, its
// evidence object. It returns the report id.
func writeMediaReport(ctx context.Context, nk runtime.NakamaModule, r MediaReport, evidence *reportEvidence) (string, error) {
	id, err := newMediaID()
	if err != nil {
		return "", err
	}
	r.HasEvidence = evidence != nil
	data, _ := json.Marshal(r)
	writes := []*runtime.StorageWrite{{
		Collection: MediaReportsCollection, Key: id, UserID: SystemUserID,
		Value: string(data), PermissionRead: 0, PermissionWrite: 0,
	}}
	if evidence != nil {
		ev, _ := json.Marshal(evidence)
		writes = append(writes, &runtime.StorageWrite{
			Collection: ReportEvidenceCollection, Key: id, UserID: SystemUserID,
			Value: string(ev), PermissionRead: 0, PermissionWrite: 0,
		})
	}
	if _, err := nk.StorageWrite(ctx, writes); err != nil {
		return "", err
	}
	return id, nil
}

// readStorageValue returns the value of one storage object, or nil.
func readStorageValue(ctx context.Context, nk runtime.NakamaModule, collection, key, userID string) json.RawMessage {
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{{Collection: collection, Key: key, UserID: userID}})
	if err != nil || len(objects) == 0 || objects[0].GetValue() == "" {
		return nil
	}
	return json.RawMessage(objects[0].GetValue())
}

// snapshotReport fills the evidence of a report from the request. It returns
// errReportTargetNotFound when the target is not in the crew.
func snapshotReport(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, req ReportContentRequest, r *MediaReport) (*reportEvidence, error) {
	switch req.Kind {
	case reportKindUser:
		users, err := nk.UsersGetId(ctx, []string{req.TargetUserID}, nil)
		if err != nil {
			return nil, rpcFail(logger, errInternal, "report_content: user read: %v", err)
		}
		if len(users) == 0 {
			return nil, errReportTargetNotFound
		}
		u := users[0]
		r.Kind, r.TargetUserID = reportKindUser, u.GetId()
		r.Excerpt = truncateRunes(displayNameOrUsername(u.GetDisplayName(), u.GetUsername()), reportExcerptMaxRunes)
		r.URL = u.GetAvatarUrl()
		if avatar := readStorageValue(ctx, nk, UserAvatarCollection, UserAvatarKey, u.GetId()); avatar != nil {
			return &reportEvidence{Avatar: avatar}, nil
		}
		return nil, nil

	case reportKindMessage:
		reader := crewMessages()
		if reader == nil {
			return nil, rpcFail(logger, errInternal, "report_content: no database handle")
		}
		msg, err := reader.CrewMessage(ctx, req.CrewID, req.MessageID)
		if err != nil {
			return nil, rpcFail(logger, errInternal, "report_content: message read: %v", err)
		}
		if msg == nil {
			return nil, errReportTargetNotFound
		}
		r.Kind, r.MessageID, r.TargetUserID = reportKindMessage, req.MessageID, msg.SenderID
		var env messageEnvelope
		if json.Unmarshal([]byte(msg.Content), &env) == nil {
			r.Excerpt = truncateRunes(env.Body, reportExcerptMaxRunes)
			for _, img := range env.Images {
				r.Images = append(r.Images, img.URL)
			}
			if u, ok := env.Gif["url"].(string); ok {
				r.URL = u
			}
		}
		return nil, nil

	case "clip":
		clips := crewClipsWithID(ctx, nk, req.CrewID, req.ClipID)
		if len(clips) == 0 {
			return nil, errReportTargetNotFound
		}
		c := clips[0]
		r.Kind, r.ClipID, r.TargetUserID = reportKindCrewClip, c.ClipID, c.ActorID
		r.URL = c.MediaURL
		if c.PosterURL != "" {
			r.Images = []string{c.PosterURL}
		}
		r.Excerpt = strings.TrimSpace(c.ClipType + " " + c.Game)
		return nil, nil

	case reportKindCrew:
		switch req.Media {
		case "banner":
			p, _ := readCrewProfile(ctx, nk, req.CrewID)
			if p == nil || p.Banner == nil || p.Banner.Kind != "upload" {
				return nil, errReportTargetNotFound
			}
			r.Kind, r.URL = "banner", p.Banner.URL
			return nil, nil
		case "emoji":
			d, _ := readCrewEmoji(ctx, nk, req.CrewID)
			name := strings.ToLower(req.Emoji)
			if d != nil {
				for _, e := range d.Emoji {
					if e.Name == name {
						r.Kind, r.Name, r.URL = "emoji", e.Name, e.URL
						return nil, nil
					}
				}
			}
			return nil, errReportTargetNotFound
		}
		groups, err := nk.GroupsGetId(ctx, []string{req.CrewID})
		if err != nil {
			return nil, rpcFail(logger, errInternal, "report_content: crew read: %v", err)
		}
		if len(groups) == 0 {
			return nil, errReportTargetNotFound
		}
		r.Kind = reportKindCrew
		r.Excerpt = groups[0].GetName()
		r.URL = groups[0].GetAvatarUrl()
		if avatar := readStorageValue(ctx, nk, CrewAvatarCollection, req.CrewID, SystemUserID); avatar != nil {
			return &reportEvidence{Avatar: avatar}, nil
		}
		return nil, nil
	}
	return nil, errBadRequest
}

// displayNameOrUsername is the name a member sees.
func displayNameOrUsername(display, username string) string {
	if display != "" {
		return display
	}
	return username
}

// ReportContentRPC records a report of a member. The reporter must be a
// member of the crew. One open report per reporter and target: a second one
// answers success and stores nothing. At most reportRateLimit reports per
// reporter per hour.
func ReportContentRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || userID == "" {
		return "", errNoSession
	}
	req, ok := parseReportContent(payload)
	if !ok {
		return "", rpcFail(logger, errBadRequest, "report_content: bad request from %s", userID)
	}
	if req.Kind == reportKindUser && req.TargetUserID == userID {
		return "", rpcFail(logger, errBadRequest, "report_content: %s reported themself", userID)
	}
	if !isCrewMember(ctx, nk, req.CrewID, userID) {
		return "", errNotAMember
	}

	r := MediaReport{
		CrewID: req.CrewID, ReporterID: userID, ReportReason: req.Reason,
		Note: req.Note, Ts: reportNow().UnixMilli(),
	}
	evidence, err := snapshotReport(ctx, logger, nk, req, &r)
	if err != nil {
		return "", err
	}
	r.Target = reportTarget(r)

	all, err := listMediaReports(ctx, nk)
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_content: reports read: %v", err)
	}
	openID, limited := reportGate(all, userID, r.Target, r.Ts)
	if openID != "" {
		logger.Info("report_content: %s already has open report %s", userID, openID)
		out, _ := json.Marshal(map[string]interface{}{"success": true, "report_id": openID})
		return string(out), nil
	}
	if limited {
		return "", rpcFail(logger, errReportRateLimited, "report_content: %s made %d reports in the window", userID, reportRateLimit)
	}

	id, err := writeMediaReport(ctx, nk, r, evidence)
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_content: write: %v", err)
	}
	logger.Info("report %s: crew %s kind %s reason %s", id, r.CrewID, r.Kind, r.ReportReason)
	out, _ := json.Marshal(map[string]interface{}{"success": true, "report_id": id})
	return string(out), nil
}

// ReportCrewMediaRPC records a report of the crew banner or a crew emoji
// from the join page of the site (server to server, no user). A member in
// the app reports through report_content (kind crew, media banner or emoji),
// which checks the membership and the rate. One open anonymous report per
// image: a second one answers success and stores nothing.
func ReportCrewMediaRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	if err := requireServerCaller(ctx, "report_crew_media"); err != nil {
		return "", err
	}
	var req struct {
		CrewID string `json:"crew_id"`
		Kind   string `json:"kind"`
		Name   string `json:"name,omitempty"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil || !reportID(req.CrewID) {
		return "", rpcFail(logger, errBadRequest, "crew_id required")
	}
	if req.Kind != "banner" && req.Kind != "emoji" {
		return "", rpcFail(logger, errBadRequest, "report_crew_media: kind must be banner or emoji, not %q", req.Kind)
	}
	r := MediaReport{CrewID: req.CrewID, Ts: reportNow().UnixMilli()}
	if _, err := snapshotReport(ctx, logger, nk, ReportContentRequest{
		CrewID: req.CrewID, Kind: reportKindCrew, Media: req.Kind, Emoji: req.Name,
	}, &r); err != nil {
		if err == errReportTargetNotFound {
			if req.Kind == "banner" {
				return "", errBannerNotFound
			}
			return "", errEmojiNotFound
		}
		return "", err
	}
	r.Target = reportTarget(r)
	all, err := listMediaReports(ctx, nk)
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_crew_media: reports read: %v", err)
	}
	if openID, _ := reportGate(all, "", r.Target, r.Ts); openID != "" {
		return `{"success":true}`, nil
	}
	id, err := writeMediaReport(ctx, nk, r, nil)
	if err != nil {
		return "", rpcFail(logger, errInternal, "report_crew_media: %v", err)
	}
	logger.Info("media report %s: crew %s %s", id, req.CrewID, req.Kind)
	return `{"success":true}`, nil
}

// ---------------------------------------------------------------------------
// Retention
// ---------------------------------------------------------------------------

// reportRetention is how long a closed report and its evidence stay. An open
// report stays until the operator closes it.
const reportRetention = 90 * 24 * time.Hour

// reportsToSweep returns the ids of the closed reports that are older than
// the retention.
func reportsToSweep(all []AdminMediaReport, nowMs int64) []string {
	var ids []string
	for _, r := range all {
		if r.Status != "" && r.DoneMs > 0 && nowMs-r.DoneMs > reportRetention.Milliseconds() {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// sweepReports deletes the closed reports past the retention, with their
// evidence. It returns how many it deleted.
func sweepReports(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule) int {
	all, err := listMediaReports(ctx, nk)
	if err != nil {
		logger.Warn("report sweep: read failed: %v", err)
		return 0
	}
	ids := reportsToSweep(all, reportNow().UnixMilli())
	deleted := 0
	for _, id := range ids {
		if err := nk.StorageDelete(ctx, []*runtime.StorageDelete{
			{Collection: MediaReportsCollection, Key: id, UserID: SystemUserID},
			{Collection: ReportEvidenceCollection, Key: id, UserID: SystemUserID},
		}); err != nil {
			logger.Warn("report sweep: delete %s: %v", id, err)
			continue
		}
		deleted++
	}
	return deleted
}

// StartReportSweep deletes the old closed reports once a day.
func StartReportSweep(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger) {
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if n := sweepReports(ctx, logger, nk); n > 0 {
			logger.Info("report sweep: deleted %d closed reports", n)
		}
		wait = 24 * time.Hour
	}
}

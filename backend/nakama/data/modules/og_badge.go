package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The OG badge, gift 5 of the crew quests. It belongs to the user, not to a
// crew: og_badges/og under the user, system-written. Every member of a crew
// at the moment its step 5 is done gets it, once, and keeps it in every crew.

const (
	OgBadgeCollection = "og_badges"
	OgBadgeKey        = "og"
)

// OgBadge is og_badges/og of a user.
type OgBadge struct {
	// CrewID is the crew whose step 5 gave the badge, and AtMs when.
	CrewID string `json:"crew_id"`
	AtMs   int64  `json:"at_ms"`
	// Hidden: the user does not show the badge. They keep it.
	Hidden bool `json:"hidden,omitempty"`
}

// ogBadgeGrantOpen says if step 5 of a crew still gives the badge, for a
// step done at doneMs. The badge is for the first users of m3llo: the end
// rule (a date or a count) goes here. It is open until Bob sets one. A user
// owed the badge at step 5 keeps the debt after the end.
func ogBadgeGrantOpen(doneMs int64) bool {
	return true
}

// grantOgBadges gives the badge to each user in userIDs who has none. It
// reads the badges first and writes only the missing ones, so a write that
// fails is a real failure. A user who has a badge keeps the first one: the
// write only creates. It returns how many badges it wrote, and the users who
// have a badge now. A user whose write failed is not in settled.
func grantOgBadges(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string, userIDs []string, atMs int64) (granted int, settled []string) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	have := readOgBadges(ctx, nk, userIDs)
	value, _ := json.Marshal(OgBadge{CrewID: crewID, AtMs: atMs})
	var failed []string
	for _, uid := range userIDs {
		if _, ok := have[uid]; ok {
			settled = append(settled, uid)
			continue
		}
		_, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
			Collection:      OgBadgeCollection,
			Key:             OgBadgeKey,
			UserID:          uid,
			Value:           string(value),
			Version:         "*", // create only: a user who has it keeps it
			PermissionRead:  1,
			PermissionWrite: 0,
		}})
		if err != nil {
			failed = append(failed, uid)
			continue
		}
		granted++
		settled = append(settled, uid)
	}
	if len(failed) > 0 {
		// A badge written in between also makes the create fail: read again.
		now := readOgBadges(ctx, nk, failed)
		for _, uid := range failed {
			if _, ok := now[uid]; ok {
				settled = append(settled, uid)
				continue
			}
			logger.Warn("og badge: crew %s, the badge of %s is not written, it stays owed", crewID, uid)
		}
	}
	logger.Info("og badge: crew %s gave %d of %d owed members the badge", crewID, granted, len(userIDs))
	return granted, settled
}

// settleOgBadges gives the badge to the members that step 5 of the crew still
// owes it to (CrewQuests.OgOwed), and takes each user who has it now off the
// list. It is safe to run again: a user who has a badge keeps it, and a
// member who joined after step 5 is never on the list. The write that marks
// step 5 runs it, and a crew state load runs it again while the list is not
// empty.
func settleOgBadges(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string) {
	q, _ := readCrewQuests(ctx, nk, crewID)
	if q == nil || len(q.OgOwed) == 0 {
		return
	}
	atMs := time.Now().UnixMilli()
	if q.Steps.Session != nil && q.Steps.Session.DoneMs > 0 {
		atMs = q.Steps.Session.DoneMs
	}
	granted, settled := grantOgBadges(ctx, logger, nk, crewID, q.OgOwed, atMs)
	if len(settled) > 0 {
		done := make(map[string]bool, len(settled))
		for _, uid := range settled {
			done[uid] = true
		}
		questsNote(ctx, logger, nk, crewID, "og_owed", func(q *CrewQuests) bool {
			kept := q.OgOwed[:0:0]
			for _, uid := range q.OgOwed {
				if !done[uid] {
					kept = append(kept, uid)
				}
			}
			if len(kept) == len(q.OgOwed) {
				return false
			}
			q.OgOwed = kept
			return true
		})
	}
	if granted > 0 {
		InvalidateCrewState(crewID)
		pushCrewGiftsChanged(ctx, logger, nk, crewID, giftOG)
	}
}

// readOgBadges reads the badges of the users in one storage read. A user
// with no badge is not in the map.
func readOgBadges(ctx context.Context, nk runtime.NakamaModule, userIDs []string) map[string]OgBadge {
	out := map[string]OgBadge{}
	if len(userIDs) == 0 {
		return out
	}
	reads := make([]*runtime.StorageRead, 0, len(userIDs))
	for _, uid := range userIDs {
		reads = append(reads, &runtime.StorageRead{Collection: OgBadgeCollection, Key: OgBadgeKey, UserID: uid})
	}
	objects, err := nk.StorageRead(ctx, reads)
	if err != nil {
		return out
	}
	for _, o := range objects {
		var b OgBadge
		if json.Unmarshal([]byte(o.GetValue()), &b) == nil {
			out[o.GetUserId()] = b
		}
	}
	return out
}

// ogShown says if the user shows the badge to others.
func ogShown(badges map[string]OgBadge, userID string) bool {
	b, ok := badges[userID]
	return ok && !b.Hidden
}

// ogState is the user's own badge as crew state says it: "shown", "hidden",
// or "" for none.
func ogState(badges map[string]OgBadge, userID string) string {
	b, ok := badges[userID]
	switch {
	case !ok:
		return ""
	case b.Hidden:
		return "hidden"
	}
	return "shown"
}

// SetOgBadgeHiddenRPC: {hidden}. The user shows or hides their own badge.
// They keep it either way. A hidden badge is in no crew's member payload, so
// the open crews of the user load their members again.
func SetOgBadgeHiddenRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	userID, ok := ctx.Value(runtime.RUNTIME_CTX_USER_ID).(string)
	if !ok || userID == "" {
		return "", runtime.NewError("authentication required", 16)
	}
	var req struct {
		Hidden bool `json:"hidden"`
	}
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		return "", runtime.NewError("invalid request", 3)
	}
	for attempt := 0; ; attempt++ {
		objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{{Collection: OgBadgeCollection, Key: OgBadgeKey, UserID: userID}})
		if err != nil {
			return "", errInternal
		}
		if len(objects) == 0 {
			return "", runtime.NewError("no og badge", 9)
		}
		var b OgBadge
		if err := json.Unmarshal([]byte(objects[0].GetValue()), &b); err != nil {
			return "", errInternal
		}
		b.Hidden = req.Hidden
		value, _ := json.Marshal(b)
		_, err = nk.StorageWrite(ctx, []*runtime.StorageWrite{{
			Collection:      OgBadgeCollection,
			Key:             OgBadgeKey,
			UserID:          userID,
			Value:           string(value),
			Version:         objects[0].GetVersion(),
			PermissionRead:  1,
			PermissionWrite: 0,
		}})
		if err == nil {
			break
		}
		if attempt == 2 {
			logger.Warn("og badge: hide of %s failed after 3 tries: %v", userID, err)
			return "", errInternal
		}
		retryWait(attempt)
	}
	logger.Info("og badge: %s set hidden=%v", userID, req.Hidden)
	for _, crewID := range userCrewIDs(ctx, nk, userID) {
		InvalidateCrewState(crewID)
		pushCrewGiftsChanged(ctx, logger, nk, crewID, giftOG)
	}
	out, _ := json.Marshal(map[string]bool{"hidden": req.Hidden})
	return string(out), nil
}

// userCrewIDs lists the crews the user is a member of, every page.
func userCrewIDs(ctx context.Context, nk runtime.NakamaModule, userID string) []string {
	var ids []string
	cursor := ""
	for {
		groups, next, err := nk.UserGroupsList(ctx, userID, groupUsersPage, nil, cursor)
		if err != nil {
			return ids
		}
		for _, g := range groups {
			// 0 superadmin, 1 admin, 2 member; 3 is a join request.
			if g.GetState().GetValue() <= 2 {
				ids = append(ids, g.GetGroup().GetId())
			}
		}
		if next == "" {
			return ids
		}
		cursor = next
	}
}

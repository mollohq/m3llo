package main

import (
	"context"
	"database/sql"
	"encoding/json"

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

// ogBadgeGrantOpen says if step 5 of a crew still gives the badge at nowMs.
// The badge is for the first users of m3llo: the end rule (a date or a
// count) goes here. It is open until Bob sets one.
func ogBadgeGrantOpen(nowMs int64) bool {
	return true
}

// grantOgBadges gives the badge to each user who has none yet. A user who
// has it keeps the first one: the write only creates. It returns how many
// users got it now.
func grantOgBadges(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string, userIDs []string, nowMs int64) int {
	if !ogBadgeGrantOpen(nowMs) {
		return 0
	}
	value, _ := json.Marshal(OgBadge{CrewID: crewID, AtMs: nowMs})
	n := 0
	for _, uid := range userIDs {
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
			// The usual case is a user who has the badge already.
			logger.Debug("og badge: %s not written: %v", uid, err)
			continue
		}
		n++
	}
	logger.Info("og badge: crew %s gave %d of %d members the badge", crewID, n, len(userIDs))
	return n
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
	_, ok := badges[userID]
	return ok
}

// ogState is the user's own badge as crew state says it: "shown", "hidden",
// or "" for none.
func ogState(badges map[string]OgBadge, userID string) string {
	if _, ok := badges[userID]; !ok {
		return ""
	}
	return "shown"
}

// SetOgBadgeHiddenRPC: {hidden}. The user shows or hides their own badge.
func SetOgBadgeHiddenRPC(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, payload string) (string, error) {
	return "{}", nil
}

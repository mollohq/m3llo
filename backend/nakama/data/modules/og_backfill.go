package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The one-time backfill of the OG badge (CREW-QUESTS.md section 3.5). A crew
// whose step 5 was done before the step owed the badge (no og_step in its
// quest record) gives it to its members of today: no record says who was a
// member that day. A new step 5 has its own rule (og_owed): a member who
// joins later gets none. A crew with no quest record gets nothing: the code
// cannot tell a crew made before quests from one whose record write failed.
//
// InitModule starts it in the background on each node. A marker record ends
// it: a start that finds the marker does nothing. The marker is written only
// when every crew went through, so a run that fails half way runs again at
// the next start. Two nodes can run it at once: a badge write only creates.

const (
	OgBackfillCollection = "og_backfill"
	OgBackfillKey        = "done"
)

// StartOgBackfill runs the backfill once, unless the marker says it ran.
func StartOgBackfill(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger) {
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{{Collection: OgBackfillCollection, Key: OgBackfillKey, UserID: SystemUserID}})
	if err != nil {
		logger.Warn("og backfill: marker read failed, not run: %v", err)
		return
	}
	if len(objects) > 0 {
		return
	}
	crews, badges, complete := ogBackfill(ctx, nk, logger)
	if !complete {
		logger.Warn("og backfill: %d crews, %d badges written, not complete: it runs again at the next start", crews, badges)
		return
	}
	value, _ := json.Marshal(map[string]int64{"done_ms": time.Now().UnixMilli(), "crews": int64(crews), "badges": int64(badges)})
	if _, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection:      OgBackfillCollection,
		Key:             OgBackfillKey,
		UserID:          SystemUserID,
		Value:           string(value),
		PermissionRead:  0,
		PermissionWrite: 0,
	}}); err != nil {
		logger.Warn("og backfill: marker write failed, it runs again at the next start: %v", err)
		return
	}
	logger.Info("og backfill: done, %d crews, %d badges written", crews, badges)
}

// ogBackfill goes through every quest record. For each crew with step 5 done
// by the old grant it gives the badge to the members of today, at the time
// of step 5. It sends no push: a crew state load shows the badge, and the
// cached crew state of the crew is dropped. It reports the crews it went
// through, the badges it wrote, and if nothing failed.
func ogBackfill(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger) (crews, badges int, complete bool) {
	complete = true
	cursor := ""
	for {
		objects, next, err := nk.StorageList(ctx, "", SystemUserID, CrewQuestsCollection, 100, cursor)
		if err != nil {
			logger.Warn("og backfill: quest records list failed: %v", err)
			return crews, badges, false
		}
		for _, o := range objects {
			var q CrewQuests
			if json.Unmarshal([]byte(o.GetValue()), &q) != nil || q.CrewID == "" {
				continue
			}
			s := q.Steps.Session
			if s == nil || q.OgStep || !ogBadgeGrantOpen(s.DoneMs) {
				continue
			}
			members, err := crewMembersAll(ctx, nk, q.CrewID)
			if err != nil {
				logger.Warn("og backfill: crew %s member list failed: %v", q.CrewID, err)
				complete = false
				continue
			}
			atMs := s.DoneMs
			if atMs <= 0 {
				atMs = time.Now().UnixMilli()
			}
			granted, settled := grantOgBadges(ctx, logger, nk, q.CrewID, members, atMs)
			if len(settled) < len(members) {
				complete = false
			}
			if granted > 0 {
				InvalidateCrewState(q.CrewID)
			}
			crews++
			badges += granted
		}
		if next == "" {
			return crews, badges, complete
		}
		cursor = next
	}
}

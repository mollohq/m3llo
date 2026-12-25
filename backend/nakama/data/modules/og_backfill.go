package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The one-time backfill of the OG badge (CREW-QUESTS.md section 3.5), Bob's
// rule: every account that is a member of a crew at the deploy gets the
// badge. No quest record or step 5 is needed. A lounge guest never joins the
// group, and a user in no crew gets none. A join request (state 3), the
// system user, a disabled account and an account made after the cutoff get
// none. After the deploy a badge comes from step 5 of a crew (og_owed).
//
// InitModule starts it in the background on each node. The record
// og_backfill/crew_members keeps the cutoff, written before the first user is
// touched, so a run that fails half way and starts again later uses the same
// cutoff. The same record says done when every crew went through: a start
// that finds it done does nothing. Two nodes can run it at once: a badge
// write only creates.

const (
	OgBackfillCollection = "og_backfill"
	OgBackfillKey        = "crew_members"
	ogBackfillPage       = 100
)

// ogBackfillRecord is og_backfill/crew_members.
type ogBackfillRecord struct {
	CutoffMs int64 `json:"cutoff_ms"`
	Done     bool  `json:"done,omitempty"`
	Crews    int   `json:"crews,omitempty"`
	Badges   int   `json:"badges,omitempty"`
}

func readOgBackfill(ctx context.Context, nk runtime.NakamaModule) (*ogBackfillRecord, error) {
	objects, err := nk.StorageRead(ctx, []*runtime.StorageRead{{Collection: OgBackfillCollection, Key: OgBackfillKey, UserID: SystemUserID}})
	if err != nil || len(objects) == 0 {
		return nil, err
	}
	var rec ogBackfillRecord
	if err := json.Unmarshal([]byte(objects[0].GetValue()), &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func writeOgBackfill(ctx context.Context, nk runtime.NakamaModule, rec ogBackfillRecord, version string) error {
	value, _ := json.Marshal(rec)
	_, err := nk.StorageWrite(ctx, []*runtime.StorageWrite{{
		Collection:      OgBackfillCollection,
		Key:             OgBackfillKey,
		UserID:          SystemUserID,
		Value:           string(value),
		Version:         version,
		PermissionRead:  0,
		PermissionWrite: 0,
	}})
	return err
}

// StartOgBackfill runs the backfill once, unless the record says it is done.
func StartOgBackfill(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger) {
	rec, err := readOgBackfill(ctx, nk)
	if err != nil {
		logger.Warn("og backfill: record read failed, not run: %v", err)
		return
	}
	if rec == nil {
		// The cutoff, before the first user. Create only: when another node
		// wrote it first, its cutoff is the one.
		if err := writeOgBackfill(ctx, nk, ogBackfillRecord{CutoffMs: time.Now().UnixMilli()}, "*"); err != nil {
			logger.Info("og backfill: cutoff not written here (%v), reading it", err)
		}
		if rec, err = readOgBackfill(ctx, nk); err != nil || rec == nil {
			logger.Warn("og backfill: no cutoff, not run: %v", err)
			return
		}
	}
	if rec.Done {
		return
	}
	crews, badges, complete := ogBackfill(ctx, nk, logger, rec.CutoffMs)
	if !complete {
		logger.Warn("og backfill: %d crews, %d badges written, not complete: it runs again at the next start", crews, badges)
		return
	}
	done := ogBackfillRecord{CutoffMs: rec.CutoffMs, Done: true, Crews: crews, Badges: badges}
	if err := writeOgBackfill(ctx, nk, done, ""); err != nil {
		logger.Warn("og backfill: done record write failed, it runs again at the next start: %v", err)
		return
	}
	logger.Info("og backfill: done, %d crews, %d badges written", crews, badges)
}

// ogBackfill goes through every crew and every member page. It gives the
// badge, dated at the cutoff, to each member made before the cutoff who has
// none. It sends no push, and it drops the cached crew state of a crew it
// changed. It reports the crews, the badges written, and if nothing failed.
func ogBackfill(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger, cutoffMs int64) (crews, badges int, complete bool) {
	complete = true
	granted := map[string]bool{} // a user in two crews gets one badge
	cursor := ""
	for {
		groups, next, err := nk.GroupsList(ctx, "", "", nil, nil, ogBackfillPage, cursor)
		if err != nil {
			logger.Warn("og backfill: crew list failed: %v", err)
			return crews, badges, false
		}
		for _, g := range groups {
			crewID := g.GetId()
			if crewID == "" {
				continue
			}
			members, ok := ogBackfillMembers(ctx, nk, logger, crewID, cutoffMs, granted)
			if !ok {
				complete = false
				continue
			}
			n, settled := grantOgBadges(ctx, logger, nk, crewID, members, cutoffMs)
			if len(settled) < len(members) {
				complete = false
			}
			for _, uid := range settled {
				granted[uid] = true
			}
			if n > 0 {
				InvalidateCrewState(crewID)
			}
			crews++
			badges += n
		}
		if next == "" {
			return crews, badges, complete
		}
		cursor = next
	}
}

// ogBackfillMembers lists the members of a crew who get the badge: every
// member page, members only (state 0 to 2), not the system user, made before
// the cutoff, not disabled, and not given one by an earlier crew of this run.
func ogBackfillMembers(ctx context.Context, nk runtime.NakamaModule, logger runtime.Logger, crewID string, cutoffMs int64, granted map[string]bool) ([]string, bool) {
	var out []string
	cursor := ""
	for {
		page, next, err := nk.GroupUsersList(ctx, crewID, groupUsersPage, nil, cursor)
		if err != nil {
			logger.Warn("og backfill: crew %s member list failed: %v", crewID, err)
			return nil, false
		}
		var ids []string
		for _, m := range page {
			u := m.GetUser()
			id := u.GetId()
			if id == "" || id == SystemUserID || granted[id] || m.GetState().GetValue() > 2 {
				continue
			}
			made := u.GetCreateTime()
			if made == nil || made.AsTime().UnixMilli() >= cutoffMs {
				continue
			}
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			accounts, err := nk.AccountsGetId(ctx, ids, nil)
			if err != nil {
				logger.Warn("og backfill: crew %s accounts read failed: %v", crewID, err)
				return nil, false
			}
			for _, a := range accounts {
				if d := a.GetDisableTime(); d != nil && d.AsTime().Unix() > 0 {
					continue
				}
				out = append(out, a.GetUser().GetId())
			}
		}
		if next == "" {
			return out, true
		}
		cursor = next
	}
}

package main

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// ---------------------------------------------------------------------------
// Clip notice (CLIPS.md section 5.1)
//
// A voice clip keeps every voice in the room. When a member posts one, the
// other members in that voice room get a voice_clipped notification, so the
// client can show a small corner toast ("b0bben clipped the last 30
// seconds"). The notice is not a popup: nothing another member does may
// cover the window.
// ---------------------------------------------------------------------------

// clipNoticeInterval is the rate limit: one notice for each clipper in each
// room in this time. A clip in the quiet time sends nothing.
const clipNoticeInterval = 60 * time.Second

var (
	clipNoticeMu   sync.Mutex
	clipNoticeLast = map[string]time.Time{} // channel_id + "/" + clipper_id
	clipNoticeNow  = time.Now
)

// clipNoticeAllowed takes one notice of the rate limit for a clipper in a
// room. It reports false while the last notice is newer than
// clipNoticeInterval. It also drops the keys that are older, so the map
// stays small.
func clipNoticeAllowed(channelID, clipperID string) bool {
	now := clipNoticeNow()
	key := channelID + "/" + clipperID
	clipNoticeMu.Lock()
	defer clipNoticeMu.Unlock()
	if last, ok := clipNoticeLast[key]; ok && now.Sub(last) < clipNoticeInterval {
		return false
	}
	for k, t := range clipNoticeLast {
		if now.Sub(t) >= clipNoticeInterval {
			delete(clipNoticeLast, k)
		}
	}
	clipNoticeLast[key] = now
	return true
}

// clipNoticeRecipients is the voice room of the clipper in the crew and the
// members in it now, the clipper and browser guests left out. The room is
// empty when the clipper is in no voice room of the crew.
func clipNoticeRecipients(crewID, clipperID string) (string, []string) {
	voiceUserChannelMu.RLock()
	channelID := voiceUserChannel[clipperID]
	voiceUserChannelMu.RUnlock()
	if channelID == "" {
		return "", nil
	}
	voiceRoomsMu.RLock()
	defer voiceRoomsMu.RUnlock()
	room := voiceRooms[channelID]
	if room == nil || room.CrewID != crewID {
		return "", nil
	}
	ids := make([]string, 0, len(room.Members))
	for id, m := range room.Members {
		// A guest has no Nakama account to get a notification.
		if id == clipperID || m.IsGuest {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return channelID, ids
}

// pushClipNotice sends voice_clipped to the other members in the clipper's
// voice room, within the rate limit. Only a voice clip sends it.
func pushClipNotice(ctx context.Context, logger runtime.Logger, nk runtime.NakamaModule, crewID string, clip StoredClip) {
	if clip.ClipType != clipTypeVoice {
		return
	}
	channelID, ids := clipNoticeRecipients(crewID, clip.ActorID)
	if len(ids) == 0 {
		return
	}
	if !clipNoticeAllowed(channelID, clip.ActorID) {
		logger.Debug("clip notice: rate limit, crew=%s channel=%s clipper=%s", crewID, channelID, clip.ActorID)
		return
	}
	content := map[string]interface{}{
		"crew_id":      crewID,
		"channel_id":   channelID,
		"clip_id":      clip.ClipID,
		"clipper_id":   clip.ActorID,
		"clipper_name": clip.ClipperName,
		"seconds":      int(math.Round(clip.DurationSeconds)),
	}
	for _, id := range ids {
		pushNotification(ctx, nk, id, NotifyVoiceClipped, content)
	}
	logger.Info("clip notice: crew=%s channel=%s clipper=%s to %d members", crewID, channelID, clip.ActorID, len(ids))
}

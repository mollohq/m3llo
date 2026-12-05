//! The link that shows a game clip to people outside the crew (CLIPS.md 16),
//! through the RPCs of `clip_share.go`. The server holds every rule: who may
//! share, and whether an end is a stop or a takedown. After a change the
//! server sends `feed_changed`, so the feed loads again with the new state
//! of the clip.

use crate::crew_events::ClipShareRequest;
use crate::events::Event;

impl super::Client {
    fn clip_link_failed(&self, crew_id: &str, clip_id: &str, what: &str, e: &crate::Error) {
        log::warn!("[clip-link] {what} of clip {clip_id} failed: {e}");
        let _ = self.event_tx.send(Event::ClipLinkFailed {
            crew_id: crew_id.to_string(),
            clip_id: clip_id.to_string(),
            token: e.server_token(),
        });
    }

    pub(super) async fn handle_create_clip_link(&self, crew_id: &str, clip_id: &str) {
        let req = ClipShareRequest {
            crew_id: crew_id.to_string(),
            clip_id: clip_id.to_string(),
        };
        match self.nakama.clip_share(&req).await {
            Ok(resp) if !resp.share_id.is_empty() && !resp.url.is_empty() => {
                log::info!("[clip-link] clip {clip_id} has the link {}", resp.share_id);
                let _ = self.event_tx.send(Event::ClipLinkReady {
                    crew_id: crew_id.to_string(),
                    clip_id: clip_id.to_string(),
                    share_id: resp.share_id,
                    url: resp.url,
                    shared_by: resp.shared_by,
                });
            }
            Ok(_) => {
                log::warn!("[clip-link] clip_share of clip {clip_id} answered with no link");
                let _ = self.event_tx.send(Event::ClipLinkFailed {
                    crew_id: crew_id.to_string(),
                    clip_id: clip_id.to_string(),
                    token: None,
                });
            }
            Err(e) => self.clip_link_failed(crew_id, clip_id, "the share", &e),
        }
    }

    pub(super) async fn handle_end_clip_link(&self, crew_id: &str, clip_id: &str) {
        let req = ClipShareRequest {
            crew_id: crew_id.to_string(),
            clip_id: clip_id.to_string(),
        };
        match self.nakama.clip_unshare(&req).await {
            Ok(resp) => {
                log::info!(
                    "[clip-link] the link of clip {clip_id} ended: {}",
                    resp.state
                );
                let _ = self.event_tx.send(Event::ClipLinkEnded {
                    crew_id: crew_id.to_string(),
                    clip_id: clip_id.to_string(),
                    blocked: resp.state == "blocked",
                });
            }
            Err(e) => self.clip_link_failed(crew_id, clip_id, "the end of the link", &e),
        }
    }

    /// A count for the funnel. A failure changes nothing for the user.
    pub(super) async fn handle_clip_link_used(&self, share_id: &str, target: &str) {
        if let Err(e) = self.nakama.clip_share_used(share_id, target).await {
            log::debug!("[clip-link] clip_share_used {share_id} {target}: {e}");
        }
    }
}

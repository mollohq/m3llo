//! Report, block and unblock (specs/features/MODERATION.md).
//!
//! The server keeps the reports and the block state. The client keeps the
//! blocked ids in [`crate::blocked::Blocked`], shared with the socket reader,
//! and silences each blocked user in voice.

use super::Client;
use crate::command::{ReportKind, ReportReason};
use crate::events::Event;

/// The playback volume of a blocked user (spec 10 section 8).
const BLOCKED_PEER_VOLUME: f32 = 0.0;
/// The volume an unblock sets. The UI then sets its own value for the user.
const UNBLOCKED_PEER_VOLUME: f32 = 1.0;

/// The fields of one `Command::ReportContent`.
pub(super) struct ReportRequest {
    pub crew_id: String,
    pub kind: ReportKind,
    pub reason: ReportReason,
    pub target_user_id: Option<String>,
    pub message_id: Option<String>,
    pub clip_id: Option<String>,
    pub media: Option<String>,
    pub emoji: Option<String>,
    pub note: Option<String>,
}

impl ReportRequest {
    /// The `report_content` payload. Empty optional fields are left out.
    pub(super) fn payload(&self) -> serde_json::Value {
        let mut p = serde_json::json!({
            "crew_id": self.crew_id,
            "kind": self.kind.as_str(),
            "reason": self.reason.as_str(),
        });
        for (key, value) in [
            ("target_user_id", &self.target_user_id),
            ("message_id", &self.message_id),
            ("clip_id", &self.clip_id),
            ("media", &self.media),
            ("emoji", &self.emoji),
            ("note", &self.note),
        ] {
            if let Some(v) = value.as_deref().filter(|v| !v.is_empty()) {
                p[key] = serde_json::Value::String(v.to_string());
            }
        }
        p
    }
}

/// The server token of a failed call, or "" when the server gave none.
fn failure_code(e: &crate::error::Error) -> String {
    e.server_token().unwrap_or_default()
}

impl Client {
    pub(super) async fn handle_report_content(&self, req: ReportRequest) {
        match self.nakama.report_content(&req.payload()).await {
            Ok(()) => {
                log::info!(
                    "[moderation] reported a {} in crew {}",
                    req.kind.as_str(),
                    req.crew_id
                );
                let _ = self.event_tx.send(Event::ContentReported {
                    crew_id: req.crew_id,
                    kind: req.kind,
                });
            }
            Err(e) => {
                log::warn!("[moderation] report failed: {}", e);
                let _ = self.event_tx.send(Event::ReportFailed {
                    code: failure_code(&e),
                });
            }
        }
    }

    pub(super) async fn handle_block_user(&mut self, user_id: &str) {
        match self.nakama.block_user(user_id).await {
            Ok(()) => {
                self.nakama.blocked().insert(user_id);
                self.voice.set_peer_volume(user_id, BLOCKED_PEER_VOLUME);
                log::info!("[moderation] blocked a user");
                let _ = self.event_tx.send(Event::BlockChanged {
                    user_id: user_id.to_string(),
                    blocked: true,
                });
            }
            Err(e) => self.block_failed(user_id, &e),
        }
    }

    pub(super) async fn handle_unblock_user(&mut self, user_id: &str) {
        match self.nakama.unblock_user(user_id).await {
            Ok(()) => {
                self.nakama.blocked().remove(user_id);
                self.voice.set_peer_volume(user_id, UNBLOCKED_PEER_VOLUME);
                log::info!("[moderation] unblocked a user");
                let _ = self.event_tx.send(Event::BlockChanged {
                    user_id: user_id.to_string(),
                    blocked: false,
                });
            }
            Err(e) => self.block_failed(user_id, &e),
        }
    }

    fn block_failed(&self, user_id: &str, e: &crate::error::Error) {
        log::warn!("[moderation] block change failed: {}", e);
        let _ = self.event_tx.send(Event::BlockFailed {
            user_id: user_id.to_string(),
            code: failure_code(e),
        });
    }

    /// Loads the blocked list into the shared set and sends `BlockedLoaded`.
    /// A failed load keeps the set it had: a network error must not show
    /// the messages of a user who is still blocked.
    pub(super) async fn load_blocked(&mut self) {
        match self.nakama.blocked_list().await {
            Ok(users) => {
                let gone = self
                    .nakama
                    .blocked()
                    .replace(users.iter().map(|u| u.user_id.clone()));
                for id in gone {
                    self.voice.set_peer_volume(&id, UNBLOCKED_PEER_VOLUME);
                }
                self.apply_blocked_peer_volumes();
                log::info!("[moderation] blocked list loaded: {} user(s)", users.len());
                let _ = self.event_tx.send(Event::BlockedLoaded { users });
            }
            Err(e) => log::warn!("[moderation] blocked list load failed: {}", e),
        }
    }

    /// Sets the peer volume of every blocked user to 0. libmello keeps the
    /// value across a leave and a rejoin; the voice join applies it again.
    pub(super) fn apply_blocked_peer_volumes(&mut self) {
        for id in self.nakama.blocked().ids() {
            self.voice.set_peer_volume(&id, BLOCKED_PEER_VOLUME);
        }
    }

    /// The volume to set for `peer_id`: 0 for a blocked user, else `volume`.
    pub(super) fn peer_volume_for(&self, peer_id: &str, volume: f32) -> f32 {
        if self.nakama.blocked().contains(peer_id) {
            log::debug!("[moderation] peer volume of a blocked user stays 0");
            BLOCKED_PEER_VOLUME
        } else {
            volume
        }
    }

    pub(super) async fn handle_load_crew_bans(&self, crew_id: &str) {
        match self.nakama.crew_bans(crew_id).await {
            Ok(users) => {
                log::info!("[moderation] crew {} has {} ban(s)", crew_id, users.len());
                let _ = self.event_tx.send(Event::CrewBansLoaded {
                    crew_id: crew_id.to_string(),
                    users,
                });
            }
            Err(e) => {
                log::warn!("[moderation] crew bans of {} not loaded: {}", crew_id, e);
                let _ = self.event_tx.send(Event::CrewBanFailed {
                    crew_id: crew_id.to_string(),
                    user_id: String::new(),
                    code: failure_code(&e),
                });
            }
        }
    }

    pub(super) async fn handle_unban_crew_member(&self, crew_id: &str, user_id: &str) {
        match self.nakama.unban_crew_member(crew_id, user_id).await {
            Ok(()) => {
                log::info!("[moderation] lifted a ban in crew {}", crew_id);
                let _ = self.event_tx.send(Event::CrewMemberUnbanned {
                    crew_id: crew_id.to_string(),
                    user_id: user_id.to_string(),
                });
            }
            Err(e) => {
                log::warn!("[moderation] unban in crew {} failed: {}", crew_id, e);
                let _ = self.event_tx.send(Event::CrewBanFailed {
                    crew_id: crew_id.to_string(),
                    user_id: user_id.to_string(),
                    code: failure_code(&e),
                });
            }
        }
    }
}

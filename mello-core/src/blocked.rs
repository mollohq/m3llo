//! The users that the signed-in user blocked (specs/features/MODERATION.md).
//!
//! The server keeps the block state (`block_user`, `unblock_user`,
//! `blocked_list`). The core loads the list at login and keeps it here. The
//! socket reader, the history load, the feed load and the voice path read it
//! and leave out what a blocked user made: chat messages, reactions, message
//! previews, feed cards and Looking to play asks. In voice a blocked user has
//! a peer volume of 0.
//!
//! A block works one way in the core: the core hides what the users in this
//! set made. The server does the other way (pushes and search).

use std::collections::{BTreeSet, HashSet};
use std::sync::{Arc, RwLock};

use serde::{Deserialize, Serialize};

use crate::crew_events::{FeedEntry, FeedResponse};
use crate::crew_state::{MessagePreview, ReactionUpdate};
use crate::events::ChatMessage;
use crate::looking_to_play::Ask;

/// One user of the blocked list (`blocked_list` RPC).
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BlockedUser {
    /// The user id.
    pub user_id: String,
    /// The display name when the list loaded. Empty when the user has none.
    #[serde(default)]
    pub display_name: String,
    /// The avatar URL when the list loaded. Empty when the user has none.
    #[serde(default)]
    pub avatar_url: String,
}

/// The keys of a feed entry's `data` that name the user who made the card.
const FEED_OWNER_KEYS: [&str; 5] = [
    "actor_id",
    "streamer_id",
    "user_id",
    "clipper_id",
    "host_id",
];

/// The blocked user ids, shared by the client, the socket reader and the
/// history load. A clone reads and writes the same set.
#[derive(Debug, Clone, Default)]
pub struct Blocked {
    ids: Arc<RwLock<HashSet<String>>>,
}

impl Blocked {
    /// An empty set.
    pub fn new() -> Self {
        Self::default()
    }

    /// Whether `user_id` is blocked. A poisoned lock reads as empty: the
    /// writer panicked, and the next load replaces the set.
    pub fn contains(&self, user_id: &str) -> bool {
        match self.ids.read() {
            Ok(ids) => ids.contains(user_id),
            Err(_) => false,
        }
    }

    /// Whether the set is empty.
    pub fn is_empty(&self) -> bool {
        self.ids.read().map(|ids| ids.is_empty()).unwrap_or(true)
    }

    /// The blocked ids, sorted.
    pub fn ids(&self) -> Vec<String> {
        match self.ids.read() {
            Ok(ids) => ids
                .iter()
                .cloned()
                .collect::<BTreeSet<_>>()
                .into_iter()
                .collect(),
            Err(_) => Vec::new(),
        }
    }

    /// Replaces the set with `ids`. It returns the ids that left the set.
    pub fn replace(&self, ids: impl IntoIterator<Item = String>) -> Vec<String> {
        let new: HashSet<String> = ids.into_iter().filter(|id| !id.is_empty()).collect();
        let mut guard = match self.ids.write() {
            Ok(g) => g,
            Err(poisoned) => poisoned.into_inner(),
        };
        let mut gone: Vec<String> = guard.difference(&new).cloned().collect();
        gone.sort();
        *guard = new;
        gone
    }

    /// Adds one id.
    pub fn insert(&self, user_id: &str) {
        if user_id.is_empty() {
            return;
        }
        let mut guard = match self.ids.write() {
            Ok(g) => g,
            Err(poisoned) => poisoned.into_inner(),
        };
        guard.insert(user_id.to_string());
    }

    /// Removes one id.
    pub fn remove(&self, user_id: &str) {
        let mut guard = match self.ids.write() {
            Ok(g) => g,
            Err(poisoned) => poisoned.into_inner(),
        };
        guard.remove(user_id);
    }

    /// Empties the set (logout, account delete).
    pub fn clear(&self) {
        self.replace(Vec::new());
    }

    /// The messages without those of a blocked sender.
    pub fn filter_messages(&self, messages: Vec<ChatMessage>) -> Vec<ChatMessage> {
        if self.is_empty() {
            return messages;
        }
        messages
            .into_iter()
            .filter(|m| !self.contains(&m.sender_id))
            .collect()
    }

    /// Removes the blocked users from the reactions, and every emoji that no
    /// user is left on.
    pub fn filter_reaction(&self, update: &mut ReactionUpdate) {
        if self.is_empty() {
            return;
        }
        for users in update.reactions.values_mut() {
            users.retain(|id| !self.contains(id));
        }
        update.reactions.retain(|_, users| !users.is_empty());
    }

    /// The message previews without those of a blocked sender.
    pub fn filter_previews(&self, previews: Vec<MessagePreview>) -> Vec<MessagePreview> {
        if self.is_empty() {
            return previews;
        }
        previews
            .into_iter()
            .filter(|p| !p.user_id.as_deref().is_some_and(|id| self.contains(id)))
            .collect()
    }

    /// Whether a feed card was made by a blocked user. A card with many
    /// members (a voice session, a recap) names no single owner and stays.
    pub fn hides_entry(&self, entry: &FeedEntry) -> bool {
        FEED_OWNER_KEYS.iter().any(|key| {
            entry
                .data
                .get(key)
                .and_then(|v| v.as_str())
                .is_some_and(|id| self.contains(id))
        })
    }

    /// Removes the cards of blocked users from a feed answer: the clips, the
    /// sessions, the Stage, the weeks of Crew history and the joined line.
    pub fn filter_feed(&self, response: &mut FeedResponse) {
        if self.is_empty() {
            return;
        }
        let zones = &mut response.zones;
        zones.clips.retain(|e| !self.hides_entry(e));
        zones.sessions.retain(|e| !self.hides_entry(e));
        if zones
            .stage
            .entry
            .as_ref()
            .is_some_and(|e| self.hides_entry(e))
        {
            zones.stage.entry = None;
        }
        for week in &mut zones.history {
            week.items.retain(|e| !self.hides_entry(e));
        }
        zones.people.joined.retain(|j| !self.contains(&j.user_id));
    }

    /// The asks without those of a blocked asker.
    pub fn filter_asks(&self, asks: Vec<Ask>) -> Vec<Ask> {
        if self.is_empty() {
            return asks;
        }
        asks.into_iter()
            .filter(|a| !self.contains(&a.asker_id))
            .collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::crew_events::{FeedJoin, ZoneHistoryWeek};
    use serde_json::json;

    fn message(id: &str, sender: &str) -> ChatMessage {
        serde_json::from_value(json!({
            "message_id": id, "sender_id": sender, "sender_name": sender,
            "content": "hi", "timestamp": "", "create_time": "", "update_time": "",
            "gif": null, "reply_to": null, "is_system": false, "is_edited": false,
            "is_deleted": false
        }))
        .expect("a chat message")
    }

    fn entry(id: &str, data: serde_json::Value) -> FeedEntry {
        FeedEntry {
            id: id.into(),
            entry_type: "clip".into(),
            ts: 0,
            data,
        }
    }

    #[test]
    fn replace_returns_the_ids_that_left() {
        let b = Blocked::new();
        assert!(b.replace(vec!["a".into(), "b".into()]).is_empty());
        assert_eq!(b.replace(vec!["b".into(), "c".into()]), vec!["a"]);
        assert_eq!(b.ids(), vec!["b", "c"]);
        b.clear();
        assert!(b.is_empty());
    }

    #[test]
    fn a_clone_shares_the_set() {
        let b = Blocked::new();
        let reader = b.clone();
        b.insert("u2");
        assert!(reader.contains("u2"));
        b.remove("u2");
        assert!(!reader.contains("u2"));
    }

    #[test]
    fn messages_of_a_blocked_sender_are_dropped() {
        let b = Blocked::new();
        b.insert("bad");
        let out = b.filter_messages(vec![message("1", "ok"), message("2", "bad")]);
        assert_eq!(
            out.iter()
                .map(|m| m.message_id.as_str())
                .collect::<Vec<_>>(),
            vec!["1"]
        );
    }

    #[test]
    fn reactions_lose_the_blocked_user_and_empty_emoji() {
        let b = Blocked::new();
        b.insert("bad");
        let mut update = ReactionUpdate {
            crew_id: "c".into(),
            message_id: "m".into(),
            reactions: [
                ("fire".to_string(), vec!["bad".to_string()]),
                ("lol".to_string(), vec!["bad".to_string(), "ok".to_string()]),
            ]
            .into_iter()
            .collect(),
        };
        b.filter_reaction(&mut update);
        assert_eq!(update.reactions.len(), 1);
        assert_eq!(update.reactions["lol"], vec!["ok"]);
    }

    #[test]
    fn previews_of_a_blocked_sender_are_dropped() {
        let b = Blocked::new();
        b.insert("bad");
        let p = |uid: Option<&str>| MessagePreview {
            message_id: None,
            user_id: uid.map(str::to_string),
            username: String::new(),
            preview: String::new(),
            timestamp: String::new(),
        };
        let out = b.filter_previews(vec![p(Some("bad")), p(Some("ok")), p(None)]);
        assert_eq!(out.len(), 2);
    }

    #[test]
    fn the_feed_hides_the_cards_of_a_blocked_owner() {
        let b = Blocked::new();
        b.insert("bad");
        let mut r: FeedResponse = serde_json::from_value(json!({"crew_id": "c"})).expect("feed");
        r.zones.clips = vec![
            entry("c1", json!({"actor_id": "bad"})),
            entry("c2", json!({"actor_id": "ok"})),
        ];
        r.zones.sessions = vec![
            entry("s1", json!({"streamer_id": "bad"})),
            entry("s2", json!({"user_id": "bad"})),
            entry("s3", json!({"participants": ["bad", "ok"]})),
        ];
        r.zones.stage.entry = Some(entry("st", json!({"clipper_id": "bad"})));
        r.zones.history = vec![ZoneHistoryWeek {
            items: vec![
                entry("h1", json!({"host_id": "bad"})),
                entry("h2", json!({"actor_id": "ok"})),
            ],
            ..Default::default()
        }];
        r.zones.people.joined = vec![
            FeedJoin {
                user_id: "bad".into(),
                ..Default::default()
            },
            FeedJoin {
                user_id: "ok".into(),
                ..Default::default()
            },
        ];
        b.filter_feed(&mut r);
        let ids = |v: &[FeedEntry]| v.iter().map(|e| e.id.clone()).collect::<Vec<_>>();
        assert_eq!(ids(&r.zones.clips), vec!["c2"]);
        assert_eq!(
            ids(&r.zones.sessions),
            vec!["s3"],
            "a card with many members stays"
        );
        assert!(r.zones.stage.entry.is_none());
        assert_eq!(ids(&r.zones.history[0].items), vec!["h2"]);
        assert_eq!(r.zones.people.joined.len(), 1);
    }
}

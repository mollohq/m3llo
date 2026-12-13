//! Report, block and unblock (`client/moderation.rs`) against a Nakama
//! stand-in that records each RPC and its payload.

use std::sync::atomic::{AtomicBool, AtomicU8};
use std::sync::{Arc, Mutex};

use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::Client;
use crate::command::{Command, ReportKind, ReportReason};
use crate::config::Config;
use crate::events::Event;
use crate::voice::VoiceManager;

/// The RPCs a stand-in saw, as (name, payload), in arrival order.
type Seen = Arc<Mutex<Vec<(String, serde_json::Value)>>>;

/// A Nakama stand-in. Each RPC answers with the body that `answer` gives
/// for its name, or 200 with `{}`. An answer of `None` is a 400 with the
/// token `BAD_REQUEST`. An answer that starts with `!` is a 400 with the
/// rest as the token. A request that is not an RPC has its path as name.
pub(super) async fn nakama(answer: fn(&str) -> Option<&'static str>) -> (Config, Seen) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind a local port");
    let port = listener.local_addr().expect("an address").port();
    let seen: Seen = Arc::new(Mutex::new(Vec::new()));
    let recorder = Arc::clone(&seen);
    tokio::spawn(async move {
        loop {
            let Ok((mut socket, _)) = listener.accept().await else {
                return;
            };
            let recorder = Arc::clone(&recorder);
            tokio::spawn(async move {
                let mut buf: Vec<u8> = Vec::new();
                let (head_end, length) = loop {
                    let mut chunk = [0u8; 4096];
                    match socket.read(&mut chunk).await {
                        Ok(0) | Err(_) => return,
                        Ok(n) => buf.extend_from_slice(&chunk[..n]),
                    }
                    if let Some(i) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                        let head = String::from_utf8_lossy(&buf[..i]).to_lowercase();
                        let length = head
                            .lines()
                            .find_map(|l| l.strip_prefix("content-length:"))
                            .and_then(|v| v.trim().parse::<usize>().ok())
                            .unwrap_or(0);
                        break (i + 4, length);
                    }
                };
                while buf.len() < head_end + length {
                    let mut chunk = [0u8; 4096];
                    match socket.read(&mut chunk).await {
                        Ok(0) | Err(_) => break,
                        Ok(n) => buf.extend_from_slice(&chunk[..n]),
                    }
                }
                let head = String::from_utf8_lossy(&buf[..head_end]).into_owned();
                let path = head
                    .lines()
                    .next()
                    .unwrap_or_default()
                    .split_whitespace()
                    .nth(1)
                    .unwrap_or_default()
                    .to_string();
                let name = path
                    .trim_start_matches("/v2/rpc/")
                    .split('?')
                    .next()
                    .unwrap_or_default()
                    .to_string();
                // The body is a JSON string that holds the payload.
                let body = String::from_utf8_lossy(&buf[head_end..]).into_owned();
                let payload = serde_json::from_str::<String>(&body)
                    .ok()
                    .and_then(|s| serde_json::from_str(&s).ok())
                    .unwrap_or(serde_json::Value::Null);
                recorder
                    .lock()
                    .expect("recorder lock")
                    .push((name.clone(), payload));
                let (status, out) = match answer(&name) {
                    Some(token) if token.starts_with('!') => (
                        "400 Bad Request",
                        serde_json::json!({ "error": &token[1..], "message": &token[1..], "code": 3 })
                            .to_string(),
                    ),
                    Some(payload) => (
                        "200 OK",
                        serde_json::json!({ "payload": payload }).to_string(),
                    ),
                    None => (
                        "400 Bad Request",
                        r#"{"error":"BAD_REQUEST","message":"BAD_REQUEST","code":3}"#.to_string(),
                    ),
                };
                let response = format!(
                    "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{out}",
                    out.len()
                );
                let _ = socket.write_all(response.as_bytes()).await;
            });
        }
    });
    let config = Config {
        nakama_host: "127.0.0.1".into(),
        nakama_port: port,
        nakama_ssl: false,
        ..Config::default()
    };
    (config, seen)
}

/// A signed-in client with "crew-1" active.
pub(super) fn client(config: Config) -> (Client, std::sync::mpsc::Receiver<Event>) {
    let (event_tx, events) = std::sync::mpsc::channel();
    let voice = VoiceManager::with_test_audio_backend(event_tx.clone());
    let mut client = Client::with_voice(
        config,
        event_tx,
        voice,
        Arc::new(Mutex::new(None)),
        Arc::new(Mutex::new(None)),
        Arc::new(AtomicBool::new(false)),
        Arc::new(AtomicU8::new(0)),
        false,
        false,
    );
    client
        .nakama
        .set_test_session("test-session", Some("crew-1"));
    (client, events)
}

/// The events of the client, without the log bundle event that another
/// test can put in the shared slot (see leave_crew_tests.rs).
pub(super) fn events_of(events: &std::sync::mpsc::Receiver<Event>) -> Vec<Event> {
    events
        .try_iter()
        .filter(|e| !matches!(e, Event::LogsRequested { .. }))
        .collect()
}

fn peer_volume(client: &Client, peer: &std::ffi::CStr) -> f32 {
    // SAFETY: the context is live while the client holds its voice manager;
    // the peer id is a valid C string.
    unsafe { mello_sys::mello_voice_get_peer_volume(client.voice.mello_ctx(), peer.as_ptr()) }
}

fn answers(name: &str) -> Option<&'static str> {
    match name {
        "blocked_list" => {
            Some(r#"{"users":[{"user_id":"u-bad","display_name":"bad","avatar_url":""}]}"#)
        }
        "crew_bans" => {
            Some(r#"{"users":[{"user_id":"u-ban","display_name":"ban","avatar_url":""}]}"#)
        }
        "voice_join" => None,
        _ => Some(r#"{"success":true}"#),
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_report_sends_the_fields_it_has() {
    let (config, seen) = nakama(answers).await;
    let (mut client, events) = client(config);

    client
        .handle_command(Command::ReportContent {
            crew_id: "crew-1".into(),
            kind: ReportKind::Message,
            reason: ReportReason::Harassment,
            target_user_id: None,
            message_id: Some("m-1".into()),
            clip_id: None,
            media: None,
            emoji: None,
            note: Some(String::new()),
        })
        .await;

    let seen = seen.lock().expect("recorder lock").clone();
    assert_eq!(
        seen,
        vec![(
            "report_content".to_string(),
            serde_json::json!({
                "crew_id": "crew-1", "kind": "message", "reason": "harassment",
                "message_id": "m-1"
            })
        )],
        "an empty note is left out"
    );
    assert!(matches!(
        events_of(&events).as_slice(),
        [Event::ContentReported {
            kind: ReportKind::Message,
            ..
        }]
    ));
}

#[tokio::test(flavor = "current_thread")]
async fn a_refused_report_sends_the_server_token() {
    let (config, _seen) = nakama(|_| None).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::ReportContent {
            crew_id: "crew-1".into(),
            kind: ReportKind::User,
            reason: ReportReason::Spam,
            target_user_id: Some("u-2".into()),
            message_id: None,
            clip_id: None,
            media: None,
            emoji: None,
            note: None,
        })
        .await;
    match events_of(&events).as_slice() {
        [Event::ReportFailed { code }] => assert_eq!(code, "BAD_REQUEST"),
        other => panic!("expected ReportFailed, got {other:?}"),
    }
}

/// ★ The blocked list loads into the shared set, the blocked user is silent,
/// a volume command cannot lift it, and an unblock gives unity back.
#[tokio::test(flavor = "current_thread")]
async fn a_blocked_user_stays_silent_until_the_unblock() {
    let (config, seen) = nakama(answers).await;
    let (mut client, events) = client(config);

    client.handle_command(Command::LoadBlocked).await;
    assert!(client.nakama.blocked().contains("u-bad"));
    assert_eq!(peer_volume(&client, c"u-bad"), 0.0);
    assert!(matches!(
        events_of(&events).as_slice(),
        [Event::BlockedLoaded { users }] if users.len() == 1
    ));

    client
        .handle_command(Command::SetPeerVolume {
            peer_id: "u-bad".into(),
            volume: 1.5,
        })
        .await;
    assert_eq!(
        peer_volume(&client, c"u-bad"),
        0.0,
        "a blocked user stays at 0"
    );

    client
        .handle_command(Command::UnblockUser {
            user_id: "u-bad".into(),
        })
        .await;
    assert!(!client.nakama.blocked().contains("u-bad"));
    assert_eq!(peer_volume(&client, c"u-bad"), 1.0);
    assert!(matches!(
        events_of(&events).as_slice(),
        [Event::BlockChanged { blocked: false, .. }]
    ));

    client
        .handle_command(Command::BlockUser {
            user_id: "u-other".into(),
        })
        .await;
    assert!(client.nakama.blocked().contains("u-other"));
    assert_eq!(peer_volume(&client, c"u-other"), 0.0);

    let names: Vec<String> = seen
        .lock()
        .expect("recorder lock")
        .iter()
        .map(|(n, _)| n.clone())
        .collect();
    assert_eq!(names, vec!["blocked_list", "unblock_user", "block_user"]);
}

/// ★ A voice join sets the peer volume of every blocked user to 0 again,
/// also when something set it back to unity in libmello since the block.
#[tokio::test(flavor = "current_thread")]
async fn a_voice_join_silences_a_blocked_user() {
    let (config, _seen) = nakama(answers).await;
    let (mut client, _events) = client(config);
    client.nakama.blocked().insert("u-bad");
    client.voice.set_peer_volume("u-bad", 1.0);
    assert_eq!(peer_volume(&client, c"u-bad"), 1.0);

    client
        .handle_command(Command::JoinVoice {
            channel_id: "ch-1".into(),
        })
        .await;

    assert_eq!(peer_volume(&client, c"u-bad"), 0.0);
    assert_eq!(peer_volume(&client, c"u-ok"), 1.0, "others keep unity");
}

/// A failed block changes nothing and tells the UI.
#[tokio::test(flavor = "current_thread")]
async fn a_failed_block_changes_nothing() {
    let (config, _seen) = nakama(|_| None).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::BlockUser {
            user_id: "u-2".into(),
        })
        .await;
    assert!(!client.nakama.blocked().contains("u-2"));
    assert_eq!(peer_volume(&client, c"u-2"), 1.0);
    match events_of(&events).as_slice() {
        [Event::BlockFailed { user_id, code }] => {
            assert_eq!(user_id, "u-2");
            assert_eq!(code, "BAD_REQUEST");
        }
        other => panic!("expected BlockFailed, got {other:?}"),
    }
}

/// A failed load keeps the set: a network error must not show a blocked
/// user's messages again.
#[tokio::test(flavor = "current_thread")]
async fn a_failed_load_keeps_the_blocked_set() {
    let (config, _seen) = nakama(|_| None).await;
    let (mut client, _events) = client(config);
    client.nakama.blocked().insert("u-bad");
    client.handle_command(Command::LoadBlocked).await;
    assert!(client.nakama.blocked().contains("u-bad"));
}

/// ★ History: the messages of a blocked sender do not reach the UI.
#[tokio::test(flavor = "current_thread")]
async fn history_leaves_out_a_blocked_sender() {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind a local port");
    let port = listener.local_addr().expect("an address").port();
    tokio::spawn(async move {
        let Ok((mut socket, _)) = listener.accept().await else {
            return;
        };
        let mut head: Vec<u8> = Vec::new();
        while !head.windows(4).any(|w| w == b"\r\n\r\n") {
            let mut chunk = [0u8; 4096];
            match socket.read(&mut chunk).await {
                Ok(0) | Err(_) => return,
                Ok(n) => head.extend_from_slice(&chunk[..n]),
            }
        }
        let body = serde_json::json!({
            "messages": [
                {"channel_id":"ch","message_id":"m2","code":0,"sender_id":"u-bad","username":"bad",
                 "content":"{\"text\":\"mean\"}","create_time":"2026-03-08T11:02:00Z","update_time":"2026-03-08T11:02:00Z"},
                {"channel_id":"ch","message_id":"m1","code":0,"sender_id":"u-ok","username":"ok",
                 "content":"{\"text\":\"hi\"}","create_time":"2026-03-08T11:01:00Z","update_time":"2026-03-08T11:01:00Z"}
            ],
            "next_cursor": ""
        })
        .to_string();
        let response = format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
            body.len()
        );
        let _ = socket.write_all(response.as_bytes()).await;
    });
    let config = Config {
        nakama_host: "127.0.0.1".into(),
        nakama_port: port,
        nakama_ssl: false,
        ..Config::default()
    };
    let (client, _events) = client(config);
    client.nakama.blocked().insert("u-bad");

    let (messages, _) = client
        .nakama
        .list_display_chat_messages("ch", 25, None)
        .await
        .expect("history loads");
    let ids: Vec<&str> = messages.iter().map(|m| m.message_id.as_str()).collect();
    assert_eq!(ids, vec!["m1"]);
}

/// The ban list loads, and an unban sends the crew and the user.
#[tokio::test(flavor = "current_thread")]
async fn an_owner_lists_and_lifts_a_crew_ban() {
    let (config, seen) = nakama(answers).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::LoadCrewBans {
            crew_id: "crew-1".into(),
        })
        .await;
    client
        .handle_command(Command::UnbanCrewMember {
            crew_id: "crew-1".into(),
            user_id: "u-ban".into(),
        })
        .await;
    match events_of(&events).as_slice() {
        [Event::CrewBansLoaded { crew_id, users }, Event::CrewMemberUnbanned { user_id, .. }] => {
            assert_eq!(crew_id, "crew-1");
            assert_eq!(users.len(), 1);
            assert_eq!(users[0].user_id, "u-ban");
            assert_eq!(user_id, "u-ban");
        }
        other => panic!("expected CrewBansLoaded and CrewMemberUnbanned, got {other:?}"),
    }
    let seen = seen.lock().expect("seen lock");
    assert_eq!(seen[1].0, "unban_crew_member");
    assert_eq!(
        seen[1].1,
        serde_json::json!({ "crew_id": "crew-1", "user_id": "u-ban" })
    );
}

/// A refused unban sends the server token.
#[tokio::test(flavor = "current_thread")]
async fn a_refused_unban_sends_the_server_token() {
    let (config, _seen) = nakama(|_| None).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::UnbanCrewMember {
            crew_id: "crew-1".into(),
            user_id: "u-ban".into(),
        })
        .await;
    match events_of(&events).as_slice() {
        [Event::CrewBanFailed { user_id, code, .. }] => {
            assert_eq!(user_id, "u-ban");
            assert_eq!(code, "BAD_REQUEST");
        }
        other => panic!("expected CrewBanFailed, got {other:?}"),
    }
}

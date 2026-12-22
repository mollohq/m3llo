//! Stream start, rejoin and the Nakama stall against a fake SFU with live
//! native peers (streaming-quality stage 6).
//!
//! The fake SFU answers each stream offer with a native libmello peer of the
//! other role and relays ICE candidates both ways. Like mello-sfu, it
//! answers the client's WebSocket pings (the WebSocket library does) and no
//! control-channel ping of a stream peer. A test makes it silent (the socket
//! is not read: no pong, as on a pulled cable) or drops its socket (a
//! closed connection). The client runs its real command loop with a libmello
//! context on the device-free audio backend.

use std::ffi::{CStr, CString};
use std::sync::atomic::{AtomicBool, AtomicU8, Ordering};
use std::sync::{mpsc, Arc, Mutex};
use std::time::{Duration, Instant};

use futures::{SinkExt, StreamExt};
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio_tungstenite::tungstenite::Message;

use super::stream_ffi::{FrameCallbackData, PauseSlot};
use super::stream_host_start::{HostLinkState, HostMsg};
use super::stream_link::StreamLink;
use super::stream_watch::ViewerMsg;
use super::streaming::{
    join_stream_session, StreamGrant, StreamJoinLimits, StreamJoinRole, StreamTaskMsg,
};
use super::Client;
use crate::command::Command;
use crate::config::Config;
use crate::events::{Event, StreamRole};
use crate::stream::controller::Rung;
use crate::stream::manager::StreamSession;
use crate::stream::sink_sfu::SfuSink;
use crate::stream::{cursor, viewer_format};
use crate::transport::sfu_connection::SfuEvent;
use crate::voice::VoiceManager;

const LIMIT: Duration = Duration::from_secs(20);
const CREW: &str = "crew-streamed";
const SESSION: &str = "stream_host_1";

// ---------------------------------------------------------------------------
// A fake Nakama HTTP API
// ---------------------------------------------------------------------------

type Rpcs = Arc<Mutex<Vec<(String, serde_json::Value, Instant)>>>;

/// A fake Nakama HTTP API. RPCs named in `fail` answer an error; RPCs named
/// in `stall` answer after `stall_for`; every call is recorded when it
/// arrives.
async fn fake_nakama(
    fail: &'static [&'static str],
    stall: &'static [&'static str],
    stall_for: Duration,
) -> (u16, Rpcs) {
    fake_nakama_with_watch(fail, stall, stall_for, String::new()).await
}

/// [`fake_nakama`] whose `watch_stream` answers with the SFU at
/// `watch_endpoint`.
async fn fake_nakama_with_watch(
    fail: &'static [&'static str],
    stall: &'static [&'static str],
    stall_for: Duration,
    watch_endpoint: String,
) -> (u16, Rpcs) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind a local port");
    let port = listener.local_addr().expect("listener address").port();
    let rpcs: Rpcs = Arc::default();
    let seen = Arc::clone(&rpcs);
    tokio::spawn(async move {
        while let Ok((stream, _)) = listener.accept().await {
            let seen = Arc::clone(&seen);
            let watch_endpoint = watch_endpoint.clone();
            tokio::spawn(async move {
                let (read, mut write) = stream.into_split();
                let mut reader = BufReader::new(read);
                let mut request_line = String::new();
                if reader.read_line(&mut request_line).await.unwrap_or(0) == 0 {
                    return;
                }
                let mut content_length = 0usize;
                loop {
                    let mut line = String::new();
                    if reader.read_line(&mut line).await.unwrap_or(0) == 0 {
                        return;
                    }
                    if let Some(v) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                        content_length = v.trim().parse().unwrap_or(0);
                    }
                    if line == "\r\n" {
                        break;
                    }
                }
                let mut body = vec![0u8; content_length];
                if reader.read_exact(&mut body).await.is_err() {
                    return;
                }
                let path = request_line.split_whitespace().nth(1).unwrap_or_default();
                let name = path
                    .strip_prefix("/v2/rpc/")
                    .unwrap_or(path)
                    .split('?')
                    .next()
                    .unwrap_or_default()
                    .to_string();
                let payload = serde_json::from_slice::<String>(&body)
                    .ok()
                    .and_then(|s| serde_json::from_str(&s).ok())
                    .unwrap_or(serde_json::Value::Null);
                let failed = fail.contains(&name.as_str());
                let stalled = stall.contains(&name.as_str());
                let watch = name == "watch_stream";
                seen.lock()
                    .expect("rpc log")
                    .push((name, payload, Instant::now()));
                if stalled {
                    tokio::time::sleep(stall_for).await;
                }
                let (status, reply) = if failed {
                    (
                        "404 Not Found",
                        r#"{"error":"not found","code":5}"#.to_string(),
                    )
                } else if watch {
                    let payload = serde_json::json!({
                        "mode": "sfu",
                        "sfu_endpoint": watch_endpoint,
                        "sfu_token": "token",
                        "bitrate_kbps": 4_000,
                    });
                    (
                        "200 OK",
                        serde_json::json!({ "payload": payload.to_string() }).to_string(),
                    )
                } else {
                    ("200 OK", r#"{"payload":"{}"}"#.to_string())
                };
                let response = format!(
                    "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{reply}",
                    reply.len()
                );
                let _ = write.write_all(response.as_bytes()).await;
            });
        }
    });
    (port, rpcs)
}

fn rpc_calls(rpcs: &Rpcs, name: &str) -> Vec<serde_json::Value> {
    rpcs.lock()
        .expect("rpc log")
        .iter()
        .filter(|(n, _, _)| n == name)
        .map(|(_, p, _)| p.clone())
        .collect()
}

fn client_for(port: u16) -> (Client, mpsc::Receiver<Event>) {
    let mut config = Config::development();
    config.nakama_host = "127.0.0.1".into();
    config.nakama_port = port;
    config.nakama_ssl = false;
    let (event_tx, events) = mpsc::channel();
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
    client.nakama.set_test_session("session-token", None);
    (client, events)
}

/// Wait for the first event that `pick` accepts; returns it and the events
/// before it. Polls, because the loop runs on the test's thread.
async fn wait_for_event(
    events: &mpsc::Receiver<Event>,
    what: &str,
    limit: Duration,
    pick: impl Fn(&Event) -> bool,
) -> (Event, Vec<Event>) {
    let deadline = tokio::time::Instant::now() + limit;
    let mut before = Vec::new();
    loop {
        while let Ok(ev) = events.try_recv() {
            if pick(&ev) {
                return (ev, before);
            }
            before.push(ev);
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "no {what} event within {limit:?}; saw {before:?}"
        );
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

// ---------------------------------------------------------------------------
// A fake stream SFU with live native peers
// ---------------------------------------------------------------------------

unsafe extern "C" fn on_fake_candidate(
    user_data: *mut std::ffi::c_void,
    candidate: *const mello_sys::MelloIceCandidate,
) {
    if user_data.is_null() || candidate.is_null() {
        return;
    }
    let queue = &*(user_data as *const Mutex<Vec<(String, String, i32)>>);
    let c = &*candidate;
    let cand = CStr::from_ptr(c.candidate).to_string_lossy().into_owned();
    let mid = CStr::from_ptr(c.sdp_mid).to_string_lossy().into_owned();
    if let Ok(mut q) = queue.lock() {
        q.push((cand, mid, c.sdp_mline_index));
    }
}

fn text(value: serde_json::Value) -> Message {
    Message::Text(value.to_string())
}

/// What the fake SFU saw, and the controls of a test.
#[derive(Clone)]
struct MediaStreamSfu {
    endpoint: String,
    /// `(session_id, role, when)` of each `join_stream`.
    joins: Arc<Mutex<Vec<(String, String, Instant)>>>,
    /// Connections with an id below this are silent (a pulled cable): their
    /// socket is not read, so no pong. A later connection (the cable back)
    /// answers.
    silent_below: Arc<std::sync::atomic::AtomicUsize>,
    next_connection: Arc<std::sync::atomic::AtomicUsize>,
    /// Close the socket of every connection now, with no close frame.
    drop_all: Arc<tokio::sync::Notify>,
    /// `leave` messages received.
    leaves: Arc<Mutex<Vec<Instant>>>,
    /// The host's last state. Each viewer gets it when its control channel
    /// opens, as mello-sfu sends it. A pong follows on the same ordered
    /// channel: a client that has the pong has the whole state.
    replay: Arc<Mutex<Vec<Vec<u8>>>>,
    /// Offers received, and whether they get no answer.
    offers: Arc<std::sync::atomic::AtomicUsize>,
    ignore_offers: Arc<AtomicBool>,
}

impl MediaStreamSfu {
    /// Pull the cable of every connection open now.
    fn silence(&self) {
        let open = self.next_connection.load(Ordering::Acquire);
        self.silent_below.store(open, Ordering::Release);
    }

    /// Plug it back in.
    fn unsilence(&self) {
        self.silent_below.store(0, Ordering::Release);
    }
}

/// A fake stream SFU that takes any number of connections.
async fn media_stream_sfu() -> MediaStreamSfu {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind a local port");
    let sfu = MediaStreamSfu {
        endpoint: format!(
            "ws://{}/ws",
            listener.local_addr().expect("listener has an address")
        ),
        joins: Arc::default(),
        silent_below: Arc::default(),
        next_connection: Arc::default(),
        drop_all: Arc::new(tokio::sync::Notify::new()),
        leaves: Arc::default(),
        replay: Arc::default(),
        offers: Arc::default(),
        ignore_offers: Arc::default(),
    };
    let shared = sfu.clone();
    tokio::spawn(async move {
        while let Ok((socket, _)) = listener.accept().await {
            let shared = shared.clone();
            tokio::spawn(async move { serve_stream_connection(socket, shared).await });
        }
    });
    sfu
}

async fn serve_stream_connection(socket: tokio::net::TcpStream, sfu: MediaStreamSfu) {
    let id = sfu.next_connection.fetch_add(1, Ordering::AcqRel);
    let Ok(mut ws) = tokio_tungstenite::accept_async(socket).await else {
        return;
    };
    if ws
        .send(text(serde_json::json!({
            "type": "welcome",
            "data": { "server_id": "fake", "region": "test" }
        })))
        .await
        .is_err()
    {
        return;
    }
    let candidates: Arc<Mutex<Vec<(String, String, i32)>>> = Arc::default();
    let mut peer: usize = 0;
    let mut replay_due = false;
    let mut early = Vec::new();
    let mut relay = tokio::time::interval(Duration::from_millis(10));
    let mut dropped_by_test = false;
    let dropped = sfu.drop_all.notified();
    tokio::pin!(dropped);
    loop {
        tokio::select! {
            _ = &mut dropped => {
                dropped_by_test = true;
                break;
            }
            // While silent the socket is not read: no WebSocket pong, as on
            // a pulled cable. Like mello-sfu, the fake answers no
            // control-channel ping of a stream peer.
            msg = ws.next(), if id >= sfu.silent_below.load(Ordering::Acquire) => {
                let v: serde_json::Value = match msg {
                    Some(Ok(Message::Text(t))) => match serde_json::from_str(&t) {
                        Ok(v) => v,
                        Err(_) => continue,
                    },
                    Some(Ok(_)) => continue,
                    _ => break,
                };
                match v["type"].as_str() {
                    Some("join_stream") => {
                        let session = v["data"]["session_id"].as_str().unwrap_or("").to_string();
                        let role = v["data"]["role"].as_str().unwrap_or("").to_string();
                        sfu.joins.lock().expect("joins").push((session.clone(), role, Instant::now()));
                        let _ = ws.send(text(serde_json::json!({
                            "type": "joined",
                            "data": { "session_type": "stream", "session_id": session, "members": [] }
                        }))).await;
                    }
                    Some("offer") => {
                        sfu.offers.fetch_add(1, Ordering::AcqRel);
                        if sfu.ignore_offers.load(Ordering::Acquire) {
                            continue;
                        }
                        let offer = v["data"]["sdp"].as_str().unwrap_or("").to_string();
                        // The other role answers: a host's offer gets a viewer peer.
                        let host_offer = sfu.joins.lock().expect("joins").last().is_some_and(|j| j.1 == "host");
                        replay_due = !host_offer;
                        let role = if host_offer {
                            mello_sys::MelloPeerMediaRole_MELLO_PEER_MEDIA_ROLE_STREAM_VIEWER
                        } else {
                            mello_sys::MelloPeerMediaRole_MELLO_PEER_MEDIA_ROLE_STREAM_HOST
                        };
                        let id = CString::new("fake-sfu").expect("static id");
                        let offer_c = CString::new(offer).expect("offer has no NUL");
                        // SAFETY: a null context is allowed; the callback
                        // state outlives the peer (destroyed below first).
                        let answer = unsafe {
                            let p = mello_sys::mello_peer_create_for_role(std::ptr::null_mut(), id.as_ptr(), role);
                            assert!(!p.is_null(), "fake SFU peer");
                            mello_sys::mello_peer_set_ice_callback(
                                p,
                                Some(on_fake_candidate),
                                Arc::as_ptr(&candidates) as *mut std::ffi::c_void,
                            );
                            let answer = mello_sys::mello_peer_create_answer(p, offer_c.as_ptr());
                            assert!(!answer.is_null(), "fake SFU answer");
                            peer = p as usize;
                            CStr::from_ptr(answer).to_string_lossy().into_owned()
                        };
                        for msg in early.drain(..) {
                            add_candidate(peer, &msg);
                        }
                        let _ = ws.send(text(serde_json::json!({ "type": "answer", "data": { "sdp": answer } }))).await;
                    }
                    Some("ice_candidate") => {
                        if peer == 0 {
                            early.push(v);
                        } else {
                            add_candidate(peer, &v);
                        }
                    }
                    Some("leave") => {
                        sfu.leaves.lock().expect("leaves").push(Instant::now());
                        let _ = ws.send(text(serde_json::json!({ "type": "left", "data": {} }))).await;
                    }
                    _ => {}
                }
            }
            _ = relay.tick() => {
                if replay_due && send_replay(peer, &sfu) {
                    replay_due = false;
                }
                let pending: Vec<_> = candidates.lock().expect("candidates").drain(..).collect();
                for (candidate, mid, idx) in pending {
                    let _ = ws.send(text(serde_json::json!({
                        "type": "ice_candidate",
                        "data": { "candidate": candidate, "sdp_mid": mid, "sdp_mline_index": idx }
                    }))).await;
                }
            }
        }
    }
    // The socket drops here with no close frame: an unclean end.
    drop(ws);
    if dropped_by_test {
        // Only the signaling socket went: the native peer keeps its media
        // and its pongs for a while, so the client sees the drop through
        // the socket alone.
        tokio::time::sleep(Duration::from_secs(6)).await;
    }
    if peer != 0 {
        // SAFETY: the peer is destroyed once; its callbacks end first.
        unsafe {
            let p = peer as *mut mello_sys::MelloPeerConnection;
            mello_sys::mello_peer_set_ice_callback(p, None, std::ptr::null_mut());
            mello_sys::mello_peer_destroy(p);
        }
    }
}

/// Send the host's last state to a viewer. False while the control channel
/// is not open.
fn send_replay(peer: usize, sfu: &MediaStreamSfu) -> bool {
    let p = peer as *mut mello_sys::MelloPeerConnection;
    // SAFETY: the peer is live (or null, which libmello refuses); libmello
    // copies each message.
    unsafe {
        if !mello_sys::mello_peer_is_reliable_open(p) {
            return false;
        }
        for msg in sfu.replay.lock().expect("replay").iter() {
            let sent = mello_sys::mello_peer_send_reliable(p, msg.as_ptr(), msg.len() as i32);
            assert_eq!(sent, mello_sys::MelloResult_MELLO_OK, "replay sent");
        }
        let pong = CString::new(r#"{"type":"pong","ts":0}"#).expect("static text");
        let sent = mello_sys::mello_peer_send_control_text(p, pong.as_ptr());
        assert_eq!(sent, mello_sys::MelloResult_MELLO_OK, "pong sent");
    }
    true
}

fn add_candidate(peer: usize, msg: &serde_json::Value) {
    let cand = msg["data"]["candidate"].as_str().unwrap_or("");
    let mid = msg["data"]["sdp_mid"].as_str().unwrap_or("0");
    let cand = CString::new(cand).expect("candidate");
    let mid = CString::new(mid).expect("mid");
    let c = mello_sys::MelloIceCandidate {
        candidate: cand.as_ptr(),
        sdp_mid: mid.as_ptr(),
        sdp_mline_index: msg["data"]["sdp_mline_index"].as_i64().unwrap_or(0) as i32,
    };
    // SAFETY: the peer is live; the strings outlive the call.
    unsafe {
        mello_sys::mello_peer_add_ice_candidate(peer as *mut mello_sys::MelloPeerConnection, &c)
    };
}

fn limits() -> StreamJoinLimits {
    StreamJoinLimits {
        connect: Duration::from_secs(5),
        session: Duration::from_secs(10),
    }
}

/// A host joined to the fake SFU with its track open, as the start leaves
/// it: the session, the sink on the connection, the link.
async fn live_host(client: &mut Client, sfu: &MediaStreamSfu) -> Arc<SfuSink> {
    let (conn, _) = join_stream_session(
        sfu.endpoint.clone(),
        "token".into(),
        SESSION.into(),
        StreamJoinRole::Host,
        0,
        Vec::new(),
        limits(),
    )
    .await
    .expect("the host joins the fake SFU with its track open");
    let conn = Arc::new(conn);
    let sink = Arc::new(SfuSink::new(Arc::clone(&conn)));
    let (stop_tx, _stop_rx) = tokio::sync::oneshot::channel();
    client.stream_session = Some(
        StreamSession::new(
            SESSION.to_string(),
            "sfu".to_string(),
            stop_tx,
            tokio::spawn(async {}),
        )
        .with_crew_id(CREW),
    );
    let sink_dyn: Arc<dyn crate::stream::sink::PacketSink> = sink.clone();
    client.stream_host_sink = Some(sink_dyn);
    client.stream_host_sfu_sink = Some(Arc::clone(&sink));
    client.stream_sfu_connection = Some(conn);
    client.host_link = Some(HostLinkState {
        generation: 1,
        link: StreamLink::new(StreamRole::Host),
        grant: StreamGrant::new(sfu.endpoint.clone(), "token".into()),
        session_id: SESSION.into(),
        connected_at: Instant::now(),
        attempt: None,
        token_task: None,
        token_tried_at: None,
        ticks: 0,
        start_timing: None,
        reported_viewers: Default::default(),
    });
    sink
}

fn is_reconnecting_host(ev: &Event) -> bool {
    matches!(
        ev,
        Event::StreamReconnecting {
            role: StreamRole::Host
        }
    )
}

fn is_resumed_host(ev: &Event) -> bool {
    matches!(
        ev,
        Event::StreamResumed {
            role: StreamRole::Host
        }
    )
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

/// The start runs off the loop and asks the backend to advertise the stream
/// when its track is open. A failed `start_stream` ends the start with a
/// cause for the user and starts no capture. Before stage 6 the start
/// awaited the RPC on the loop, the backend advertised at once, and a
/// failure was a log-only `StreamError`.
#[tokio::test]
async fn a_start_asks_for_the_advert_on_live_and_a_failed_rpc_names_the_cause() {
    let (port, rpcs) = fake_nakama(&["start_stream"], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);

    tokio::time::timeout(
        Duration::from_millis(500),
        client.handle_start_stream(CREW, "Raid", "monitor", Some(0), None, None, 2, "", 0),
    )
    .await
    .expect("the StartStream handler returns at once");
    assert!(client.host_start.is_some());
    assert!(matches!(
        events.try_recv(),
        Ok(Event::StreamStarting { ref crew_id }) if crew_id == CREW
    ));

    let msg = tokio::time::timeout(LIMIT, client.stream_tasks.next())
        .await
        .expect("the RPC step reports");
    client.on_stream_task(msg).await;

    let payload = rpc_calls(&rpcs, "start_stream")
        .pop()
        .expect("start_stream sent");
    assert_eq!(payload["advertise"], "on_live", "{payload}");
    assert_eq!(payload["crew_id"], CREW);
    assert!(payload["fps"].as_u64().is_some_and(|f| f > 0), "{payload}");
    assert!(client.host_start.is_none());
    let (failed, _) = wait_for_event(&events, "StreamFailed", LIMIT, |e| {
        matches!(e, Event::StreamFailed { .. })
    })
    .await;
    assert!(
        matches!(
            failed,
            Event::StreamFailed { role: StreamRole::Host, ref reason }
                if *reason == crate::events::StreamFailure::ServerRefused
        ),
        "{failed:?}"
    );
}

/// The stream goes live when both the capture and the SFU track are up:
/// then the UI gets `StreamStarted` and the backend `stream_live` with the
/// encode size. The sink asks for an IDR on the open track.
#[tokio::test]
async fn the_stream_goes_live_when_the_capture_and_the_track_are_up() {
    let (port, rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    let generation =
        super::streaming::stream_lifecycle_tests::install_host_start(&mut client, &sfu.endpoint);

    client
        .on_host_msg(HostMsg::StartNative {
            generation,
            result: Ok(super::streaming::stream_lifecycle_tests::native_outcome()),
        })
        .await;
    assert!(
        client.stream_session.is_none(),
        "not live before the track opens"
    );
    assert!(!events
        .try_iter()
        .any(|e| matches!(e, Event::StreamStarted { .. })));
    assert!(rpc_calls(&rpcs, "stream_live").is_empty());

    let result = join_stream_session(
        sfu.endpoint.clone(),
        "token".into(),
        SESSION.into(),
        StreamJoinRole::Host,
        0,
        Vec::new(),
        limits(),
    )
    .await
    .map(|(conn, _)| conn);
    client
        .on_host_msg(HostMsg::StartSfu { generation, result })
        .await;

    assert!(client.stream_session.is_some() && client.host_link.is_some());
    let (started, _) = wait_for_event(&events, "StreamStarted", LIMIT, |e| {
        matches!(e, Event::StreamStarted { .. })
    })
    .await;
    assert!(matches!(started, Event::StreamStarted { ref crew_id, .. } if crew_id == CREW));
    let deadline = tokio::time::Instant::now() + LIMIT;
    while rpc_calls(&rpcs, "stream_live").is_empty() {
        assert!(tokio::time::Instant::now() < deadline, "no stream_live");
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    let live = rpc_calls(&rpcs, "stream_live").remove(0);
    assert_eq!(live["crew_id"], CREW);
    assert_eq!(live["session_id"], SESSION);
    assert_eq!(
        (live["width"].as_u64(), live["height"].as_u64()),
        (Some(1280), Some(720))
    );
    // The manager runs on the sink, which now sends on the open track. The
    // manager takes the attach's IDR request itself; the rejoin test sees it.
    let sink = client.stream_host_sfu_sink.clone().expect("the live sink");
    assert!(sink.connection().is_some_and(|c| c.is_video_track_open()));
}

/// A link that goes silent (a pulled cable) shows "reconnecting" within
/// 1 s; when the pongs come back within 5 s the stream resumes on the same
/// connection, with no rejoin.
#[tokio::test]
async fn a_short_silence_shows_reconnecting_and_resumes_on_the_same_connection() {
    let (port, _rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    live_host(&mut client, &sfu).await;
    let (cmd_tx, cmd_rx) = tokio::sync::mpsc::unbounded_channel::<Command>();

    let driver = async {
        // Pongs flow first: the link is live.
        tokio::time::sleep(Duration::from_millis(600)).await;
        let silent_at = Instant::now();
        sfu.silence();
        wait_for_event(
            &events,
            "StreamReconnecting",
            Duration::from_secs(3),
            is_reconnecting_host,
        )
        .await;
        let shown_after = silent_at.elapsed();
        tokio::time::sleep(Duration::from_millis(1_500)).await;
        sfu.unsilence();
        wait_for_event(
            &events,
            "StreamResumed",
            Duration::from_secs(3),
            is_resumed_host,
        )
        .await;
        drop(cmd_tx);
        shown_after
    };
    let (_, shown_after) =
        tokio::time::timeout(LIMIT, async { tokio::join!(client.run(cmd_rx), driver) })
            .await
            .expect("the loop ends when the command channel closes");
    assert!(
        shown_after <= Duration::from_secs(1),
        "reconnecting shown {shown_after:?} after the link went silent"
    );
    assert_eq!(
        sfu.joins.lock().expect("joins").len(),
        1,
        "a short silence is no rejoin"
    );
}

/// A dropped SFU connection rejoins the same session as the host on the
/// voice schedule, with no click: the sink sends on the new connection and
/// asks for an IDR. Before stage 6 the drop was logged and the encoder sent
/// into a dead peer.
#[tokio::test]
async fn a_dropped_host_connection_rejoins_the_same_session() {
    let (port, _rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    let sink = live_host(&mut client, &sfu).await;
    let first = sink.connection().expect("the first connection");
    let (cmd_tx, cmd_rx) = tokio::sync::mpsc::unbounded_channel::<Command>();

    let driver = async {
        tokio::time::sleep(Duration::from_millis(300)).await;
        let dropped_at = Instant::now();
        sfu.drop_all.notify_waiters();
        wait_for_event(
            &events,
            "StreamReconnecting",
            Duration::from_secs(3),
            is_reconnecting_host,
        )
        .await;
        wait_for_event(
            &events,
            "StreamResumed",
            Duration::from_secs(8),
            is_resumed_host,
        )
        .await;
        let resumed_after = dropped_at.elapsed();
        drop(cmd_tx);
        resumed_after
    };
    let (_, resumed_after) =
        tokio::time::timeout(LIMIT, async { tokio::join!(client.run(cmd_rx), driver) })
            .await
            .expect("the loop ends when the command channel closes");

    let joins = sfu.joins.lock().expect("joins").clone();
    assert_eq!(joins.len(), 2, "one rejoin: {joins:?}");
    assert!(
        joins.iter().all(|(s, r, _)| s == SESSION && r == "host"),
        "the same session, as the host: {joins:?}"
    );
    let second = sink.connection().expect("the sink has a connection");
    assert!(
        !Arc::ptr_eq(&first, &second),
        "the sink moved to the new connection"
    );
    assert!(
        resumed_after < Duration::from_secs(3),
        "resumed {resumed_after:?} after the drop"
    );
    use crate::stream::sink::PacketSink as _;
    assert!(matches!(
        sink.poll_video_feedback().await.map(|f| f.kind),
        Some(crate::stream::sink::SinkVideoFeedbackKind::LocalIdrNeeded)
    ));
}

/// A link silent for 5 s (a cable out for longer) rejoins with a new
/// connection: the SFU fails a silent peer at 8 s, and libjuice cannot
/// restart ICE. The stream comes back in the same session.
#[tokio::test]
async fn a_long_silence_rejoins_with_a_new_connection() {
    let (port, _rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    live_host(&mut client, &sfu).await;
    let (cmd_tx, cmd_rx) = tokio::sync::mpsc::unbounded_channel::<Command>();

    let driver = async {
        tokio::time::sleep(Duration::from_millis(300)).await;
        sfu.silence();
        wait_for_event(
            &events,
            "StreamReconnecting",
            Duration::from_secs(3),
            is_reconnecting_host,
        )
        .await;
        // The rejoin's new connection answers: the cable is back for it.
        let deadline = tokio::time::Instant::now() + Duration::from_secs(8);
        while sfu.joins.lock().expect("joins").len() < 2 {
            assert!(
                tokio::time::Instant::now() < deadline,
                "no rejoin after 8 s of silence"
            );
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        wait_for_event(
            &events,
            "StreamResumed",
            Duration::from_secs(5),
            is_resumed_host,
        )
        .await;
        drop(cmd_tx);
    };
    tokio::time::timeout(LIMIT, async { tokio::join!(client.run(cmd_rx), driver) })
        .await
        .expect("the loop ends when the command channel closes");
    let joins = sfu.joins.lock().expect("joins").clone();
    assert!(
        joins.iter().all(|(s, r, _)| s == SESSION && r == "host"),
        "{joins:?}"
    );
    let gap = joins[1].2.duration_since(joins[0].2);
    assert!(
        gap >= Duration::from_secs(5),
        "the rejoin waited for 5 s of silence: {gap:?}"
    );
}

/// No rejoin within 30 s ends the stream with a message, and takes it back.
#[tokio::test]
async fn a_host_that_cannot_rejoin_ends_the_stream_with_a_message() {
    let (port, rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    live_host(&mut client, &sfu).await;

    client
        .apply_host_link_actions(vec![super::stream_link::LinkAction::GiveUp])
        .await;

    assert!(client.stream_session.is_none() && client.host_link.is_none());
    assert!(events.try_iter().any(|e| matches!(
        e,
        Event::StreamEnded { role: StreamRole::Host, ref reason, .. } if reason == "connection_lost"
    )));
    let deadline = tokio::time::Instant::now() + LIMIT;
    while rpc_calls(&rpcs, "stop_stream").is_empty() {
        assert!(tokio::time::Instant::now() < deadline, "no stop_stream");
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

/// Stage 6 gate: a 10 s Nakama RPC stall freezes neither END STREAM nor the
/// loop. The viewers get the end at once (the SFU `leave` goes before
/// `stop_stream`), and the loop takes the next command while `stop_stream`
/// waits. Before, END STREAM awaited `stop_stream` on the loop and sent the
/// leave after it: the viewers kept a frozen stream for the whole stall.
#[tokio::test]
async fn end_stream_and_the_loop_do_not_wait_on_a_stalled_backend() {
    let (port, rpcs) = fake_nakama(&[], &["stop_stream"], Duration::from_secs(10)).await;
    let (mut client, events) = client_for(port);
    let sfu = media_stream_sfu().await;
    live_host(&mut client, &sfu).await;
    let (cmd_tx, cmd_rx) = tokio::sync::mpsc::unbounded_channel::<Command>();

    let driver = async {
        let clicked = Instant::now();
        cmd_tx.send(Command::StopStream).expect("the loop listens");
        wait_for_event(&events, "StreamEnded", Duration::from_secs(1), |e| {
            matches!(e, Event::StreamEnded { .. })
        })
        .await;
        let ended_after = clicked.elapsed();
        // stop_stream runs on its own task: wait until the fake Nakama has
        // it, so the next command really goes in while it stalls (10 s from
        // its arrival), and the count below does not depend on scheduling.
        let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
        while rpc_calls(&rpcs, "stop_stream").is_empty() {
            assert!(
                tokio::time::Instant::now() < deadline,
                "no stop_stream request within 5 s of END STREAM"
            );
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        // The loop answers the next command while stop_stream stalls.
        cmd_tx
            .send(Command::ListAudioDevices)
            .expect("the loop listens");
        wait_for_event(&events, "AudioDevicesListed", Duration::from_secs(1), |e| {
            matches!(e, Event::AudioDevicesListed { .. })
        })
        .await;
        // The leave must not wait for the 10 s stall. 5 s proves that and
        // leaves room for a loaded machine: the full pre-push run missed 2 s
        // once while the test alone takes 1.3 s.
        let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
        while sfu.leaves.lock().expect("leaves").is_empty() {
            assert!(
                tokio::time::Instant::now() < deadline,
                "no SFU leave within 5 s of END STREAM"
            );
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        drop(cmd_tx);
        ended_after
    };
    let (_, ended_after) =
        tokio::time::timeout(LIMIT, async { tokio::join!(client.run(cmd_rx), driver) })
            .await
            .expect("the loop ends when the command channel closes");
    assert!(ended_after < Duration::from_secs(1), "{ended_after:?}");
    assert_eq!(rpc_calls(&rpcs, "stop_stream").len(), 1);
}

/// The viewer keeps its leg and its last frame on `host_reconnecting`, and
/// a dropped viewer connection is a rejoin, not an end. Before stage 6 both
/// stopped the viewer.
#[tokio::test]
async fn a_viewer_keeps_watching_through_the_hosts_hold_and_its_own_drop() {
    let (port, _rpcs) = fake_nakama(&[], &[], Duration::ZERO).await;
    let (mut client, events) = client_for(port);
    client.viewer_link = Some(super::stream_watch::ViewerLinkState {
        generation: 3,
        link: StreamLink::new(StreamRole::Viewer),
        grant: StreamGrant::new("ws://127.0.0.1:9/ws".into(), "token".into()),
        session_id: SESSION.into(),
        connected_at: Instant::now(),
        attempt: None,
        token_task: None,
        token_tried_at: None,
        ticks: 0,
        rx_access_units: 0,
        rx_changed_at: Instant::now(),
        clicked_at: None,
    });

    let hold = SfuEvent::HostReconnecting {
        user_id: "host-1".into(),
        hold_ms: 30_000,
    };
    client.on_viewer_sfu_event(&hold).await;
    let seen: Vec<Event> = events.try_iter().collect();
    assert!(
        seen.iter().any(|e| matches!(
            e,
            Event::StreamReconnecting {
                role: StreamRole::Viewer
            }
        )),
        "{seen:?}"
    );
    assert!(!seen
        .iter()
        .any(|e| matches!(e, Event::StreamWatchingStopped)));

    let drop = SfuEvent::Disconnected {
        reason: "ws_closed".into(),
    };
    client.on_viewer_sfu_event(&drop).await;
    assert!(
        client
            .viewer_link
            .as_ref()
            .is_some_and(|s| s.link.is_rebuilding()),
        "a dropped connection rejoins"
    );
    assert!(!events
        .try_iter()
        .any(|e| matches!(e, Event::StreamWatchingStopped)));

    let ended = SfuEvent::Disconnected {
        reason: "session_ended".into(),
    };
    client.on_viewer_sfu_event(&ended).await;
    assert!(client.viewer_link.is_none());
    assert!(events.try_iter().any(|e| matches!(
        e,
        Event::StreamEnded { role: StreamRole::Viewer, ref reason, .. } if reason == "host_left"
    )));
}

// --- stage 9 (streaming-quality): the hosted card's viewer count ---

fn host_viewer_events_of(events: &mpsc::Receiver<Event>) -> Vec<String> {
    events
        .try_iter()
        .filter_map(|e| match e {
            Event::StreamViewerJoined { viewer_id } => Some(format!("joined:{viewer_id}")),
            Event::StreamViewerLeft { viewer_id } => Some(format!("left:{viewer_id}")),
            _ => None,
        })
        .collect()
}

/// A viewer join and leave through the host's sink reach the UI as
/// `StreamViewerJoined` and `StreamViewerLeft` on the next host tick, once
/// each; a viewer that left while the host was away goes out on the
/// rejoin's reconcile. Before stage 9 nothing sent these events, and the
/// hosted card counted from the crew state.
#[tokio::test]
async fn the_host_tells_the_ui_of_each_viewer_join_and_leave_and_of_a_reconcile() {
    use crate::stream::sink::PacketSink as _;
    let (mut client, events) = client_for(1);
    let sink = Arc::new(SfuSink::detached());
    client.stream_host_sfu_sink = Some(Arc::clone(&sink));
    client.host_link = Some(HostLinkState {
        generation: 1,
        link: StreamLink::new(StreamRole::Host),
        grant: StreamGrant::new("ws://127.0.0.1:1/ws".into(), "token".into()),
        session_id: SESSION.into(),
        connected_at: Instant::now(),
        attempt: None,
        token_task: None,
        token_tried_at: None,
        ticks: 0,
        start_timing: None,
        reported_viewers: Default::default(),
    });

    sink.on_viewer_joined("bob").await;
    sink.on_viewer_joined("bob").await;
    sink.on_viewer_joined("carol").await;
    client.host_link_tick().await;
    assert_eq!(
        host_viewer_events_of(&events),
        ["joined:bob", "joined:carol"],
        "a second member_joined for bob is not a second viewer"
    );

    sink.on_viewer_left("bob").await;
    client.host_link_tick().await;
    client.host_link_tick().await;
    assert_eq!(host_viewer_events_of(&events), ["left:bob"], "once");

    // A rejoin whose `joined.members` no longer has carol.
    client.reconcile_host_viewers(&[]).await;
    client.host_link_tick().await;
    assert_eq!(host_viewer_events_of(&events), ["left:carol"]);
}

// --- the host's state at the viewer's channel open ---

const REPLAYED_RUNG: Rung = Rung {
    width: 854,
    height: 480,
    fps: 30,
};

/// The state of a paused host, in the order of the SFU: pause v1, pause v2,
/// rung, idle, cursor shape, cursor.
fn paused_host_state() -> Vec<Vec<u8>> {
    use crate::stream::cursor::{encode_cursor_message, CursorPacket, CursorShape};
    use crate::stream::pause::{
        idle_message, pause_message, pause_message_with_reason, PauseReason,
    };
    vec![
        pause_message(true).to_vec(),
        pause_message_with_reason(true, PauseReason::Minimized).to_vec(),
        crate::stream::controller::rung_message(REPLAYED_RUNG).to_vec(),
        idle_message(true).to_vec(),
        encode_cursor_message(&CursorPacket {
            x: 1,
            y: 2,
            visible: true,
            shape: Some(CursorShape {
                width: 2,
                height: 2,
                rgba: vec![0xFF; 16],
            }),
        }),
        encode_cursor_message(&CursorPacket {
            x: 30,
            y: 40,
            visible: true,
            shape: None,
        }),
    ]
}

/// Run a viewer test alone on the process-wide format and pointer.
fn viewer_test(test: impl std::future::Future<Output = ()>) {
    let _slot = viewer_format::TEST_SLOT
        .lock()
        .unwrap_or_else(|e| e.into_inner());
    viewer_format::reset_viewer_format();
    cursor::reset_viewer_cursor();
    tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .expect("a test runtime")
        .block_on(test);
}

/// Wait until `conn` has everything the fake SFU sends at the channel open.
async fn wait_for_replay(conn: &crate::transport::SfuConnection) {
    let deadline = tokio::time::Instant::now() + LIMIT;
    while conn.pong_age_ms() < 0 {
        assert!(
            tokio::time::Instant::now() < deadline,
            "no pong after the replay"
        );
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

/// The viewer's click, up to the report of the SFU step. The report is not
/// given to the loop yet, and the whole replay is on the connection: the
/// loop can always be later than the SFU. The decoder is replaced by none,
/// so the test needs no GPU.
async fn watch_until_joined(client: &mut Client) -> ViewerMsg {
    client
        .handle_watch_stream("host-1", SESSION, 1280, 720)
        .await;
    let (mut joined, mut decoder) = (None, false);
    while joined.is_none() || !decoder {
        let msg = tokio::time::timeout(LIMIT, client.stream_tasks.next())
            .await
            .expect("the watch steps report");
        match msg {
            StreamTaskMsg::Viewer(ViewerMsg::Decoder { generation, result }) => {
                if let Ok((viewer, cb)) = result {
                    // SAFETY: the decoder just started and nothing else has
                    // it; the callback data is free after the stop.
                    unsafe {
                        mello_sys::mello_stream_stop_viewer(
                            viewer as *mut mello_sys::MelloStreamView,
                        );
                        drop(Box::from_raw(cb as *mut FrameCallbackData));
                    }
                }
                let result = Ok((0, 0));
                client
                    .on_viewer_msg(ViewerMsg::Decoder { generation, result })
                    .await;
                decoder = true;
            }
            StreamTaskMsg::Viewer(ViewerMsg::Sfu { generation, result }) => {
                let result = match result {
                    Ok(joined) => joined,
                    Err(e) => panic!("the viewer joins the fake SFU: {e}"),
                };
                wait_for_replay(&result.0).await;
                joined = Some(ViewerMsg::Sfu {
                    generation,
                    result: Ok(result),
                });
            }
            _ => panic!("a report that is not of this watch"),
        }
    }
    joined.expect("the loop ends with the join")
}

fn pause_events(events: &mpsc::Receiver<Event>) -> Vec<(bool, String)> {
    events
        .try_iter()
        .filter_map(|e| match e {
            Event::StreamPaused { paused, reason, .. } => Some((paused, reason)),
            _ => None,
        })
        .collect()
}

fn assert_paused_host_state(client: &Client) {
    let vs = client.viewer_state.as_ref().expect("the viewer watches");
    assert!(vs.pause_slot.is_paused(), "the replayed pause is lost");
    assert_eq!(vs.pause_slot.reason().as_str(), "minimized");
    assert!(vs.pause_slot.is_host_idle(), "the replayed idle is lost");
    assert_eq!(viewer_format::viewer_format().rung, Some(REPLAYED_RUNG));
    let pointer = cursor::viewer_cursor();
    assert_eq!((pointer.x, pointer.y, pointer.visible), (30, 40, true));
    assert!(pointer.shape.is_some(), "the replayed shape is lost");
}

fn assert_no_host_state(client: &Client) {
    let vs = client.viewer_state.as_ref().expect("the viewer watches");
    assert!(!vs.pause_slot.is_paused() && !vs.pause_slot.is_host_idle());
    assert_eq!(viewer_format::viewer_format().rung, None);
    let pointer = cursor::viewer_cursor();
    assert!(!pointer.visible && pointer.shape.is_none());
}

/// The SFU sends the host's last state when the viewer's control channel
/// opens. The viewer has all of it at its first tick. Before, the callback
/// was set after the join, and a viewer of a paused stream got the pause
/// from the host's 10 s repeat.
#[test]
fn a_viewer_has_the_state_the_sfu_sends_at_the_channel_open() {
    viewer_test(async {
        let sfu = media_stream_sfu().await;
        *sfu.replay.lock().expect("replay") = paused_host_state();
        let (port, _rpcs) =
            fake_nakama_with_watch(&[], &[], Duration::ZERO, sfu.endpoint.clone()).await;
        let (mut client, events) = client_for(port);

        let joined = watch_until_joined(&mut client).await;
        client.on_viewer_msg(joined).await;
        assert_paused_host_state(&client);

        client.stream_tick().await;
        assert_eq!(
            pause_events(&events),
            [(true, "minimized".to_string())],
            "the first tick shows the pause card"
        );
        assert_paused_host_state(&client);
    });
}

/// A rejoin makes a new peer: the state the SFU sends on it arrives too.
#[test]
fn a_viewer_rejoin_has_the_state_the_sfu_sends_at_the_channel_open() {
    viewer_test(async {
        let sfu = media_stream_sfu().await;
        let (port, _rpcs) =
            fake_nakama_with_watch(&[], &[], Duration::ZERO, sfu.endpoint.clone()).await;
        let (mut client, events) = client_for(port);
        let joined = watch_until_joined(&mut client).await;
        client.on_viewer_msg(joined).await;
        client.stream_tick().await;
        assert_no_host_state(&client);

        // The host pauses while the viewer's link is gone.
        *sfu.replay.lock().expect("replay") = paused_host_state();
        let dropped = SfuEvent::Disconnected {
            reason: "ws_closed".into(),
        };
        client.on_viewer_sfu_event(&dropped).await;
        let deadline = tokio::time::Instant::now() + LIMIT;
        loop {
            assert!(tokio::time::Instant::now() < deadline, "no rejoin");
            client.stream_tick().await;
            let next =
                tokio::time::timeout(Duration::from_millis(16), client.stream_tasks.next()).await;
            let Ok(StreamTaskMsg::Viewer(msg)) = next else {
                continue;
            };
            let rejoined = match &msg {
                ViewerMsg::Rejoin {
                    result: Ok((conn, _)),
                    ..
                } => {
                    wait_for_replay(conn).await;
                    true
                }
                _ => false,
            };
            client.on_viewer_msg(msg).await;
            if rejoined {
                break;
            }
        }
        client.stream_tick().await;
        assert_paused_host_state(&client);
        assert_eq!(pause_events(&events), [(true, "minimized".to_string())]);
    });
}

/// The state of a watched stream ends with its watch: the next stream
/// starts live, with no label and no pointer.
#[test]
fn the_state_of_a_stopped_watch_does_not_reach_the_next_one() {
    viewer_test(async {
        let sfu = media_stream_sfu().await;
        *sfu.replay.lock().expect("replay") = paused_host_state();
        let (port, _rpcs) =
            fake_nakama_with_watch(&[], &[], Duration::ZERO, sfu.endpoint.clone()).await;
        let (mut client, events) = client_for(port);
        let joined = watch_until_joined(&mut client).await;
        client.on_viewer_msg(joined).await;
        assert_paused_host_state(&client);
        client.handle_stop_watching().await;
        let _ = pause_events(&events);

        sfu.replay.lock().expect("replay").clear();
        let joined = watch_until_joined(&mut client).await;
        client.on_viewer_msg(joined).await;
        client.stream_tick().await;
        assert_no_host_state(&client);
        assert!(pause_events(&events).is_empty());
    });
}

/// A watch that the user cancels after its channel opened, before the loop
/// has the join, leaves no state for the next watch.
#[test]
fn the_state_of_a_cancelled_watch_does_not_reach_the_next_one() {
    viewer_test(async {
        let sfu = media_stream_sfu().await;
        *sfu.replay.lock().expect("replay") = paused_host_state();
        let (port, _rpcs) =
            fake_nakama_with_watch(&[], &[], Duration::ZERO, sfu.endpoint.clone()).await;
        let (mut client, events) = client_for(port);
        let late = watch_until_joined(&mut client).await;
        client.handle_stop_watching().await;
        client.on_viewer_msg(late).await;
        assert!(client.viewer_state.is_none());

        sfu.replay.lock().expect("replay").clear();
        let joined = watch_until_joined(&mut client).await;
        client.on_viewer_msg(joined).await;
        client.stream_tick().await;
        assert_no_host_state(&client);
        assert!(pause_events(&events).is_empty());
    });
}

fn viewer_join(
    sfu: &MediaStreamSfu,
    slot: &Arc<PauseSlot>,
    session: Duration,
) -> impl std::future::Future<Output = Result<crate::transport::SfuConnection, String>> {
    let join = join_stream_session(
        sfu.endpoint.clone(),
        "token".into(),
        SESSION.into(),
        StreamJoinRole::Viewer(Arc::clone(slot)),
        0,
        Vec::new(),
        StreamJoinLimits {
            connect: Duration::from_secs(5),
            session,
        },
    );
    async move { join.await.map(|(conn, _)| conn) }
}

/// Wait until the fake SFU has an offer: the peer is made and the callback
/// is on it.
async fn wait_for_offer(sfu: &MediaStreamSfu) {
    let deadline = tokio::time::Instant::now() + LIMIT;
    while sfu.offers.load(Ordering::Acquire) == 0 {
        assert!(tokio::time::Instant::now() < deadline, "no offer");
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

/// The join owns the slot while it runs. A join that times out or is
/// cancelled gives it back once: no leak, no second free.
#[tokio::test]
async fn a_viewer_join_that_fails_or_is_cancelled_frees_the_slot() {
    let sfu = media_stream_sfu().await;
    sfu.ignore_offers.store(true, Ordering::Release);
    let slot = Arc::new(PauseSlot::new());

    let (result, held) = tokio::join!(
        viewer_join(&sfu, &slot, Duration::from_millis(1_500)),
        async {
            wait_for_offer(&sfu).await;
            Arc::strong_count(&slot)
        }
    );
    assert!(result.is_err(), "no answer: the join times out");
    assert_eq!(held, 2, "the peer keeps the slot during the join");
    assert_eq!(Arc::strong_count(&slot), 1, "the timeout frees the slot");

    sfu.offers.store(0, Ordering::Release);
    let task = tokio::spawn(viewer_join(&sfu, &slot, LIMIT));
    wait_for_offer(&sfu).await;
    assert_eq!(Arc::strong_count(&slot), 2);
    task.abort();
    assert!(task.await.is_err_and(|e| e.is_cancelled()));
    assert_eq!(Arc::strong_count(&slot), 1, "the cancel frees the slot");
}

/// A joined connection keeps the slot, also after its callback stopped, until
/// its peer is destroyed. Then it frees the slot.
#[tokio::test]
async fn a_viewer_connection_keeps_the_slot_until_its_peer_is_gone() {
    let sfu = media_stream_sfu().await;
    let slot = Arc::new(PauseSlot::new());
    let conn = viewer_join(&sfu, &slot, LIMIT)
        .await
        .expect("the viewer joins the fake SFU");
    assert_eq!(Arc::strong_count(&slot), 2);
    conn.stop_data_callback();
    assert_eq!(Arc::strong_count(&slot), 2, "a call can still run");

    drop(conn);
    let deadline = tokio::time::Instant::now() + LIMIT;
    while Arc::strong_count(&slot) > 1 {
        assert!(
            tokio::time::Instant::now() < deadline,
            "the teardown frees the slot"
        );
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

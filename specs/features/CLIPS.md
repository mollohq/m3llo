# CLIPS

> **Component:** Crew Memory, Clips, Crew Feed  
> **Version:** 1.0  
> **Status:** v1 In Progress (durable crew memory landed: clips, recaps and stream replays are rows of the durable ledger store, spec 16; dot-matrix waveform clip cards landed; the crew feed is the zone feed, CREW-FEED-ZONES.md; one clip key (F8): a game clip while the replay records, else a voice clip; game clips built on Windows, section 15)  
> **Depends on:** CREW-EVENT-LEDGER.md, 13-VOICE-CHANNELS.md  
> **Mockups:** m3llo-crew-feed-mockup-v4.html (populated), m3llo-crew-feed-cold-start-full.html (empty)

---

## 1. What This Is

Clips let crew members capture what just happened: someone saying something hilarious in voice chat, a clutch play while streaming, a heated argument. One tap, 30 seconds saved.

The crew feed is where clips live alongside session summaries, daily and weekly recaps, and game activity. Together they form the crew's memory.

When nobody is streaming, the center view of the app shows this feed. When someone goes live, the stream takes over. When the stream ends, the feed comes back with the session added to it. m3llo always has something to show.

Clip cards and media persist for everyone. The server deletes no clip by age or by count. Every member reads Crew history, the weeks older than the free window (CREW-FEED-ZONES.md section 7).

---

## 2. Why This Matters

Discord dumps you into a text channel. m3llo greets you with what your crew has been up to.

The goal is to make m3llo feel alive even when nobody is online. Every time someone opens the app, there's something to see: a clip from last night, a session summary, a daily recap showing who played what. The crew has a pulse.

Clips are also m3llo's primary organic growth channel. Every clip shared externally is an ad for m3llo that costs nothing. No other Discord alternative has anything like this. Revolt, Guilded, Element: all text channel clones. Crew memory is m3llo's product differentiator.

---

## 3. Clip Types

### 3.1 Voice Clip (v1)

Captured during a voice session. Audio only. Contains:

- Last 30 seconds of mixed voice audio from all participants
- Played back with a dot-matrix waveform (`DotWaveform`) and crew member avatars

Good for capturing funny conversations, heated arguments, singing, whatever happens in voice.

**Requires:** An active voice session. The client maintains a rolling disk buffer of mixed audio output.

**Hotkey:** the clip key saves the last 30 seconds from any app, a game included. There is one clip key for game clips and voice clips. The clip button does the same as the key.

The client decides the clip type in one function (`client/src/clip_key.rs`, `clip_pressed`). The key and the button both call it. It reads the replay state that core last reported (section 15.2):

| Replay state | In voice, with mic access | Result |
|---|---|---|
| Recording, Waiting, Paused | Yes or no | A game clip (`Command::CaptureGameClip`, section 15) |
| Off | Yes | A voice clip (`Command::CaptureClip`). Core makes a stream clip when the user watches a stream. |
| Off | No | No clip. The HUD toast says "Join voice to clip". |
| DiskLow, Unavailable, NoPermission | Yes | A voice clip. The HUD toast says "Voice clip saved. " and then the reason, for example "Voice clip saved. Allow Screen Recording in Settings to clip your game". |
| DiskLow, Unavailable, NoPermission | No | No clip. The HUD toast gives the reason (section 15.2). |

- The key is F8 on a new install (`DEFAULT_CLIP_KEY`). Settings, KEYBINDS changes it (specs/01-CLIENT.md, Settings tabs). It is stored as `Settings::clip_key`, in the format of `ptt_key` ("F8", "Ctrl+F8").
- A settings file from before the one clip key has a voice clip key (`clip_key`, F7) and a game clip key (`game_clip_key`, F8). On load, the value of `game_clip_key` becomes `clip_key`. The file does not keep `game_clip_key`.
- The modifiers must match the binding. F8 with Shift does not clip when the key is F8.
- The clip key has one held state. A held key makes one clip. Auto-repeat does not make more.
- KEYBINDS refuses a key that push-to-talk or the stream key uses. When push-to-talk is on and gets the clip key later, the key stays push-to-talk.
- The clip button shows the key after "CLIP 30S", in a plain box. With no key, the box is not there.
- The listener is `client/src/platform/hotkeys.rs` (`register_clip`, `clip_key_step`).

### 3.2 Stream Clip (Future)

Captured by a viewer while watching a crew member's stream. Contains:

- Last 30 seconds of stream video (H.264)
- Mixed voice chat audio from all participants during those 30 seconds
- Game audio from the stream

This is the hero clip type. A friend hits a clutch play, you tap clip, and you have a 30-second video with the gameplay AND everyone's reactions.

**Requires:** An active stream being viewed. The viewer's client maintains a rolling disk buffer of compressed video and mixed audio.

**Not in v1.** Ships in a later phase once streaming is stable.

### 3.3 Game Clip (F8)

The user's own game: the last 30 seconds of the game video, the game audio,
the crew voice and the user's mic, in one MP4. A replay buffer records while
the user plays and is in voice, also without a stream. Clip type `game`.
Built on Windows and macOS. Section 15 has the whole design.

---

## 4. Rolling Disk Buffer

Both clip types rely on a rolling buffer written to disk. The buffer holds the last 60 seconds of content, and when the user taps clip, they get the last 30 seconds from that buffer. Zero RAM overhead.

This is the same approach ShadowPlay, Medal, and OBS Replay Buffer use. Proven pattern.

### 4.1 Voice Buffer (v1)

Voice written to temp files as Opus packets, in two streams. 60 seconds of both is 1.5 MB on disk. Essentially free.

- `ClipBuffer` (`libmello/src/audio/clip_buffer.cpp`) keeps two streams, each with a 2 s RAM queue that never waits on the disk:
  - the crew mix (all voices, stream game audio), from the render thread, with the time it plays (render time plus output latency) and m3llo's volume in the Windows volume mixer;
  - the local mic after the echo canceller, from the capture thread, with its capture time.
- A writer thread encodes each queue every 20 ms as 20 ms Opus frames (48 kHz mono, 64 kbps) into a ring file of fixed 256-byte slots: a 2-byte length, the 8-byte time of the frame, the volume as a 16-bit fraction, then the packet. 60 s is 3000 slots, 768 KB per stream.
- The ring files (`voice_ring_*`, `voice_mic_*`) are in the `mello_clips` folder of the OS temp folder. They are opened delete on close (Windows) or unlinked after open (macOS, iOS, Linux), so a crash leaves no file.
- iOS runs the same buffer. The RemoteIO capture callback and the RemoteIO render source feed `AudioPipeline`, which writes both streams as on the desktop. The folder is the temp folder of the app.
- A write error turns the buffer off.

On clip capture: the buffer encodes what is still in the queues, reads the last 30 seconds of slots of both streams, decodes them, and mixes them at their own times (the Opus lookahead taken out) into a WAV. The clip flow muxes that into an MP4 container. A game clip (F8) reads the same window with `read_window`, and the mux applies the mixer volume to the crew mix (section 15.4).

### 4.2 Stream Buffer (Future)

The viewer already decodes video frames for display and receives mixed voice audio. The buffer intercepts the compressed data *before* decode and writes it to a temp file:

- Video: raw H.264 NAL units (pre-decode). 60 seconds at ~5Mbps = ~37MB on disk. Buffering compressed packets avoids re-encoding on clip capture; the clip muxes the original data directly into MP4.
- Audio: mixed voice chat + game audio, encoded as Opus packets. Negligible disk usage on top of the video stream.

Total disk footprint: ~40MB temp file.

Trade-off: the clip's start point may not align with a keyframe, so the first fraction of a second might show artifacts. Acceptable for a 30-second clip.

### 4.3 Disk I/O

Sequential write throughput needed: ~0.6MB/s for stream buffers, negligible for voice-only. Any SSD handles this without impact. Spinning HDDs handle sequential writes fine too.

### 4.4 Buffer Lifecycle

- Buffer temp file created when the user joins a voice channel or starts watching a stream
- Written to continuously as a fixed-size ring file, oldest data overwritten
- Deleted immediately when the user leaves voice or stops watching
- Location: the `mello_clips` folder of the OS temp folder. It is not a setting: the app picks the folder.
- If disk is critically full (< 100MB free), disable buffering gracefully and hide the clip button

### 4.5 Memory Impact

Near zero. The client holds a small write buffer in memory (1-2 seconds, a few hundred KB) and flushes to disk continuously. Fully consistent with m3llo's "under 80MB RAM" target.

### 4.6 GPU-Accelerated Clip Rendering (Future)

VRAM is too expensive for buffering. Disk is the right storage layer.

GPU acceleration fits the clip *render* step for share export:

```
Disk buffer (H.264 packets)
  → NVDEC / AMF / Media Foundation (GPU decode)
  → GPU compositing (branded frame, overlays, 9:16 reframe)
  → NVENC / AMF / QSV (GPU encode)
  → Final MP4 on disk
```

Not needed for v1. Becomes essential when share export ships.

---

## 5. Clip Capture Flow (v1)

v1 is quick clip only. No trim UI. User taps the clip button, last 30 seconds are grabbed immediately.

```
User taps clip button (scissors icon, bottom bar) or presses the clip key (F8)
    │
    ▼
Client reads last 30 seconds from disk buffer
    │
    ▼
Client muxes into MP4 (audio-only for voice clips)
mello-core computes the 64-bucket peak waveform from the WAV
    │
    ▼
MP4 saved to local disk immediately
    │
    ▼
Clip metadata sent to backend via RPC: post_clip
    (clip_id, crew_id, clip_type, game, participants, timestamp, duration,
     waveform = 64 u8 peaks, base64)
    │
    ▼
Backend stores metadata in crew event ledger
Pushes notification to crew: "ostkatt clipped that"
A voice clip also tells the others in the voice room (section 5.1)
Clip card appears in chat and crew feed
    │
    ▼
Background upload begins: MP4 → S3
    │
    ▼
Upload complete → backend updates clip record with storage URL
Clip is now playable by all crew members, not just the clipper
```

The clip button sits in the bottom bar alongside mic, deafen, and settings. Scissors icon in clip amber (#F59E0B) with a tinted background. Always visible when in a voice session. Not visible when not in voice. All clip-related UI uses amber/gold (#F59E0B) to visually differentiate clips from the rest of the app's accent color.

### 5.1 The Clip Notice in the Room

A voice clip keeps every voice in the room. The others in the room must know when someone clips.

- `post_clip` of a voice clip sends notification 119 (`voice_clipped`) to the members who are in the clipper's voice room of the crew now. The clipper and browser guests get none. A game clip sends none.
- Rate limit: one notice for each clipper in each room in 60 seconds. A clip in that time sends nothing. A clip with nobody else in the room does not take the limit.
- Payload: `crew_id`, `channel_id`, `clip_id`, `clipper_id`, `clipper_name`, `seconds` (the clip length, rounded to whole seconds).
- mello-core turns it into `Event::VoiceClipped { notice }` (`VoiceClipNotice`, the same fields).
- The client shows a small corner toast: "b0bben clipped the last 30 seconds". It never covers or dims the window.
- iOS shows the toast. The desktop logs the event; its toast is a later change.
- Tests: `clip_notice_test.go` (who gets it, the rate limit, a game clip, no room) and `notification_119_is_a_voice_clipped_event` in mello-core.

---

## 6. Clip Storage & Retention

### 6.1 Local

Every clip is saved to disk immediately on the clipper's machine. Always free, always permanent. The local file is the source of truth until upload completes.

The capture pipeline writes a 16-bit PCM WAV to the OS temp directory, then encodes it to MP4/AAC-LC (64 kbps) in the background before upload. Platform encoders:

- **Windows:** Media Foundation (`IMFSinkWriter` / `IMFSourceReader`)
- **macOS and iOS:** AudioToolbox (`ExtAudioFile` API, `clip_encoder_audiotoolbox.cpp`). The iOS lib builds the same file.

A 30-second voice clip encodes to ~240 KB of audio. The AudioToolbox writer adds a `free` box of about 60 KB to the file. `ClipEncoderTest` (libmello ctest, macOS) encodes a tone, checks the bit rate from the `mdat` box, and decodes it back. Encoding takes <200 ms on any modern CPU.

### 6.2 Cloud (S3-Compatible — Cloudflare R2)

Production uses **Cloudflare R2** (S3-compatible, zero egress fees). Local dev uses **RustFS** in Docker.

Upload flow:

```
Client captures WAV → encodes to MP4/AAC locally
    │
    ▼
Client calls `clip_upload_url` RPC (clip_id, crew_id), after `post_clip`
    │
    ▼
Backend checks: the caller is a crew member and the clipper of this voice clip
    │
    ▼
Backend generates presigned PUT URL (15 min TTL) via AWS SDK
Object key: crews/{crew_id}/{clip_id}.mp4
    │
    ▼
Client HTTP PUTs MP4 directly to R2/RustFS (no backend proxy)
    │
    ▼
Client calls `clip_upload_complete` RPC
Backend updates the clip's media_url in the durable clips store
    │
    ▼
Clip is now playable by all crew members via public media_url
```

The R2 bucket (`mello-clips`) has public read access. `media_url` points directly to the public endpoint — no signed download URLs needed.

**Retention:** Clip cards are durable. Each clip is a row of the durable crew ledger store (spec 16 section 3.7). The store has no cap.

- The server also writes the legacy document `crew_clips/{crew_id}`, capped at the most-recent 250 entries. The cap keeps the Nakama storage object under its 256 KB limit.
- Until the cutover of phase 1b (spec 16 section 3.8) the readers use the document, so a crew sees its newest 250 clips. After the cutover the readers use the store, and there is no cap.
- Clip media in R2 persists for everyone. There is no lifecycle deletion by age.
- A clip leaves only by the deletion rules of spec 16 section 10: its clipper deletes the account, or the crew is deleted. The media goes with it.
- Which weeks a member can open is a read rule (CREW-FEED-ZONES.md section 7). It deletes nothing.

### 6.3 Storage Costs

A 30-second voice-only MP4/AAC clip ≈ 240 KB. Per active crew per month (~20 clips): ~5 MB. Negligible at any scale. R2 has zero egress fees, so playback costs nothing regardless of how often clips are replayed. Stream clips (future) will be larger but R2's pricing remains favorable.

### 6.4 Environment Variables

| Variable | Local Dev | Production | Purpose |
|----------|-----------|------------|---------|
| `S3_ENDPOINT` | `http://s3:9000` | `https://<account>.r2.cloudflarestorage.com` | S3 API endpoint (internal) |
| `S3_PRESIGN_ENDPOINT` | `http://localhost:9000` | *(not set, falls back to S3_ENDPOINT)* | Endpoint used in presigned URLs (client-reachable) |
| `S3_BUCKET` | `mello-clips` | `mello-clips` | Bucket name |
| `S3_ACCESS_KEY` | `minioadmin` | R2 API token access key | S3 credentials |
| `S3_SECRET_KEY` | `minioadmin` | R2 API token secret key | S3 credentials |
| `S3_PUBLIC_URL` | `http://localhost:9000/mello-clips` | `https://clips.m3llo.app` | Public base URL for media_url construction |

`S3_PRESIGN_ENDPOINT` exists because in Docker, Nakama reaches RustFS via `s3:9000` (internal DNS), but presigned URLs must be reachable by the client on the host. In production (R2), the endpoint is the same for both, so this var is omitted.

See [05-GETTING-STARTED.md](../05-GETTING-STARTED.md) for R2 setup instructions.

---

## 7. Center View: Crew Feed

The center area of the app becomes contextual based on crew activity.

### 7.1 State: No Active Stream (Default)

Center shows the **Crew Feed**: five fixed zones (Stage, Board, Clips, People,
Sessions) and Crew history. The server picks what each zone holds through the
`crew_feed` RPC (section 11.4). The zones, their order and the free window
are in [CREW-FEED-ZONES.md](./CREW-FEED-ZONES.md). This section has the cards.

- **Clip card** — the standard card of the Clips carousel. Grey label, ring and dots; an unread clip wears the red tag, never a red border. Dot-matrix waveform, play ring, clip badge, duration, who clipped it, game tag, participant avatars, timestamp. Tap the wave to play from that point; drag to scrub. A voice clip is never on the Stage.
- **Game clip card** — footage of the clipper's own game, with the m3llo play button. See section 15.6. The newest game clip with a poster is on the Stage.
- **Stream preview card** — a finished stream with snapshots. Feed type `session-preview`, drawn by `SessionPreviewCard`. See [STREAM-SNAPSHOTS-CLIENT.md](./STREAM-SNAPSHOTS-CLIENT.md) sections 3.1 and 4. The best stream replay of the free window is on the Stage when no game clip is.
  - On the Stage the card is footage edge to edge, cut at the top right. A STREAM tag sits at the top left. A play ring (56 px, white outline, black disc) sits at 46 % of the height. The snapshot plays from the ring, so the card has no filled white button.
  - Bottom left: the time word in capitals ("YESTERDAY"), the streamer octagon, the streamer name, the game and "N watched". Bottom right: the length ("1 h 12 min") on a black chip. The feed shows no stream names: the Stage leads with the game.
  - In a carousel the card keeps the poster on top and a text strip under it.
- **Live stream card** — one person streaming now, drawn by `StreamCard` (`active_streams_panel.slint`). A live stream is client state (`crew_state`), not a feed entry. The client puts it on the Stage ahead of anything else. The red is the LIVE tag, not the keyline. Spec 12 section 7.9 has the card.
  - Before you watch, the newest SFU picture of the stream fills the card under black washes. Before the first picture the game's hero art fills it, else the tint and the monogram. The play ring is the action ("Watch <name>").
  - Top left: LIVE with "N WATCHING". Bottom left: the streamer octagon, the name, and under it the game's icon tile and name (the stream title when the stream is not a catalogue game).
  - While you watch, the picture is 16:9 at the card's width, over a black footer with the controls.
- **Session card** — a game, voice or stream session in the Sessions carousel. Game icon, participant avatars, duration, clip count. From the event ledger. A game session with a record shows the time under the game name, the record, and a footer with the octagons of who played, "Bob, solo" when one person did, and the length at the right.
  - A game session without a match record is the played card (`PlayedSessionCard`). The header art of the game fills the card under black washes. Without art, the card shows the tint and the game's monogram. The chip at the top left shows the kicker PLAYED, a keyline and the age of the session. At the bottom left the card shows the game name, then the duration, then the players. The duration uses StatValue: the number in Oxanium, the unit in Barlow, as in "2 m" or "2 h 05". The players row shows up to three octagons and the names; long names elide. The card keeps its cut corner and keyline, and it is not a control.
- **Live session card** (`live-session`, `LiveSessionCard`) — a game in progress, at the front of the Sessions carousel. Label NOW PLAYING with the red live pip. Red is only the pip. It shows the game art, the game name, the member octagons and "since N min". The client builds it from presence (game id, name, `started_at`) and the sensor of the viewer. It is not a ledger event.
  - One card for each game. Crewmates in the same game share one card and count from the earliest start.
  - When the game ends, the live card leaves. The session card from the ledger replaces it. The two never show together.
  - A card wide enough for the poster (420 px) draws the local poster art in place of the game tile.
- **Weekly recap** — stats summary for the week, generated weekly by a backend job. It arrives sealed on the Board and opens in the centre (section 10.2).

A card carries no note that explains it. A card shows data ("14 sessions, 31 h this week"), a label, a state or an action. "From this PC", "Monday" and "Head2head" at the right of a header are notes and do not show.

A card with no content is never sent. One rule in `crew_feed.go` (`cardHasContent`) applies to every entry: a session with no reportable minutes, a recap with nothing in it and a stream preview with no snapshots do not appear.

#### Clip card waveform

Clip cards render audio as a dot-matrix waveform (`DotWaveform` in `crew_feed.slint`): a 64-column grid of dots — 15 rows on the hero card, 9 on the standard card — driven by the stored peak data. Columns up to the playhead light with a phosphor falloff and a white snap column marks the playhead; idle cards show a ghost hairline plus a mono-font time chip. Paused playback breathes (~1.4s cycle); dot state changes fade over 120ms. Dragging scrubs with column snapping and a hover time chip; releasing on an idle card starts playback at that position. Seeks are absolute milliseconds (`seek-clip-ms`) computed against each card's own duration — the global clip duration zeroes when playback finishes and must not be used for scrubbing.

### 7.2 State: Active Stream(s)

The live stream stays in the feed, on the Stage. The other zones stay under it.

| Cards on the Stage | Layout |
|---|---|
| One | One card at the Stage's width |
| Two or three, none watched or hosted | One card of strips with one "LIVE \| N STREAMING" tag (`LiveStripsCard`) |
| Four or more, or a watched or a hosted card among them | The two-column grid |

- A stream you do not watch shows its newest SFU picture, asked for every 15 s (`stream_picture`). The client decodes only the stream you watch.
- The watched card plays in the card. Expand takes the feed area; pop out moves the picture to its own window (spec 12 section 7.9).
- Your own stream is the hosted card: "YOU ARE LIVE" and END STREAM over your game's hero art.
- `TwoStreamHero` in `stream_hero.slint` is not used in the feed. The strips card of `active_streams_panel.slint` is the two-stream hero. The crew state carries one stream today, so the app does not show the strips yet (spec 12 section 14).

Clip button captures from whatever the user is currently watching (the watched stream for stream clips, voice audio regardless).

### 7.3 State: Stream Ends

When a stream you watch or host ends, its card says ENDED for 8 s and then goes (spec 12 section 7.9). Without another live stream, the Stage shows the next item of its list (CREW-FEED-ZONES.md section 2). The stream's session goes to the Sessions zone.

### 7.4 Scroll Behavior

The feed scrolls down to load older content. When user is scrolled down and new content arrives, a "X new clips" banner appears at top (tap to scroll up). Feed does not yank the user to top automatically.

Future: ambient slow upward drift when at top and idle (screensaver mode). Pauses on interaction. Not in v1.

---

## 8. Cold Start

A new crew of one has no skeleton cells and no empty card. The zones carry
it (CREW-FEED-ZONES.md):

- the Stage has the viewer's own chips, sealed for the first 7 days
  (SEALED-REVEAL.md section 9);
- the Board is the solo board with the games of this PC;
- People has the viewer, four open seats and the red Invite button.

The first stream, clip or session takes its zone as it comes. The seats close
as members join, and the Invite button goes when the first five are complete.

---

## 9. Chat Integration

When a clip is captured, a special message card is posted to crew chat automatically:

```
┌─────────────────────────────────┐
│ ✂ ostkatt clipped that          │
│                                 │
│ [Waveform visualization]        │
│                                 │
│ Voice · 30s · ostkatt, FaiL, b0 │
│                          ▶ Play │
└─────────────────────────────────┘
```

Playable inline in chat. Tap to expand and play without switching to the crew feed.

---

## 10. Weekly Recap (v1)

A backend job runs weekly (Monday 00:00 UTC) and generates a recap from ledger data (hangout time, top game, longest session, top members) and the durable clips store (clip counts). Recaps are durable: each recap is a row of the durable crew ledger store (spec 16 section 3.7), one per week, so past recaps persist. The server also writes the legacy document `crew_recaps/{crew_id}` (no cap) during the migration.

### 10.1 Contents

- Total crew hangout time (voice + stream hours combined)
- Top game played
- Longest session (who, what game, how long)
- Number of clips captured
- Most active member
- Most clipped member

### 10.2 Presentation

The recap is part of the Board (CREW-FEED-ZONES.md section 3). NOT posted to chat. It arrives sealed: the sealed recap takes the Board at its own size, and there is no Today card that day. A click opens it in the centre with the reveal (SEALED-REVEAL.md). Back in its place, the opened week is the Week tab of the Board: hangout, clips, longest, games, the top game with its art, Most active, Most clipped and the games played. There is no full-screen view.

The centre view draws the recap card: the label and the week; hangout, clips, longest and top game with its art, two by two; Most active and Most clipped, one line each; Belts moved (two rows, "+N more" in the section header); Belts held (octagon, count, "belts"); Games played (the art tiles of the week's games, the hours in the section header). A week with no belts drops both belt sections. The card carries no control. It shows at up to 1.1 times its slot size, with the numbers counting up. A click on the scrim sends it back, open. The server sends `most_clipped`, `most_clipped_user_id`, `most_clipped_count`, `clip_of_week` (the longest clip of the week: id, title, duration, game, media) and `games_played` with `minutes` for each game. A card carries no note that explains it: no day, no source label.

---

## 11. Crew Feed Data

### 11.1 Event Ledger (Existing)

Voice sessions, stream sessions, game sessions, chat activity summaries. These are the pulse events of the crew ledger (spec 16). The server keeps every event in the durable store. The feed reads the 7-day view of the ledger. They give the session cards, the Today numbers of the Board, and the installed games of a quiet week. Clips and recaps are rows of the same store with their own types; a stream session is one row that is both the ledger event and the replay (§11.3a).

### 11.2 Clips (Durable)

Clip metadata is durable: one row per clip in the durable store, with no cap, and a legacy copy in `crew_clips/{crew_id}` (capped at most-recent 250, section 6.2). Each `StoredClip` carries:

- event_id (time-sortable, used as the pagination cursor), clip_id, clip_type (voice, game; stream in future)
- media_url (populated after S3 upload by `clip_upload_complete`)
- local_path (clipper's machine). Only the clipper's client uses it: the client compares `actor_id` with the viewer (`game_clip_fields` in `client/src/handlers/clip.rs`). Two clients on one PC share the temp folder, so a file that exists is not proof.
- a game clip also: width, height, has_voice, poster_url (section 15.8)
- participants + participant_names (at clip time)
- game (if detected via game sensing)
- duration_seconds, actor_id (clipper), ts, score
- waveform (base64 of 64 u8 peaks computed from the captured WAV at post time; empty for legacy clips, which render a placeholder pattern)

The waveform is computed once on the clipper's machine: mello-core parses the captured PCM WAV into 64 max-amplitude buckets (`waveform.rs`) and posts them base64-encoded (~88 chars) on `post_clip`. The backend validates exactly 64 decoded bytes (`validateClipWaveform`) and stores them on `StoredClip.Waveform`.

### 11.3 Recaps (Durable)

Weekly recaps are durable: one row per week in the durable store, and a legacy copy in `crew_recaps/{crew_id}` (no cap). See section 10.

### 11.3a Stream Replays (Durable)

The `stream_session` ledger event is a row of the durable store, and it is the replay. The store has no cap. A lean projection (`StoredStreamSession`: streamer, title, game, duration, peak viewers, snapshot URLs; viewer IDs dropped) is also written to the legacy document `crew_stream_sessions/{crew_id}` (capped at most-recent 150). It is upserted when a stream ends and again from the snapshot backfill job, so late-arriving snapshots land on the copy and snapshot URLs only grow. The backfill job also recreates a missing copy when ledger snapshots are already current. Until the cutover of phase 1b (spec 16 section 3.8) Crew history reads the copy. After it Crew history reads the rows. Stream replays (a `session-preview` when snapshots exist, else `session`) stay available in Crew history after they leave the 7-day view.

### 11.4 Retrieval

- `crew_feed` is the one feed RPC. It returns the zones (CREW-FEED-ZONES.md section 8): the Stage, the Board, every clip and session of the free window, People, and one page of Crew history by week. `history_before` asks for the next page. Each entry is `{ id, type, ts, data }`; `data` is the typed payload of the entry and the client keeps its own text formatting.
- `crew_catchup` RPC merges recent clips (newer than `last_seen`) into its candidate set, ranked higher than passive events.

---

## 12. Open Questions

- **Clip playback for offline clippers.** Show "waiting for upload" or skip until available?
- **Clip deletion.** Clipper can delete own clips in v1. No crew-wide moderation yet.
- **Voice clip consent.** Joining a voice channel implies consent for v1. Consider showing a notification ("ostkatt is clipping") when clip button is tapped. Legal review needed before wide EU launch.
- **Clip audio mixing.** Buffer captures clipper's playback. Muted users are not in the clip. Two people clipping the same moment get different audio. This is correct behavior.
- **Feed scroll position.** New content appears at top. "X new clips" banner for users scrolled down. Never auto-scroll.

---

## 13. v1 Scope

### Ships in v1

**Client:**
- Rolling disk buffer for voice audio in libmello
- Clip button (scissors, amber #F59E0B) in bottom bar during voice sessions
- Quick clip: single tap grabs last 30 seconds, no trim UI
- Mux voice audio to MP4, save locally
- Background upload to S3
- Clip card in chat with waveform and inline playback
- Crew feed center view: the zone feed (CREW-FEED-ZONES.md)
- Cards: clip, game clip, stream preview, session, now playing, weekly recap
- Contextual center view (feed vs active stream)
- Game clips (F8) on Windows: replay buffer, MP4, upload, card, streamed playback (section 15)

**Backend:**
- `post_clip` RPC storing clip metadata in the durable store (no cap) and in the legacy `crew_clips/{crew_id}` document (capped at most-recent 250)
- `crew_feed` RPC: the zones, and Crew history paged by week
- S3 integration for clip upload and playback URLs
- Weekly recap generation job (Monday 00:00 UTC) writing to the durable store and the legacy `crew_recaps/{crew_id}` document

### Does NOT ship in v1

- Stream clips
- Trim / clipping UI
- Share export (vertical video, branded frames, GPU rendering)
- Ambient drift animation on the feed
- Year-end recap

---

## 14. Future Phases

### Stream Clips
Rolling video+audio disk buffer on viewer side. Mux H.264 + mixed audio into MP4.

### Trim UI
60-second timeline scrubber, default 30-second selection. Quick clip remains as tap-and-hold.

### Share Export
Social-ready vertical video (9:16). Branded frame, m3llo watermark. GPU-accelerated rendering.

---

## 15. Game Clips (F8)

Built on Windows and macOS. The platform parts are in sections 15.12 and
15.12a, the open items in section 15.14.

### 15.1 What F8 Does

While the replay records, F8 saves the last 30 seconds of the user's own game as one MP4:

- the game video,
- the game audio,
- the crew voice that the user heard, and the user's own mic.

A replay buffer records while the user plays and is in voice, also when the
user does not stream. It works like a ShadowPlay replay buffer. A game clip is
clip type `game`. It is not the stream clip of section 3.2: a stream clip is a
viewer's clip of a crew member's stream.

| Key | Clip | Needs |
|---|---|---|
| F8 | Game clip while the replay records, else a voice or stream clip | A game clip: the replay records (section 15.2). A voice clip: voice, mic access (section 3.1) |

The clip key and the clip button are the only triggers. Auto highlights (a clip that game telemetry
starts) need a way to ask the user first. They are a later iteration
(section 15.14).

### 15.2 When the Replay Runs

The replay worker (`mello-core/src/client/replay.rs`) runs one replay at a
time. It records when all of these are true:

| Condition | Source |
|---|---|
| The setting "Game clips" is on. Default: on. | `Settings::game_clips_enabled` |
| The user is in voice. A game clip always has the crew voice. | The voice session |
| Game sensing reports a game | The primary game: the foreground game, else a fullscreen game, else the oldest game |
| The OS temp folder has 2 GB free | Checked every 10 s. The replay's own ring files count as free (`RING_ALLOWANCE`, 128 MB), so a start at just over 2 GB does not stop itself. |
| A hardware encoder exists | `EncoderFactory`. No software encoder (14-VIDEO-PIPELINE.md §6.7). |
| The window capture delivers frames of the game: WGC on Windows, ScreenCaptureKit on macOS | Section 15.3. The exclusive-fullscreen check does not turn the replay off: WGC window captured CS2 in exclusive fullscreen. |
| macOS: m3llo has the Screen Recording permission | `CGPreflightScreenCaptureAccess` before each start. Without it the state is `NoPermission`: the replay never asks while the user plays, the Settings section asks (section 15.10). |

| Event | Action |
|---|---|
| A game starts and the rules hold, or the user joins voice while a game runs | Start the replay. |
| The user leaves voice, the game exits, or the setting goes off | Stop. The ring files go. |
| Another game is the primary game for 10 s | The replay moves to it (`SWITCH_HOLD`, `GameHold`). An alt-tab between two games does not restart it. An exit takes effect at once. |
| The game is minimized | The capture holds and the ring keeps its content. The state is Waiting. A clip shows the last frame for the gap. |
| The free space goes under 2 GB | Stop. The state is DiskLow, and the HUD shows "Game clips are off: the disk is almost full" once. The replay starts again when the space is back. |
| The clip quality changes | The replay starts again at the new quality. |

Known limit: with two games and a window that is not a game in focus, the
primary game falls to the fullscreen or the oldest game, and after 10 s the
replay moves to it.

**The key** (`client/src/clip_key.rs`, `client/src/platform/hotkeys.rs`):

- The game clip key is the one clip key of section 3.1: F8 on a new
  install (`DEFAULT_CLIP_KEY`), stored as `Settings::clip_key`. Settings,
  KEYBINDS has one Clip row.
- KEYBINDS refuses a clip key that push-to-talk or the stream key uses. The
  stream key row refuses the clip key.
- The clip key and the stream key keep their own held state. A held key
  makes one clip.
- The key makes a game clip only while the replay records. Otherwise it
  makes a voice clip in voice (section 3.1). When the replay cannot clip,
  the HUD toast says why: "Game clips are off: the disk is almost full",
  "Clips are not available for this game", "Allow Screen Recording in
  Settings to clip your game". In voice the toast starts with "Voice clip
  saved. ".
- A clip shows "Game clip saved". A capture that fails shows "No game clip".
- The clip goes to the active crew. A user is always in a crew.

### 15.3 Capture

- **One capture per game.** The replay is a consumer of a `CaptureManager`
  (14-VIDEO-PIPELINE.md §4.8), with its own preprocessor and its own
  encoder. The stream encoder follows the network and drops its size and
  rate on a bad uplink. A clip must not get worse because of that, so the
  replay encodes with the recording intent (14-VIDEO-PIPELINE.md §6.8).
- **The ladder.** WGC window only. Never WGC monitor or DXGI: they record
  the whole monitor, with notifications and other windows. The hook only
  when a stream of the same game already uses it. The replay never injects
  the hook.
- **macOS.** ScreenCaptureKit on the game window only
  (`CaptureSourceDesc::window_only`): a window that ScreenCaptureKit does
  not list gives no capture, never the display. The game window is the
  largest normal window of the game's pid. ScreenCaptureKit delivers the
  frames at the clip quality's height in pixels, so VideoToolbox gets them at
  its own size (section 15.12a).
- **The client area.** WGC window frames are cut to the client area, so a
  windowed game has no title bar in a clip (14-VIDEO-PIPELINE.md §4.4).
- **The border.** Windows 11 hides the WGC border. Windows 10 always shows
  it, and game clips run there with it.
- **With a stream** of the same game: 12-STREAMING.md §3.7.

### 15.4 Rings and A/V Sync

Every sample carries a time on the steady clock (`mello_clock_now_us`). The
mux puts all sources on that clock.

| Source | Time of a sample |
|---|---|
| Video | The capture time of the frame |
| Game audio | Windows: the arrival time at `GetBuffer` minus the duration of the packet, as in the stream host. macOS: the process tap's input time (section 15.12a). |
| Crew mix | The render time plus the output latency: the time the user heard it. m3llo's session volume travels with it. |
| Mic | Its capture time. The voice ring keeps the mic apart from the crew mix, each with its own time anchors (section 4.1). |

| Ring | File | Content | Size |
|---|---|---|---|
| Video | `replay_video_<pid>_<n>.bin` | Annex-B access units. One segment is one GOP (1 s) and starts with an IDR plus SPS and PPS. An index per segment: byte offset, size, capture time and keyframe flag of each unit. | 40 slots of 2 s of the peak rate: 62.5 MB at 720p60, about 100 MB at 1080p60 |
| Game audio | `replay_audio_<pid>_<n>.bin` | 48 kHz stereo int16 PCM, a time anchor per 10 ms chunk | 40 s, 7.7 MB |
| Voice | The voice clip ring (section 4.1) | The crew mix and the mic as two Opus streams | 1.5 MB |

- The ring files are in the `mello_clips` folder of the OS temp folder,
  preallocated, and opened delete on close (Windows) or unlinked after open
  (macOS). A crash leaves no file.
- A GOP that is larger than its slot ends its segment early, and the ring
  asks the encoder for an IDR.
- The encode thread hands each unit to a bounded RAM queue (2 MB) and a
  writer thread writes it. A full queue drops the unit and every unit after
  it up to the next keyframe, counts them, and asks for an IDR. A disk stall
  never blocks the encoder.
- A capture pins the segments it reads. The writer skips a pinned segment.
  Two captures inside 30 s pin up to 32 of the 40 segments.

**Capture and mux:**

```
F8 ─▶ client gate ─▶ Command::CaptureGameClip ─▶ the replay worker
      ─▶ mello_replay_capture(ctx, 30 s, mp4_path, poster_path)
         1. T0 = the last keyframe at or before now minus 30 s.
         2. Pin the segments from T0. Read the voice window (read_window).
         3. Mux: video passthrough, game audio and voice mixed, AAC.
         4. Unpin. Write the poster JPEG.
      ─▶ Event::GameClipCaptured ─▶ Command::ShareGameClip ─▶ upload (15.7)
```

- Video: H.264 passthrough, no decode and no encode. Sample durations come
  from the capture times.
- Audio: one stereo Opus track at 160 kbps, 20 ms packets. Game audio and
  voice go on a 48 kHz timeline from T0. The voice is mono, center.
- Drift: each source gets a linear resample ratio from its own time anchors.
- Gaps (a minimized game, a dropped chunk) become silence at their own
  place. The audio after a gap does not move.
- Mix: game and voice at unity gain, then a limiter. Process loopback
  captures after the game's own volume and after its slider in the Windows
  volume mixer. The mux applies m3llo's session volume to the crew mix, so
  the balance is what the user heard.
- A clip is 30 to 31 s long, because it starts at a keyframe. A 30 s mux at
  5 Mbps takes under 1 s (the budget is 3 s).

### 15.5 The MP4 and the Poster

| Item | Rule |
|---|---|
| Muxer | m3llo's own writer (`replay/mp4_write.cpp`), the same on every platform. H.264 passes through: the units as 4-byte length prefixes, each at its capture time (90 kHz), the SPS and PPS of the first IDR in `avcC` and in band. The sound is Opus in ISOBMFF (libopus, `OPUS_APPLICATION_AUDIO`, VBR at 160 kbps): the `Opus` sample entry and its `dOps` box, the encoder's pre-skip as the edit list's media time, a `roll` group of 4 packets (80 ms) for a seek. Brands `isom`, `iso2`, `avc1`, `mp41`. No new dependency: libopus is in libmello already. |
| moov first | The writer knows every sample size before it writes (the ring index, the Opus packets in RAM), so it writes `ftyp`, `moov`, `mdat` in that order at once. Chunks of 0.5 s, video and sound in turn. The file goes to a part file and is renamed at the end. |
| Sound in other players | Tested on 2026-11-04 with `<video src>`: Chrome 152 and 157, the macOS 27 WebKit engine, iOS 27 and iOS 18.6 Safari (simulators), and `AVPlayer` on macOS. WebKit answers "" to `canPlayType` for Opus in MP4 and refuses it in MSE, and iOS 18.6 Web Audio does not decode it. So a web page plays a clip with `<video src>` only: it never checks `canPlayType`, never uses MSE or `decodeAudioData`. |
| Poster | The first captured frame after the press: on Windows a copy to a staging texture on the capture thread (a submit, no wait), then the map and a JPEG (WIC) on the mux worker; on macOS the capture's CVPixelBuffer, retained, and a JPEG (ImageIO). A minimized game delivers no frame: the poster is then the clip's last IDR, decoded once through the viewer's decoder (`replay_poster.cpp`). `MelloReplayClip::poster_live` says which. |
| Files | The MP4 and the poster are in `mello_clips` of the OS temp folder. They stay as the clipper's copy. |

### 15.6 The Feed Card

`GameClipCard` (`client/ui/panels/game_clip_card.slint`). A game clip card is
footage, like the stream preview card, not the waveform card.

- The poster edge to edge, one corner cut. Black washes under the text.
- Top left: the CLIP tag. An unread clip wears red.
- The m3llo play button at the center: a cut tile (top left and bottom
  right), a black wash, a white keyline, the play triangle with its back
  corners cut. Hover fills it white. It replaces the play ring over footage.
- Bottom left: the clipper octagon, the clipper name, the game. Bottom
  right: the length on a black chip ("0:31").
- The poster is up and the video is not: the card shows "uploading".
- The newest game clip with a poster in the free window is on the Stage
  (CREW-FEED-ZONES.md section 2).
- `FeedCardData` fields: `clip-kind` ("game"), `clip-poster-path`,
  `clip-uploading`, `clip-can-play`.
- Only the clipper's client uses `local_path` and the local poster
  (section 11.2). The others use `poster_url` and `media_url`.
- A click opens the player (section 15.9).

### 15.7 Upload

`mello-core/src/clip_upload/`. One worker thread at the lowest priority, one
request at a time: `post_clip`, the poster, the MP4 parts, the complete.

| Item | Rule |
|---|---|
| Order | The poster first, at once in every state, at 1 Mbps or more. The card shows the poster and "uploading" as soon as it is up. Then the MP4. |
| Body | Read from disk in writes of 16 KB. The file is never read into RAM. |
| Parts | S3 multipart in 5 MiB parts, each a presigned `UploadPart` with a signed `Content-Length`. |
| Pace | No game: no cap. A game: 3 Mbps. A stream: the stream's budget (12-STREAMING.md §3.7). A budget of 0 pauses the upload. A pause of 10 s ends the part in flight. |
| Queue | `game_clip_uploads.json` (`game_clip_uploads.<MELLO_SESSION_KEY>.json` for a second client), in the state folder (`session_store::store_dir`). One entry per clip with its upload id and its done parts, saved after each step, so a restart goes on from the last step. At most 50 entries and 7 days. Only the clipper's session uploads a clip. |
| Errors | A part that gets 403 asks for new URLs once (with `upload_id`). A 404 (the upload is gone) starts a new upload once. A refusal drops the clip from the queue. The local file stays. |

### 15.8 Backend

`backend/nakama/data/modules/game_clips.go` and `clips.go`. The voice clip
calls do not change. An empty `clip_type` is `voice`. A game clip uses three
calls in this order: `post_clip`, `clip_upload_url`, `clip_upload_complete`
(once for the poster, once for the video).

**`post_clip`.** `clip_type` is `voice` or `game`. Other values are refused.
A game clip adds `width` (1 to 7680), `height` (1 to 4320) and `has_voice`.
`clip_id` matches `[A-Za-z0-9_-]{1,64}`, because it is part of the object
keys. `StoredClip` gets `width`, `height`, `has_voice` and `poster_url`.
`post_clip` is idempotent on `clip_id` and the clipper: a retry gets the first
`event_id`. The same `clip_id` from another user is code 6.

**`clip_upload_url`** with `clip_type: "game"`:

| Request field | Rule |
|---|---|
| `clip_id`, `crew_id` | The clip is a game clip in the crew's clips document, and the caller is its clipper. |
| `poster_bytes` | 1 to 1 MiB |
| `video_bytes` | 1 to 64 MiB |
| `upload_id` | Optional. Set: new part URLs for this multipart upload, no new upload (a resume, or URLs that expired). |

| Response field | Content |
|---|---|
| `poster_upload_url` | A presigned PUT for `crews/{crew_id}/{clip_id}.jpg`. Signed headers: `Content-Type: image/jpeg`, `Content-Length` = `poster_bytes`, the `Cache-Control`. |
| `poster_url` | The public URL of the poster |
| `upload_id` | The multipart upload of `crews/{crew_id}/{clip_id}.mp4`, with `Content-Type: video/mp4` and the `Cache-Control` |
| `part_size` | 5 MiB. Every part has this size, except the last. R2 needs equal parts. |
| `parts` | One `{part_number, url, bytes}` per part. Each `url` is a presigned `UploadPart` with a signed `Content-Length`. |
| `media_url` | The public URL of the MP4 |
| `cache_control` | `public, max-age=31536000, immutable`: a clip object never changes |

The URLs expire after 1 hour. With no S3, every field is empty, as for a
voice clip.

**`clip_upload_complete`** with `clip_type: "game"`:

| `part` | Backend |
|---|---|
| `poster` | HEAD the poster: it exists, at most 1 MiB, `image/jpeg`. Set `poster_url` and push `feed_changed`. |
| `video` | `CompleteMultipartUpload` with `upload_id` and `parts` (`{part_number, etag}`). HEAD the MP4: it exists, at most 64 MiB, `video/mp4`. Set `media_url` and push `feed_changed`. An object over the cap is deleted. An upload that is gone (`NoSuchUpload`) goes on to the HEAD, so a retry after a lost answer works. |

**Cleanup.** `StartGameClipUploadCleanupJob` runs at start and each hour. It
aborts each multipart upload under `crews/` that started more than 24 h ago.
It lists with no prefix, because MinIO lists the uploads of one exact key
only.

The per-user daily clip limit and the retention of section 6.2 apply to game
clips too.

### 15.9 Playback

Playback streams the MP4 from its first bytes. It never downloads the whole
file first. The MP4 is progressive with the moov box first, so the first
range gives the index and the first frames. The same URL plays as is in a
browser `<video>` and in `AVPlayer` (section 15.5, sound in other players). There is no HLS: a single rendition
needs no playlist, and m3llo has no server transcode.

**The player in the client.** `ExpandedClipPlayer`
(`client/ui/panels/clip_player_view.slint`) opens over the feed area: play and
pause, the scrubber, BUFFERING, Space pauses, Escape closes. The picture fills
the panel. The native presenter is one per client, so a clip plays only while
no stream is watched, and a watched stream closes the clip. Commands:
`PlayGameClip`, `SetGameClipPaused`, `SeekGameClip`, `CloseGameClip`. Events:
`GameClipPlayback`, `GameClipPlaybackClosed`.

**The range reader** (`mello-core/src/clip_play/range_reader.rs`):

| Item | Rule |
|---|---|
| Ranges | 1 MiB (`CHUNK`), into a cache file in `mello_clips/play` of the OS temp folder, with a map of the ranges it has |
| Ahead | 4 ranges after the last read (`AHEAD_CHUNKS`): about 6 s at 720p60 |
| Order | A range that a read waits for comes first. |
| Give way | A range ahead in flight stops when a read waits for a range more than 4 ranges away (a seek). A range that a read waits for always completes. |
| Seek back | A read far behind the head moves the ranges ahead back to it. |
| Retries | 3. Connect timeout 10 s, request timeout 30 s. |
| Local file | The clipper plays the local file with no fetch (`LocalClip`). |

**The player in libmello** (`libmello/src/clip/clip_player.cpp`, 03-LIBMELLO.md
§3 and §7), the same on every platform:

- m3llo's own MP4 demux (`replay/mp4_demux.cpp`) reads the moov box over the
  read callback and gives each track's samples with their file offsets. It
  checks every table against the box and the file size: a clip comes from
  another user. Codecs: H.264 (`avc1`, `avc3`) and Opus. A file with
  another sound codec plays without sound.
- The demux thread reads the samples in file order, video and sound in
  turn. A read that waits for bytes asks again every 15 ms.
- The sound: libopus to 48 kHz stereo into `ClipAudioStream`, the samples
  before the edit's media time (the pre-skip) dropped.
- The sound is the clock. A video frame is released on it, through the
  stream viewer's decoder (14-VIDEO-PIPELINE.md §8.4). Windows shows it
  with the native presenter. macOS has no native presenter: the frames go
  out as RGBA (`mello_clip_player_set_frame_callback`) into the frame slot
  of a watched stream, and the client's frame timer shows them in the clip
  view (`ClipPlayerUi.frame`).
- Buffering: with sound, the state says buffering only when the sound
  stalls (`reports_buffering`). A read that waits while the sound plays on
  is a read ahead. Without sound, a read that waits is a stall. In a stall
  the picture holds and the sound pauses.
- A seek plays the video from the keyframe before the position, and the
  sound from 80 ms before it (the `roll` group), with the samples before
  the position decoded and dropped. The demux knows the byte offsets, so a
  seek reads only the ranges it needs.

Measured with the stream gate's replay lane (a 20 Mbps link with 50 ms delay,
an empty cache). The cpu lane numbers are from the Media Foundation player,
before m3llo's own demux.

| Metric | cpu lane (720p60) | hw lane (1080p60) | mac lane (1080p60) | Target |
|---|---|---|---|---|
| First frame from the start call | 528 ms | 598 ms | 487 ms | 1000 ms |
| Buffering after the first frame | 0 ms | 0 ms | 0 ms | 0 |
| Seek to 20 s | 944 ms | 493 ms | 533 ms | 1000 ms |

### 15.10 Settings

Settings, Games, GAME CLIPS. Windows and macOS.

| Control | Values | Default |
|---|---|---|
| Game clips (F8) | On, off | On |
| Clip quality | 1080p60 (8000 kbps), 720p60 (5000 kbps), 720p30 (3000 kbps) | 720p60 |

macOS: without the Screen Recording permission the section shows a
"Screen Recording" row with ALLOW (`Command::RequestGameClipPermission`).
macOS shows its prompt the first time and opens System Settings, Privacy and
Security, Screen and System Audio Recording after that. The row goes when the
replay records.

KEYBINDS has the one Clip row (section 3.1). The app picks the ring folder
(the OS temp folder). It is not a setting. There is no switch for game clips
while streaming: the rules of 12-STREAMING.md §3.7 keep the stream first.

### 15.11 Cost While the User Plays

Estimates at 720p60. The perf scenario that measures them is not built yet
(section 15.14).

| Resource | Estimate |
|---|---|
| GPU | Windows: one capture copy and one BGRA to NV12 convert per frame (0.1 to 0.3 ms). macOS: ScreenCaptureKit scales to the encode size. One hardware encode on the encoder engine. |
| CPU | Under 2 % of one core. The threads wait on events. The game audio is PCM in the ring; the Opus encode runs at the capture (30 s in under 0.2 s). |
| Process RAM | The ring index, a 2 MB write queue, the encoder buffers. At most 10 MB more than without the replay. |
| Disk | About 72 MB of ring files, fixed after the start. About 0.8 MB/s of writes. |
| Install size | No new binary. The MP4 writer and demux are m3llo's own; libopus is in libmello already. WIC (Windows) and ImageIO (macOS) are OS parts. |

### 15.12 Windows Parts

| Part | Rule |
|---|---|
| Game audio | WASAPI process loopback on the game's process tree (Windows 10 2004 or later), shared with a stream of the same game (12-STREAMING.md §3.7, F7). Endpoint loopback is not used: it records the crew voice and every other app twice. Measured on CS2 and Hearthstone (10 min each): a signal for the whole run, after the game's own volume and after its slider in the volume mixer. CS2 plays no sound in the background by default, so a clip of an alt-tabbed CS2 has no game audio, as the user heard. |
| Encoder | NVENC, tested. AMF, built and not tested on AMD hardware. QSV is off unless `MELLO_ENABLE_QSV=1`, so a PC with Intel graphics only has no game clips. |
| Exclusive fullscreen | WGC window captured CS2 in exclusive fullscreen. A game that WGC cannot see delivers no frames and gets no clips. |
| Consent | No borderless consent dialog shows: m3llo is signed. The replay asks for borderless access at its first WGC start, as the stream does. |

### 15.12a macOS Parts

| Part | Rule |
|---|---|
| Capture | ScreenCaptureKit, one `SCStream` on the game window (`initWithDesktopIndependentWindow`), behind `CaptureManager` (14-VIDEO-PIPELINE.md §4.8). Window only: a window that ScreenCaptureKit does not list gives no capture, never the display. The frames come at the clip quality's height in pixels (the window's points times its scale). Six frames in the capture's pool. A minimized game, or one on a hidden Space, gives blank or suspended frames: Waiting. A windowed game has its title bar in the clip (section 15.14). |
| Game audio | A Core Audio process tap (macOS 14.2) of the game's pid and of each descendant that has opened audio, made again when that set changes, shared with a stream of the same game (12-STREAMING.md §3.7, F7). Each packet has the tap's input time on the steady clock (`mach_absolute_time` is libc++'s steady clock on Apple). Measured on 2026-11-04 with a fake game in its own app bundle, another app and a tone from m3llo: the tap holds the game's sound at its full level and nothing of the other two. ScreenCaptureKit audio, on a window filter or on a display filter of the game's app, held the whole mix of the Mac, m3llo's own sound too (`excludesCurrentProcessAudio` on), so it is not used. Needs `NSAudioCaptureUsageDescription`. The real games of the plan are not measured yet (section 15.14). |
| Encoder | VideoToolbox, hardware only (`kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder`), the recording intent: High at auto level, the GOP in frames (`keyframe_interval` = fps), no reordering. A Mac without a hardware H.264 encoder has no game clips. |
| Mux and poster | m3llo's own writer, as on Windows (section 15.5). The poster is the capture's CVPixelBuffer, retained, as an ImageIO JPEG. |
| Player | m3llo's own player, as on Windows (section 15.9). The VideoToolbox decoder takes one access unit as one sample (an AUD or an SEI alone is not a picture). The frames reach the clip view as RGBA through the client's frame timer. |
| Stream host | The macOS stream host takes its capture from a `CaptureManager` too and encodes on its own thread, so a replay of the streamed game follows the stream's capture (F1, F2) and sheds first under overload (F3). A stream of a game takes the game's sound from the shared process tap (F7). |
| Permission | Screen Recording, checked before each start and never asked while the user plays (section 15.10). The process tap asks for the audio capture permission at its first start. |
| Key | The clip key, F8, on the CGEventTap listener. The clip key has one held state, apart from the stream key. On a Mac keyboard F8 is the play and pause key unless "Use F1, F2, etc. keys as standard function keys" is on, or the user holds fn. |
| Disk | The 2 GB rule reads `statvfs`. The ring files are preallocated (`F_PREALLOCATE`), so a full disk fails the start. The upload thread runs at the utility class. |

### 15.13 Tests

| Level | Tests |
|---|---|
| Unit (`check.sh`) | The clip key and KEYBINDS rules (`hotkeys.rs`, `clip_key.rs`), the client flow tests (`flow_tests.rs`: the key, the toasts, the settings, the card, the Screen Recording row; Windows and macOS), the replay worker rules (`replay.rs`, the free space on Windows and macOS), the game sensing rule for a fullscreen app bundle (`game_sensing.rs`), the upload worker against a local stub, the queue and the pace (`clip_upload/`), the upload budget (`upload_budget.rs`), the range reader, the Go tests (`game_clips_test.go`, `crew_feed_test.go`) |
| libmello ctest (`check-full.sh`) | `ReplayVideoRing`, `ReplayAudioRing`, `ReplayMux`, `ReplayMuxTime`, `ReplayMix`, `ReplayAvClock`, `ReplayGaps`, `ReplayLoad`, `ReplaySession`, `CaptureManager`, `SharedGameAudio`, `EncoderIntent`, `WindowCrop` (Windows), `ClipPlayer`, `ClipAudioStream`, `Mp4Write`, `Mp4Demux` (the box tree, Opus in ISOBMFF, a file from ffmpeg, cut and damaged files), `ProcessEnum`. On macOS too, except `WindowCrop`: `ReplaySession` and `ClipPlayer` with the reference clip and a fake decoder, `SharedGameAudio.OneProcessTapFeedsTwoConsumers`, `EncoderIntent.VideoToolboxRecordingHasAOneSecondGopAndNoBFrames`. By hand: `VideoPipelineMac.DISABLED_TheHostEncodesTheDisplayOnItsCaptureManager` (real display capture), `mello_sck_audio_probe` (the game audio choices). |
| Replay lane | `scripts/replay-gate.sh` (`stream-gate replay`, `tools/stream-gate/src/replay.rs`). The reference clip goes through the replay, with presses at 35, 47, 60 and 62 s. Gates in `benchmarks/baselines/replay/gates.json`: the first frame is T0 within one GOP, no frame is missing, a length of 30 to 31 s, PSNR, SSIM and VMAF floors, the game audio markers within ±20 ms of their frames. `--playback` adds the streamed playback row (`playback.rs`, `http_shim.rs`): the first frame within 1 s, no buffering, every frame in order, a seek to 20 s within 1 s. `--lane mac` runs it on macOS (VideoToolbox, the vmaf CLI from PATH at the pinned version). The QA harness runs the lane, not `check.sh`. TESTING.md has the commands. |
| Journey | `qa/journeys/feed-game-clip.ts` (FEED-12). An `e2e-game` build gives a fake game (`mello-core/src/e2e_game.rs`) whose replay records the reference clip. bob joins voice and presses F8 through `POST /clip-key` on the state port. `POST /game-clip-key` is an alias of it. bob's card shows the local poster. alice waits for the upload, plays the MP4 from local S3, pauses, seeks and closes the player. |

### 15.14 Not Built Yet

| Item | State |
|---|---|
| macOS | Built (section 15.12a). Not built or not measured: the real games (Hearthstone, World of Warcraft, a native Steam game; this Mac's only game needs Rosetta), the client area crop of a windowed game (the title bar is in the clip), a native presenter (the clip frames go through the CPU, as a watched stream's), "fn F8" in KEYBINDS when the function keys are media keys, Intel Macs, a base M-chip Mac (one encode engine for a stream and a replay), the desktop stream's audio without m3llo's own sound (a global tap that leaves out m3llo). |
| The replay sheds on the hw lane | On 2026-11-04, on the Windows test PC (RTX 3080 Ti), the replay sheds to 30 fps after NVENC's cost tiers 1 and 2, on `main` and on this branch, so the press rows miss half their frames. The GPU stays at its idle clock (P8) during the run. The cause is not known. |
| Unread first frames on hw | In 2 replay lane runs the first frames of a play did not read. The cause is not known. |
| R2 and the signed `Content-Length` | MinIO refuses a part of the wrong length. R2 is not checked. |
| Gates | The hw lane floors, the real loopback row (`tone_player.cpp` is built and not run), the remote voice check of the journey (a tone burst from the second client within ±20 ms; the mic path removes a tone, so the burst needs a path past the noise suppression), the stream and replay together case (12-STREAMING.md §3.7, F8 and G7), the perf scenario (section 15.11), the QA harness checks. |
| The upload budget | 1 Mbps and 25 % of the headroom are starting values. The G7 gate confirms or moves them. |
| Auto highlights | A second iteration. A clip that the user did not choose needs a way to ask the user first (opt in, per user or per crew). Then: a trigger and a tag on `CaptureGameClip` and `post_clip`, the poster at the marker time, 45 ring segments (a marker at round end needs 35 s back), and the CS2 adapter (`telemetry/cs2_gsi.rs`) as the first marker source. |
| Stream clips, trim | Sections 3.2 and 14. |
| A video file of a shared clip | Section 16 ships the link. A video file to post in another app is not built. |
| iOS and the web lounge | The MP4 plays in `AVPlayer` and `<video>` as is. The cards there are follow-ups. |

---

## 16. Sharing a Game Clip Outside the Crew

A member can share a game clip with a link. Anyone who has the link can watch
the clip on a page of the site. The crew keeps its clip.

### 16.1 Who Is in a Clip

| Item | Rule |
|---|---|
| The roster | At the clip key the client takes the members of its voice channel, itself first, and sends their user ids as `participants` of `post_clip`. Out of voice it sends only itself. Both clip types send it. A game clip keeps the roster in its upload queue entry, so a clip that goes up later still has it. |
| The server | `post_clip` keeps the ids that are members of the crew, each once, the clipper first, at most 64. When the members cannot be read, the clip gets no roster. A browser guest has no id on the list. `guest_heard` is true when the voice channel of the clipper holds a guest at that time. |
| Meaning | "In the clip" means in the voice channel at the clip key. A member who was muted is on the list. |
| No roster | A clip from a client before this section has no `participants`. Nobody knows who is in it. |

### 16.2 The Share

| Item | Rule |
|---|---|
| What can be shared | A game clip whose video is uploaded. A voice clip cannot. |
| Who shares | Any member of the crew, for a clip with a roster. For a clip with no roster, only its clipper. |
| The record | `clip_shares/{share_id}`, system-owned: the crew, the clip, the clipper, who shared it and when, the roster at the share, the state (`live`, `off`, `blocked`), who ended it and why, and a count of presses for each share target. |
| `share_id` | 10 random letters and digits from the server. It is not the `clip_id` and it does not hold the crew id. |
| The files | The server copies the video and the poster of the clip to `shared/{share_id}.mp4` and `shared/{share_id}.jpg` in the clips bucket, with `Cache-Control: public, max-age=300`. The address of the original holds the crew id and is cached for a year, so only a copy can be taken back. |
| One share for a clip | A second member who shares the clip gets the same link. The clip takes a link only when it has none, and the answer is read from the store that is the truth for clips (16-CREW-EVENT-LEDGER.md section 3.8). |
| The index | `clip_share_index/{crew_id}` lists the share ids of a crew. An id goes in before the clip takes the link, and a share whose index write fails does not happen: the delete of a crew and of an account find a share only there. |
| On the clip | The stored clip gets `share_id`, `shared_by`, `shared_by_name`, `shared_at` while the link is live, and `share_blocked` after a takedown. The feed reads them. |
| Who is told | The crew gets `feed_changed`. Every subscriber gets the crew event `clip_shared` with `clip_id`, `shared_by` and `in_clip` (ids only). The crew chat gets one system message at the first share in the crew. |

### 16.3 The End of a Share

| Who | What it is | After it |
|---|---|---|
| The member who shared the clip | Stop sharing (`off`) | Any member can share the clip again. The new link has a new `share_id`. The old link stays dead. |
| The clipper, a member in the clip, the owner or an admin of the crew | Take it down (`blocked`) | The clip cannot be shared again. |
| Any member, for a clip with no roster | Take it down (`blocked`) | The same. |
| The operator, after a report | Take it down (`blocked`) | The same. |

A share that was stopped still takes a takedown: a stop by the member who
shared the clip does not keep the clip shareable when a member in it, an
admin or the operator takes it down after that. Nothing changes a share
that was taken down.

An end sets the state of the record first, then deletes the two copies, then
clears the link on the clip. With no clips bucket configured an end fails
and the share stays as it is. The page answers "gone" within 60 seconds (the
page cache) and the files within 5 minutes (the cache of the copies). A copy
that somebody saved before that is not reachable.

| Event | The share |
|---|---|
| The clipper or a member in the clip deletes the account | Ends, as a takedown. The record loses the id of the user. |
| The member who shared it deletes the account | Stays. The record and the clip lose the id of the user. |
| The crew is deleted | Every share of the crew goes: the copies, the records, the index of the crew. |
| A member leaves the crew | Stays. |

### 16.4 The RPCs

| RPC | Caller | Request and answer |
|---|---|---|
| `clip_share` | A member | `{crew_id, clip_id}` → `{share_id, url, shared_by, shared_at}`. A clip with a live link answers with that link. |
| `clip_unshare` | A member | `{crew_id, clip_id}` → `{success, state: "off" \| "blocked"}`. A clip with no link answers with its state and no error. |
| `clip_share_used` | A member | `{share_id, target, client}`. Counts one press of a share target (`copy`) on a client (`desktop`, `ios`). |
| `resolve_clip_share` | The site, server-to-server | `{share_id}` → `{clipper_name, crew_name, game, duration_seconds, width, height, media_url, poster_url, ts}`. No user id, no crew id, no roster. |
| `report_clip_share` | The site, server-to-server | `{share_id}`. Records a report of kind `clip` in `media_reports`. A share has at most one open report. |

The error codes of the client RPCs: `CLIP_NOT_SHAREABLE` (a voice clip, or the
video is not uploaded), `CLIP_SHARE_CLIPPER_ONLY` (no roster, and the caller
is not the clipper), `CLIP_SHARE_BLOCKED`, `CLIP_UNSHARE_NOT_ALLOWED` (the
caller did not share the clip, is not in it and is not an admin),
`CLIP_NOT_FOUND`, `NOT_A_MEMBER`. The two site RPCs answer `CLIP_SHARE_GONE`
for a share that ended, for an id that was never a share and for an id of a
wrong form: the three are the same answer.

The address of the link is `{site}/c/{share_id}`. The site address comes from
the environment variable `MELLO_SITE_URL`, with `https://m3llo.app` as the
default.

### 16.5 The Client

| Part | Rule |
|---|---|
| SHARE | In the bar of the clip player, for a clip the member may share and for a clip that has a link. |
| The share dialog | The poster, the clipper, the game and the day, and "In this clip" with the first three members of the roster and a count of the rest. One line: "Anyone with the link can watch it". COPY LINK calls `clip_share`, writes the address from the answer to the clipboard and turns to "Copied". A clip with a link shows the link, who shared it and the day. |
| The way back | STOP SHARING for the member who shared the clip, one press. TAKE IT DOWN for the clipper, a member in the clip and an owner or admin, and for every member when the clip has no roster. It needs a second press: it ends the link for good. A member with no part in the clip sees the link and no way back. |
| The clip card | SHARED OUTSIDE beside the CLIP tag while the link is live. A press on it opens the share dialog. TAKEN DOWN after a takedown, with no press. |
| The toast | A member who is in a clip that another member shares gets a toast in the top right corner of the window, in the open crew: "{name} shared a clip you're in", with VIEW. It has no scrim, takes no focus and closes after 12 seconds. VIEW opens the share dialog of the clip. |
| The player | The clip pauses while the dialog is open. On Windows the native picture of the clip hides while the dialog is open, because it would cover the dialog. |

### 16.6 The Page

The site renders `/c/{share_id}` from `resolve_clip_share`. The page plays the
clip with a plain `<video>` on the file. It starts muted, with a button for
the sound. Chats get a picture card of the clip. Discord plays the clip in
the chat. The page has "Report this clip", which calls `report_clip_share`.
The page shows the clipper and the crew by name, and no other member.

### 16.7 Tests

| Level | Where |
|---|---|
| Go | `clip_participants_test.go`, `clip_share_test.go`, `clip_share_site_test.go`, and `clip_share_live_test.go` for the copy and the delete against the local MinIO (`MELLO_S3_LIVE=1`). |
| Rust | `clip_upload` (the roster of the post, an old queue entry), `flow_tests/clip_share.rs` (the dialog, the way back, the card, the toast), `flow_tests.rs` (the roster of both clip types). |

### 16.8 Not Built Yet

| Item | State |
|---|---|
| A push to the phone of a member in a shared clip | Not built. The toast is on the desktop client. |
| The toast for a crew that is not open | Not built: the client has the member names and the feed of the open crew only. |
| The share on the phone, a video file for other apps | Not built. |
| Copies with no record | A crash between the copy and the record leaves a copy under `shared/` that nothing lists. No scan removes it yet. |
| The picture of the clip under the dialog on Windows | The hide is built. It is not checked on a Windows PC. |

---

*See CREW-EVENT-LEDGER.md for the underlying data layer. See SIDEBAR-REDESIGN.md for the companion sidebar changes.*

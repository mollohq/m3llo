use serde::{Deserialize, Serialize};

use crate::presence::{Activity, PresenceStatus};
use crate::voice::NsMode;

fn default_preset() -> u32 {
    2
} // Medium

fn default_clip_seconds() -> f32 {
    30.0
}

/// What a report names (`report_content`, field `kind`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ReportKind {
    /// A person: the avatar, the name, the voice.
    User,
    /// One chat message.
    Message,
    /// One clip.
    Clip,
    /// The crew: its name, avatar, banner or an emoji.
    Crew,
}

impl ReportKind {
    /// The wire name.
    pub fn as_str(self) -> &'static str {
        match self {
            ReportKind::User => "user",
            ReportKind::Message => "message",
            ReportKind::Clip => "clip",
            ReportKind::Crew => "crew",
        }
    }
}

/// Why the user reports (`report_content`, field `reason`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ReportReason {
    /// Spam.
    Spam,
    /// Harassment or bullying.
    Harassment,
    /// Sexual content.
    Sexual,
    /// Violence or threats.
    Violence,
    /// Hate.
    Hate,
    /// Something else.
    Other,
}

impl ReportReason {
    /// The wire name.
    pub fn as_str(self) -> &'static str {
        match self {
            ReportReason::Spam => "spam",
            ReportReason::Harassment => "harassment",
            ReportReason::Sexual => "sexual",
            ReportReason::Violence => "violence",
            ReportReason::Hate => "hate",
            ReportReason::Other => "other",
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "type", content = "data")]
pub enum Command {
    TryRestore,
    DeviceAuth {
        device_id: String,
    },
    Login {
        email: String,
        password: String,
    },
    LinkEmail {
        email: String,
        password: String,
    },
    Logout,
    /// Permanently delete the signed-in account, then clear the local session.
    ///
    /// Irreversible. Crews the account owns are **not** removed — send
    /// [`Command::DeleteCrew`] first if they should go too, otherwise they
    /// outlive the account as empty groups.
    DeleteAccount,

    // Social auth (login screen — creates or logs into account)
    AuthSteam,
    AuthGoogle,
    AuthTwitch,
    AuthDiscord,
    /// Authenticate (login or create) with an Apple identity token (JWT) obtained
    /// natively on the client. Desktop has no native flow → sends an empty token.
    AuthApple {
        identity_token: String,
    },
    /// Authenticate (login or create) with a Google id_token obtained natively on
    /// the client (iOS). Sign-in counterpart to `LinkGoogleToken` — no browser flow.
    AuthGoogleToken {
        id_token: String,
    },
    /// Authenticate (login or create) with a custom-provider token (Discord/Twitch)
    /// obtained natively on the client (iOS). Sign-in counterpart to `LinkCustomToken`.
    AuthCustomToken {
        token: String,
        provider: String,
    },

    // Social link (onboarding step 3 — links identity to existing device account)
    LinkGoogle,
    LinkDiscord,
    /// Link a Steam identity (OpenID) to the current device account.
    ///
    /// Distinct from [`Command::AuthSteam`], which *signs in* with `create=false`
    /// and therefore fails for anyone who has not linked Steam before. Onboarding
    /// sent that one because this did not exist.
    LinkSteam,
    /// Link a Twitch identity (OAuth) to the current device account. Same gap as
    /// [`Command::LinkSteam`].
    LinkTwitch,
    /// Link an Apple identity (native identity token) onto the current session.
    LinkApple {
        identity_token: String,
    },
    /// Link a Google identity using an id_token obtained natively on the client
    /// (iOS ASWebAuthenticationSession). Mirrors `LinkGoogle` but skips the in-core
    /// browser flow. Falls back to authenticate if already linked elsewhere.
    LinkGoogleToken {
        id_token: String,
    },
    /// Link a custom-provider identity (Discord, Twitch) using a token obtained
    /// natively on the client. Falls back to authenticate if already linked.
    LinkCustomToken {
        token: String,
        provider: String,
    },

    // Onboarding
    DiscoverCrews {
        #[serde(default)]
        cursor: Option<String>,
    },
    FinalizeOnboarding {
        /// Stable per-install device identity. **Must** be the same value on
        /// every attempt: it is what makes finalize idempotent. A fresh id here
        /// authenticates as a new device and Nakama creates another account.
        device_id: String,
        /// The invite code of the link that opened a fresh install. When set,
        /// finalize joins that crew with `join_by_invite_code`: the code is
        /// the authorization, so a private crew works too. It wins over
        /// `crew_id` and `crew_name`.
        #[serde(default)]
        invite_code: Option<String>,
        crew_id: Option<String>,
        crew_name: Option<String>,
        #[serde(default)]
        crew_description: Option<String>,
        #[serde(default)]
        crew_open: Option<bool>,
        #[serde(default)]
        crew_avatar: Option<String>,
        display_name: String,
        #[serde(default)]
        avatar_data: Option<String>,
        #[serde(default)]
        avatar_format: Option<String>,
        #[serde(default)]
        avatar_style: Option<String>,
        #[serde(default)]
        avatar_seed: Option<String>,
    },
    LoadMyCrews,
    JoinCrew {
        crew_id: String,
    },
    CreateCrew {
        name: String,
        #[serde(default)]
        description: String,
        #[serde(default)]
        open: bool,
        #[serde(default)]
        avatar: Option<String>,
        #[serde(default)]
        invite_user_ids: Vec<String>,
    },
    FetchCrewAvatars {
        crew_ids: Vec<String>,
    },
    FetchUserAvatar {
        user_id: String,
    },
    FetchUserAvatars {
        user_ids: Vec<String>,
    },
    SearchUsers {
        query: String,
    },
    JoinByInviteCode {
        code: String,
    },
    ResolveCrewInvite {
        code: String,
    },
    CreateInviteCode {
        crew_id: String,
    },
    SelectCrew {
        crew_id: String,
    },
    /// End the membership of the user in `crew_id`. The crew does not need
    /// to be the active crew. A leave of the active crew also ends the call
    /// and closes the chat channel; a leave of another crew changes neither.
    LeaveCrew {
        crew_id: String,
    },
    SendMessage {
        /// The composer text, with mentions written as `@name`.
        content: String,
        #[serde(default)]
        reply_to: Option<String>,
        /// The members the user picked from mention autocomplete. The core
        /// turns each picked `@name` in `content` into a `<@user_id>` token.
        #[serde(default)]
        mentions: Vec<crate::chat::MentionRef>,
    },
    /// Register this device for remote push (spec 23 §3). Best-effort: a
    /// failed RPC is logged. The core keeps the token so `Logout` can remove it.
    RegisterPushToken {
        token: String,
        /// `"ios"` or `"android"`.
        platform: String,
        /// `"production"` or `"sandbox"` (APNs). Defaults to production.
        #[serde(default)]
        environment: Option<String>,
    },
    /// Looking to play: ask the crew, or the picked members, if they are up
    /// for a game (specs/features/LOOKING-TO-PLAY.md section 3). No `member_ids` asks
    /// everyone. The answer is `Event::LookingToPlayUpdated`, or
    /// `Event::LookingToPlayFailed`.
    LookingToPlayAsk {
        crew_id: String,
        #[serde(default)]
        game: Option<crate::looking_to_play::AskGame>,
        #[serde(default)]
        member_ids: Vec<String>,
    },
    /// Answer an ask: In, In 15, In 30 or Not now.
    LookingToPlayAnswer {
        ask_id: String,
        answer: crate::looking_to_play::Answer,
    },
    /// Close the user's own ask.
    LookingToPlayCancel {
        ask_id: String,
    },
    /// Load the user's push switches for a crew (specs/features/LOOKING-TO-PLAY.md
    /// section 4). The answer is `Event::PushPrefsLoaded`.
    LoadPushPrefs {
        crew_id: String,
    },
    /// Set one or both push switches of a crew. A switch that is `None` keeps
    /// its value. The answer is `Event::PushPrefsLoaded` with the new state,
    /// or `Event::PushPrefsFailed`.
    SetPushPrefs {
        crew_id: String,
        #[serde(default)]
        messages: Option<bool>,
        #[serde(default)]
        looking_to_play: Option<bool>,
    },
    /// The app window's state, sent periodically by the UI (spec 23 §6.2). The
    /// core combines it with voice, stream and game state into one "active"
    /// flag and reports changes to the server.
    SetWindowActivity {
        /// Desktop: the window is visible and focused. iOS: the app is in the foreground.
        foreground: bool,
        /// Seconds since the last system-wide keyboard or mouse input (0 if unknown).
        #[serde(default)]
        input_idle_secs: u64,
    },
    SendGif {
        gif: crate::chat::GifData,
        #[serde(default)]
        body: String,
    },
    EditMessage {
        message_id: String,
        /// The edited text, with mentions written as `@name`.
        new_body: String,
        /// The message's existing mentions plus any new picks. See `SendMessage::mentions`.
        #[serde(default)]
        mentions: Vec<crate::chat::MentionRef>,
    },
    DeleteMessage {
        message_id: String,
    },
    /// Put one encoded image on the chat bucket. The client has resized and
    /// re-encoded it; `bytes` is the file as it will be stored.
    UploadChatImage {
        attachment_id: String,
        mime: String,
        width: u32,
        height: u32,
        #[serde(with = "serde_bytes_b64")]
        bytes: Vec<u8>,
    },
    /// Send an image message with the uploaded images and a caption.
    SendImages {
        images: Vec<crate::chat::ImageData>,
        content: String,
        #[serde(default)]
        reply_to: Option<String>,
        #[serde(default)]
        mentions: Vec<crate::chat::MentionRef>,
    },
    /// Remove the objects of a deleted image message from the bucket. Only
    /// the uploader's own keys are accepted by the server.
    DeleteChatImages {
        urls: Vec<String>,
    },
    /// Add (or remove) the user's reaction under `emoji` on a message of the
    /// crew on screen.
    ReactToMessage {
        message_id: String,
        emoji: String,
        add: bool,
    },
    /// The user has seen `message_id` in `crew_id`: store the read cursor.
    MarkChatRead {
        crew_id: String,
        message_id: String,
        time: String,
    },
    LoadHistory {
        cursor: Option<String>,
    },
    SearchGifs {
        query: String,
    },
    LoadTrendingGifs,
    JoinVoice {
        channel_id: String,
    },
    LeaveVoice,
    VoiceSpeaking {
        speaking: bool,
    },
    SetMute {
        muted: bool,
    },
    SetPushToTalk {
        enabled: bool,
    },
    SetDeafen {
        deafened: bool,
    },
    BroadcastMuteState {
        muted: bool,
        deafened: bool,
    },
    CheckMicPermission,
    RequestMicPermission,
    ListAudioDevices,
    SetCaptureDevice {
        id: String,
    },
    SetPlaybackDevice {
        id: String,
    },
    SetEchoCancellation {
        enabled: bool,
    },
    SetEchoSuppression {
        enabled: bool,
    },
    SetAgc {
        enabled: bool,
    },
    SetNoiseSuppression {
        enabled: bool,
    },
    SetNsMode {
        mode: NsMode,
    },
    SetTransientSuppression {
        enabled: bool,
    },
    SetHighPassFilter {
        enabled: bool,
    },
    SetInputVolume {
        volume: f32,
    },
    SetOutputVolume {
        volume: f32,
    },
    /// Playback volume of one remote member (spec 10 section 8). `peer_id` is
    /// the member's user id (the SFU names voice tracks after it). `volume`:
    /// 0.0 silent, 1.0 unity, up to 2.0.
    SetPeerVolume {
        peer_id: String,
        volume: f32,
    },
    /// Input sensitivity of the speech gate (spec 10 section 8). `auto`: the
    /// gate tracks the ambient noise floor. Otherwise it opens when the raw
    /// microphone level reaches `db` dBFS (-100..0).
    SetInputSensitivity {
        auto: bool,
        db: f32,
    },
    /// The bitrate of the joined voice channel in kbps: the top rung of the
    /// encoder ladder (spec 10 section 4.6). The client sends it when a
    /// channel update changes the joined channel's bitrate; a join applies
    /// the bitrate of the `voice_join` response without it.
    SetVoiceChannelBitrate {
        kbps: u32,
    },
    SetLoopback {
        enabled: bool,
    },
    StartVoiceCaptureInject,
    InjectCaptureFrame {
        samples: Vec<i16>,
    },
    StopVoiceCaptureInject,
    SetDebugMode {
        enabled: bool,
    },
    /// Toggle diagnostic capture: raises libmello log verbosity and writes
    /// per-frame audio stats to the log so a user can self-capture a repro.
    /// The client side bumps the Rust log filter + slices/uploads the file.
    SetDiagnosticCapture {
        enabled: bool,
    },
    /// Upload a sliced diagnostic log file to private storage via a presigned
    /// URL. Driven by the client after it stops a capture and writes the slice.
    UploadDiagnosticLog {
        local_path: String,
        capture_id: String,
    },
    UpdateProfile {
        display_name: String,
        avatar_data: Option<String>,
        avatar_format: Option<String>,
        avatar_style: Option<String>,
        avatar_seed: Option<String>,
    },
    /// The UI language of the client (BCP 47: `sv`, `pt-BR`, `en`), for the
    /// account (`lang_tag`). The core writes it when the account has another
    /// tag. Sent after sign-in and when the language setting changes.
    SetAccountLanguage {
        lang_tag: String,
    },

    // --- Streaming ---
    ListCaptureSources,
    StartThumbnailRefresh,
    StopThumbnailRefresh,
    StartStream {
        crew_id: String,
        #[serde(default)]
        title: String,
        #[serde(default)]
        capture_mode: String,
        #[serde(default)]
        monitor_index: Option<u32>,
        #[serde(default)]
        hwnd: Option<u64>,
        #[serde(default)]
        pid: Option<u32>,
        /// Quality preset index: 0=Ultra, 1=High, 2=Medium, 3=Low, 4=Potato
        #[serde(default = "default_preset")]
        preset: u32,
        /// Game executable name (e.g. "Heaven.exe"), for logging only.
        /// Empty when the source is not a game.
        #[serde(default)]
        exe: String,
        /// Catalogue identity of the process `pid`, for the hook policy
        /// decision. It must come from the same `stream_games` row as `pid`.
        /// 0 when unknown, which is never hooked.
        #[serde(default)]
        igdb_id: u32,
    },
    StopStream,
    // --- Facecam: the camera in the hosted stream ---
    /// The cameras of this computer. Answer: `Event::CamerasListed`.
    ListCameras,
    /// The Facecam switch. On: the camera is in the stream this client
    /// hosts, now or when one starts. Never saved: off at each app start.
    SetFacecam {
        on: bool,
    },
    /// Where the camera sits in the game picture (`CameraPlace`).
    SetFacecamPlace {
        spot: u32,
        size: u32,
    },
    /// The camera to use. Empty: the first one.
    SetCameraDevice {
        id: String,
    },
    /// Head following: the camera square keeps the head in its middle.
    /// The setting is the client's; the default is on.
    SetCameraFollowHead {
        follow: bool,
    },
    /// A preview of the camera is on screen, or is gone. While one is
    /// open the camera is open and `facecam::preview_slot` gets pictures.
    SetCameraPreview {
        open: bool,
    },
    /// macOS: the user pressed ALLOW on the Camera row. Shows the camera
    /// question of macOS when the user was not asked yet; after a "no" it
    /// opens the Camera list of System Settings. Nothing else asks.
    /// Answer: `Event::CameraPermissionChanged`.
    RequestCameraPermission,
    WatchStream {
        host_id: String,
        #[serde(default)]
        session_id: String,
        #[serde(default)]
        width: u32,
        #[serde(default)]
        height: u32,
    },
    StopWatching,
    /// Fetch the newest SFU picture of a live stream, for the card before
    /// you watch. Replies with `Event::StreamPictureLoaded`.
    FetchStreamPicture {
        #[serde(default)]
        crew_id: String,
        #[serde(default)]
        session_id: String,
    },
    // --- stage 9 (streaming-quality): the stream card's controls ---
    /// The volume of the watched stream's game audio, for this user only:
    /// 0.0 silent (the card's mute), 1.0 unity, up to 2.0. libmello keeps
    /// it on the view; the card sends it again when a new watch starts.
    SetStreamAudioVolume {
        gain: f32,
    },
    // --- end stage 9 ---

    // --- Crew admin ---
    UpdateCrew {
        crew_id: String,
        #[serde(default)]
        name: Option<String>,
        #[serde(default)]
        description: Option<String>,
        #[serde(default)]
        avatar: Option<String>,
        #[serde(default)]
        open: Option<bool>,
        #[serde(default)]
        invite_policy: Option<String>,
    },
    DeleteCrew {
        crew_id: String,
    },
    ChangeCrewRole {
        crew_id: String,
        user_id: String,
        new_role: i32,
    },
    /// Remove a member from the crew (`kick_crew_member`). With `ban` the
    /// user also cannot join the crew again, by code or by open join. An old
    /// payload without `ban` is a plain kick.
    KickCrewMember {
        crew_id: String,
        user_id: String,
        #[serde(default)]
        ban: bool,
    },

    // --- Moderation (specs/features/MODERATION.md) ---
    /// Report a person, a message, a clip or the crew to the m3llo operator
    /// (`report_content`). The server keeps a copy of what was reported.
    ReportContent {
        crew_id: String,
        kind: ReportKind,
        reason: ReportReason,
        /// The reported person, for `ReportKind::User`.
        #[serde(default)]
        target_user_id: Option<String>,
        /// The reported chat message, for `ReportKind::Message`.
        #[serde(default)]
        message_id: Option<String>,
        /// The reported clip, for `ReportKind::Clip`.
        #[serde(default)]
        clip_id: Option<String>,
        /// For `ReportKind::Crew` only: `banner` or `emoji` reports that
        /// image of the crew. None reports the crew name and avatar.
        #[serde(default)]
        media: Option<String>,
        /// The emoji name, with `media` `emoji`.
        #[serde(default)]
        emoji: Option<String>,
        /// Free text from the reporter, at most 500 characters.
        #[serde(default)]
        note: Option<String>,
    },
    /// Block a user (`block_user`). The core then hides what the user makes
    /// and silences the user in voice.
    BlockUser {
        user_id: String,
    },
    /// Unblock a user (`unblock_user`).
    UnblockUser {
        user_id: String,
    },
    /// Load the blocked list again (`blocked_list`). Login loads it too.
    LoadBlocked,
    /// Load the users the crew banned (`crew_bans`). Owner or admin.
    LoadCrewBans {
        crew_id: String,
    },
    /// Lift the ban of a user from the crew (`unban_crew_member`). Owner or
    /// admin. The user can join again.
    UnbanCrewMember {
        crew_id: String,
        user_id: String,
    },

    // --- Voice channels CRUD ---
    CreateVoiceChannel {
        crew_id: String,
        name: String,
    },
    RenameVoiceChannel {
        crew_id: String,
        channel_id: String,
        name: String,
    },
    DeleteVoiceChannel {
        crew_id: String,
        channel_id: String,
    },
    /// Change a channel's bitrate (`channel_update` RPC, spec 13 section
    /// 4.1). 24 to 96 kbps.
    UpdateVoiceChannelBitrate {
        crew_id: String,
        channel_id: String,
        bitrate_kbps: u32,
    },

    // --- Presence & crew state ---
    UpdatePresence {
        status: PresenceStatus,
        #[serde(default)]
        activity: Option<Activity>,
    },
    SetActiveCrew {
        crew_id: String,
    },
    SubscribeSidebar {
        crew_ids: Vec<String>,
    },
    /// Read the sidebar state of the crews again (`crew_state_get_sidebar`).
    /// It does not change the active crew or the subscriptions.
    RefreshSidebarCrews {
        crew_ids: Vec<String>,
    },

    // --- Clips ---
    StartClipBuffer,
    StopClipBuffer,
    CaptureClip {
        #[serde(default = "default_clip_seconds")]
        seconds: f32,
    },
    /// F8: the last 30 s of the game, from the replay buffer, as an MP4 with
    /// a poster (CLIPS.md 15.4). Runs on the replay worker thread.
    CaptureGameClip,
    /// macOS: the Settings section asks for the Screen Recording permission.
    /// macOS shows its prompt the first time and opens System Settings after
    /// that. Nothing elsewhere.
    RequestGameClipPermission,
    /// The Settings section "Game clips" (CLIPS.md 15.10). Sent at
    /// startup, on each change and on reset. Off stops the replay and
    /// deletes its ring.
    SetGameClips {
        enabled: bool,
        #[serde(default)]
        quality: crate::events::GameClipQuality,
    },
    /// Play a game clip in the player (CLIPS.md 15.9): its URL, or
    /// the clipper's own file. Not while a stream is watched.
    PlayGameClip {
        source: String,
    },
    SetGameClipPaused {
        paused: bool,
    },
    SeekGameClip {
        position_ms: u64,
    },
    CloseGameClip,
    /// Post a captured game clip to the crew and upload it in the background
    /// (CLIPS.md 15.7). The fields are those of `GameClipCaptured`.
    ShareGameClip {
        crew_id: String,
        clip_id: String,
        path: String,
        poster_path: String,
        duration_seconds: f32,
        width: u32,
        height: u32,
        #[serde(default)]
        game_name: String,
        /// Who was in the voice channel at the clip key, the clipper too:
        /// user ids. The server keeps the crew members of it.
        #[serde(default)]
        participants: Vec<String>,
    },
    PostClip {
        crew_id: String,
        clip_id: String,
        duration_seconds: f64,
        #[serde(default)]
        local_path: String,
        #[serde(default)]
        waveform: String,
        /// As `ShareGameClip::participants`.
        #[serde(default)]
        participants: Vec<String>,
    },
    /// Make the link that shows a game clip to people outside the crew
    /// (CLIPS.md 16). A clip that has a link answers with it.
    CreateClipLink {
        crew_id: String,
        clip_id: String,
    },
    /// End the link of a game clip. The server decides what it is: the
    /// member who shared the clip stops it, a member in the clip or an admin
    /// takes it down for good.
    EndClipLink {
        crew_id: String,
        clip_id: String,
    },
    /// Count one press of a share target (`copy`), for the funnel.
    ClipLinkUsed {
        share_id: String,
        target: String,
    },
    UploadClip {
        crew_id: String,
        clip_id: String,
        wav_path: String,
    },
    PlayClip {
        path: String,
    },
    PauseClip,
    ResumeClip,
    SeekClip {
        position_ms: u32,
    },
    StopClipPlayback,
    // --- Crew quests gifts (plans/crew-quests.md section 4) ---
    /// Set the crew banner to the wide art of a game (art Worker id).
    SetCrewBannerGame {
        crew_id: String,
        game_id: String,
    },
    /// Upload a banner image and set it. The client has cropped it to
    /// 1200 by 630 and encoded it as a JPEG.
    UploadCrewBanner {
        crew_id: String,
        #[serde(with = "serde_bytes_b64")]
        jpeg: Vec<u8>,
    },
    ClearCrewBanner {
        crew_id: String,
    },
    /// Is this invite name free for the crew? Answers `InviteNameChecked`.
    CheckInviteName {
        crew_id: String,
        name: String,
    },
    SetInviteName {
        crew_id: String,
        name: String,
    },
    /// Show (`hidden` false) or hide the user's own OG badge in every crew
    /// (`set_og_badge_hidden`). The active crew loads its state again.
    SetOgBadgeHidden {
        hidden: bool,
    },
    /// Upload an emoji image (square, 128 px) and add it as `:name:`.
    UploadCrewEmoji {
        crew_id: String,
        name: String,
        mime: String,
        #[serde(with = "serde_bytes_b64")]
        bytes: Vec<u8>,
    },
    RemoveCrewEmoji {
        crew_id: String,
        name: String,
    },
    /// The invite link was copied: for the funnel, once per crew.
    ReportInviteCopied {
        crew_id: String,
    },
    /// Fetch an image from the media bucket (a banner, a crew emoji).
    /// Answers `MediaImageLoaded`.
    FetchMediaImage {
        url: String,
    },
    /// The crew feed: the zones and the first page of Crew history.
    LoadCrewFeed {
        crew_id: String,
    },
    /// The next page of Crew history of the zone feed: the weeks that start
    /// before `before` (`FeedZones::history_next`).
    LoadCrewHistory {
        crew_id: String,
        before: i64,
    },
    /// The server pushed "feed changed" for a crew. The core loads the feed of
    /// the active crew again, at most once every five seconds
    /// (`feed_reload::FeedReloadGate`).
    FeedChanged {
        crew_id: String,
    },

    // --- Crew events (event ledger) ---
    CrewCatchup {
        crew_id: String,
        #[serde(default)]
        last_seen: i64,
    },
    PostMoment {
        crew_id: String,
        sentiment: String,
        #[serde(default)]
        text: String,
        #[serde(default)]
        game_name: String,
    },
    GameSessionEnd {
        crew_id: String,
        game_name: String,
        #[serde(default)]
        game_id: String,
        #[serde(default)]
        duration_min: u32,
        #[serde(default)]
        wins: u32,
        #[serde(default)]
        losses: u32,
        #[serde(default)]
        draws: u32,
    },
    /// Share an exe-extracted game icon with the crew (raw PNG bytes;
    /// base64-encoded for the RPC). Best-effort; server keeps the first
    /// upload per game id.
    #[serde(skip)]
    UploadGameIcon {
        game_id: String,
        png: Vec<u8>,
    },
    /// Fetch a crew-shared icon for a game id with no local art. Replies with
    /// `Event::GameIconLoaded` on success; quiet when none exists.
    FetchGameIcon {
        game_id: String,
    },
    /// Fetch game art from the art Worker for the first of `ids` that has
    /// it (`steam-440`, `igdb-1234`). Replies with `Event::GameArtLoaded`
    /// when an image is on disk; quiet when none exists.
    FetchGameArt {
        ids: Vec<String>,
        slot: crate::art::ArtSlot,
    },
    /// Fetch the Steam avatars of the testers on the About tab, for the
    /// slugs in `slugs` (see `testers::TESTERS`). Replies with
    /// `Event::TesterAvatarLoaded` per avatar that is on disk; quiet for a
    /// private profile or an error.
    FetchTesterAvatars {
        slugs: Vec<String>,
    },
    /// Fetch the viewer's own per-game stats (for the personal "You strip").
    GetUserGameStats,

    // --- Games settings / integrations ---
    /// Load per-game integration info (adapter registry + install detection)
    /// and the Riot link status for the Games settings page.
    LoadGamesSettings,
    /// Replace the set of game integrations the user has switched off.
    /// Disabled integrations skip config installs and active transports.
    SetGameIntegrations {
        #[serde(default)]
        disabled: Vec<String>,
    },
    /// Replace the set of installed games the user hides from the crew.
    /// Hidden games are left out of the library report.
    SetHiddenGames {
        #[serde(default)]
        hidden: Vec<String>,
    },
    /// Toggle whether sensed play is shared with crews (presence + session-end).
    SetShareGameActivity {
        enabled: bool,
    },
    /// Link the user's Riot ID ("GameName#TAG") for server-verified results.
    RiotLink {
        riot_id: String,
        region: String,
    },
    RiotUnlink,
    /// Query the Riot link state (emits Event::RiotStatus).
    LoadRiotStatus,

    // --- Test/dev fault injection (feature-gated; never compiled into prod) ---
    /// Force the realtime Nakama WebSocket down so the supervisor's reconnect
    /// path is exercised.
    #[cfg(feature = "test-faults")]
    FaultNakamaDisconnect,
    /// Force the SFU voice session into a disconnected state so the voice
    /// tick's reconnect scheduler rebuilds it.
    #[cfg(feature = "test-faults")]
    FaultSfuDisconnect,
    /// Backdate the liveness clock so the next connection tick detects a
    /// sleep/wake gap and triggers a full reconnect + resync.
    #[cfg(feature = "test-faults")]
    FaultSimulateSuspend,
    /// Test only: hold the command loop for `ms` milliseconds with a blocking
    /// sleep, as a hung native call or a slow RPC holds it. `token` names the
    /// hold for `client::loop_hold`.
    #[cfg(test)]
    TestHoldLoop {
        token: u64,
        ms: u64,
    },
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The moderation commands as the iOS FFI sends them, and an old kick
    /// payload without `ban`.
    #[test]
    fn moderation_commands_decode_from_json() {
        let kick: Command = serde_json::from_str(
            r#"{"type":"KickCrewMember","data":{"crew_id":"c","user_id":"u"}}"#,
        )
        .expect("an old kick payload");
        assert!(matches!(kick, Command::KickCrewMember { ban: false, .. }));
        let kick: Command = serde_json::from_str(
            r#"{"type":"KickCrewMember","data":{"crew_id":"c","user_id":"u","ban":true}}"#,
        )
        .expect("a kick and ban");
        assert!(matches!(kick, Command::KickCrewMember { ban: true, .. }));

        let report: Command = serde_json::from_str(
            r#"{"type":"ReportContent","data":{"crew_id":"c","kind":"clip","reason":"hate","clip_id":"k"}}"#,
        )
        .expect("a report");
        match report {
            Command::ReportContent {
                kind,
                reason,
                clip_id,
                note,
                ..
            } => {
                assert_eq!(kind, ReportKind::Clip);
                assert_eq!(reason, ReportReason::Hate);
                assert_eq!(clip_id.as_deref(), Some("k"));
                assert_eq!(note, None);
            }
            other => panic!("expected ReportContent, got {other:?}"),
        }
        assert!(serde_json::from_str::<Command>(
            r#"{"type":"ReportContent","data":{"crew_id":"c","kind":"dm","reason":"spam"}}"#
        )
        .is_err());

        for (json, want) in [
            (
                r#"{"type":"BlockUser","data":{"user_id":"u"}}"#,
                "BlockUser",
            ),
            (
                r#"{"type":"UnblockUser","data":{"user_id":"u"}}"#,
                "UnblockUser",
            ),
            (r#"{"type":"LoadBlocked"}"#, "LoadBlocked"),
            (
                r#"{"type":"LoadCrewBans","data":{"crew_id":"c"}}"#,
                "LoadCrewBans",
            ),
            (
                r#"{"type":"UnbanCrewMember","data":{"crew_id":"c","user_id":"u"}}"#,
                "UnbanCrewMember",
            ),
        ] {
            let cmd: Command = serde_json::from_str(json).expect(json);
            assert!(format!("{cmd:?}").starts_with(want), "{json}");
        }
    }

    /// The FFI boundary (Swift -> core) relies on adjacently-tagged JSON:
    /// `{ "type": <Variant>, "data": { ...fields } }`. Lock that shape so a
    /// future enum change can't silently break the Swift `Codable` mirror.
    #[test]
    fn struct_variant_is_adjacently_tagged() {
        let json = serde_json::to_value(Command::DeviceAuth {
            device_id: "dev_123".into(),
        })
        .unwrap();
        assert_eq!(json["type"], "DeviceAuth");
        assert_eq!(json["data"]["device_id"], "dev_123");
    }

    /// The exact JSON `Command.swift` sends today (no `environment`) must
    /// still decode, so an older iOS build keeps registering.
    #[test]
    fn register_push_token_decodes_the_swift_shape() {
        let cmd: Command = serde_json::from_str(
            r#"{"type":"RegisterPushToken","data":{"token":"ab12","platform":"ios"}}"#,
        )
        .unwrap();
        assert!(matches!(
            cmd,
            Command::RegisterPushToken { ref token, ref platform, environment: None }
                if token == "ab12" && platform == "ios"
        ));

        let cmd: Command = serde_json::from_str(
            r#"{"type":"RegisterPushToken","data":{"token":"ab12","platform":"ios","environment":"sandbox"}}"#,
        )
        .unwrap();
        assert!(matches!(
            cmd,
            Command::RegisterPushToken { environment: Some(ref e), .. } if e == "sandbox"
        ));
    }

    /// The shapes that the iOS app sends for Looking to play.
    #[test]
    fn looking_to_play_commands_decode() {
        let cmd: Command =
            serde_json::from_str(r#"{"type":"LookingToPlayAsk","data":{"crew_id":"c1"}}"#).unwrap();
        assert!(matches!(
            cmd,
            Command::LookingToPlayAsk { ref crew_id, game: None, ref member_ids }
                if crew_id == "c1" && member_ids.is_empty()
        ));
        let cmd: Command = serde_json::from_str(
            r#"{"type":"LookingToPlayAsk","data":{"crew_id":"c1",
                "game":{"game_id":"steam-730","name":"Counter-Strike 2"},"member_ids":["u2"]}}"#,
        )
        .unwrap();
        assert!(matches!(
            cmd,
            Command::LookingToPlayAsk { game: Some(ref g), ref member_ids, .. }
                if g.game_id == "steam-730" && member_ids == &["u2".to_string()]
        ));
        let cmd: Command = serde_json::from_str(
            r#"{"type":"LookingToPlayAnswer","data":{"ask_id":"a1","answer":"in_15"}}"#,
        )
        .unwrap();
        assert!(matches!(
            cmd,
            Command::LookingToPlayAnswer { ref ask_id, answer: crate::looking_to_play::Answer::In15 }
                if ask_id == "a1"
        ));
    }

    /// The shape that the iOS app sends: one switch, the other left out.
    #[test]
    fn set_push_prefs_decodes_with_one_switch() {
        let cmd: Command = serde_json::from_str(
            r#"{"type":"SetPushPrefs","data":{"crew_id":"c1","messages":false}}"#,
        )
        .unwrap();
        assert!(matches!(
            cmd,
            Command::SetPushPrefs { ref crew_id, messages: Some(false), looking_to_play: None }
                if crew_id == "c1"
        ));
    }

    #[test]
    fn unit_variant_has_type_only() {
        let json = serde_json::to_value(Command::TryRestore).unwrap();
        assert_eq!(json["type"], "TryRestore");
        assert!(json.get("data").is_none());
    }

    #[test]
    fn deserializes_from_swift_shape() {
        let cmd: Command =
            serde_json::from_str(r#"{"type":"SelectCrew","data":{"crew_id":"crew_abc"}}"#).unwrap();
        assert!(matches!(cmd, Command::SelectCrew { crew_id } if crew_id == "crew_abc"));
    }
}

/// Image bytes as base64 in the serialized command, so a mirrored command log
/// stays readable and a `Vec<u8>` does not become a list of numbers.
mod serde_bytes_b64 {
    use base64::Engine as _;
    use serde::{Deserialize, Deserializer, Serializer};

    pub fn serialize<S: Serializer>(bytes: &[u8], s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&base64::engine::general_purpose::STANDARD.encode(bytes))
    }

    pub fn deserialize<'de, D: Deserializer<'de>>(d: D) -> Result<Vec<u8>, D::Error> {
        let text = String::deserialize(d)?;
        base64::engine::general_purpose::STANDARD
            .decode(text)
            .map_err(serde::de::Error::custom)
    }
}

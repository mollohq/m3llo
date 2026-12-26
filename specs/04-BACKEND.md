# MELLO Backend Specification

> **Component:** Backend Infrastructure (Nakama)  
> **Platform:** Heroic Labs Nakama  
> **Status:** Beta Scope  
> **Parent:** [00-ARCHITECTURE.md](./00-ARCHITECTURE.md)

---

## 1. Overview

Mello's backend is built on Nakama, an open-source game server. Nakama handles authentication, presence, groups (crews), real-time chat, and the SFU tokens for voice and streams. This keeps backend complexity minimal while providing battle-tested infrastructure.

**Key Responsibilities:**
- User authentication (device, email, Discord/Steam/Google/Apple/Twitch OAuth)
- Presence tracking (online/idle/offline)
- Groups (Crews) with membership management
- Real-time chat (persistent, per-crew)
- SFU tokens and endpoints for voice and streams (`voice_join`, `start_stream`, `watch_stream`). The SFU is the only media transport. Without a signing key these RPCs return `SFU_UNAVAILABLE`. The crew metadata flag `"sfu_enabled": false` is an operator kill switch; the default is on.
- TURN relay configuration
- Crew discovery, avatars, invite codes, user search

---

## 2. Architecture

```
┌─────────────────────────────────────────────────────────────────────────┐
│                           BACKEND STACK                                 │
│                                                                         │
│  ┌───────────────────────────────────────────────────────────────────┐  │
│  │                         CLIENTS                                   │  │
│  │                                                                   │  │
│  │    Windows │ macOS │ Linux │ iOS │ Android                        │  │
│  └───────────────────────────────────────────────────────────────────┘  │
│                                │                                        │
│                     WebSocket (WSS) + REST (HTTPS)                      │
│                                │                                        │
│  ┌───────────────────────────────────────────────────────────────────┐  │
│  │                      LOAD BALANCER                                │  │
│  │                     (nginx / Cloudflare)                          │  │
│  └───────────────────────────────────────────────────────────────────┘  │
│                                │                                        │
│         ┌──────────────────────┼──────────────────────┐                 │
│         │                      │                      │                 │
│         ▼                      ▼                      ▼                 │
│  ┌─────────────┐       ┌─────────────┐       ┌─────────────┐           │
│  │   Nakama    │       │   Nakama    │       │   Nakama    │           │
│  │  Instance 1 │◀─────▶│  Instance 2 │◀─────▶│  Instance 3 │           │
│  └─────────────┘       └─────────────┘       └─────────────┘           │
│         │                      │                      │                 │
│         └──────────────────────┼──────────────────────┘                 │
│                                │                                        │
│                                ▼                                        │
│  ┌───────────────────────────────────────────────────────────────────┐  │
│  │                     COCKROACHDB CLUSTER                           │  │
│  │                    (or PostgreSQL for dev)                        │  │
│  └───────────────────────────────────────────────────────────────────┘  │
│                                                                         │
└─────────────────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────────────────┐
│                  ICE INFRASTRUCTURE (client to SFU)                     │
│                                                                         │
│  ┌─────────────────────────┐       ┌─────────────────────────────────┐  │
│  │      STUN SERVERS       │       │         TURN SERVERS            │  │
│  │                         │       │                                 │  │
│  │  stun.l.google.com:19302│       │  turn.mello.app:3478            │  │
│  │  stun1.l.google.com:... │       │  (coturn, ~10% of connections)  │  │
│  └─────────────────────────┘       └─────────────────────────────────┘  │
│                                                                         │
└─────────────────────────────────────────────────────────────────────────┘
```

---

## 3. Go Runtime Modules

All custom server logic is written in Go and loaded as Nakama runtime modules. Modules are stateless — state lives in Nakama storage or PostgreSQL.

| Module | Responsibilities |
|--------|-----------------|
| `main.go` | RPC and hook registration |
| `server_caller.go` | `requireServerCaller`: the check of the server-to-server RPCs (§4) |
| `auth.go` | Post-authentication hooks (create default metadata); `BeforeUpdateAccount`, the display name rule (§4.4) |
| `text_rules.go` | `cleanName`, `nameLength` and the name limits (§4.4) |
| `storage_write_hooks.go` | `BeforeWriteStorageObjects`, `BeforeDeleteStorageObjects`: what a client can write and delete through the storage API (§6) |
| `crews.go` | `CreateCrewRPC`, `DiscoverCrewsRPC`, `UpdateCrewRPC`, `DeleteCrewRPC`, `ChangeCrewRoleRPC`, `KickCrewMemberRPC`, `GetCrewAvatarRPC`, after-join/leave hooks, the kick hooks (`BeforeKickCrewMembers`, `AfterKickCrewMembers`), `recordMemberLeft` |
| `streaming.go` | `StartStreamRPC`, `StopStreamRPC`, `UploadThumbnailRPC`; `CapturePolicy` and `loadCapturePolicy` for the `capture` block (§4.2) |
| `search_users.go` | `SearchUsersRPC` — friends first, then other matches by display name |
| `invite_codes.go` | `GenerateInviteCode`, `JoinByInviteCodeRPC` |
| `invite_code_limit.go` | The limit on lookups of invite codes that do not exist (features/CREW-INVITES.md section 2.1) |
| `signaling.go` | `GetIceServersRPC`, TURN credential generation (HMAC-SHA1, time-limited) |
| `voice_channels.go` | Voice channel CRUD via RPCs |
| `voice_state.go` | Voice state tracking (in-memory `voiceRooms`), join/leave/speaking RPCs, periodic GC via `StartVoiceRoomGC` (30s, prunes members whose presence is offline) |
| `crew_state.go` | Crew state streaming (sidebar, presence) |
| `presence.go` | Presence hooks (status tracking) |
| `push.go` | Push notification helpers |
| `clips.go` | `PostClipRPC`, `ClipUploadURLRPC`, `ClipUploadCompleteRPC`, `WeeklyRecapJob`; `AppendClip` and the legacy `crew_clips` document |
| `crew_feed.go` | `CrewFeedRPC` — server-side feed curation (order, role, size, locked card) |
| `stream_sessions_store.go` | The legacy `crew_stream_sessions` document (`UpsertStreamSession`, cap 150). A stream replay is a row of the durable store (spec 16 section 3.7) |
| `ledger_store.go` | The durable crew ledger: the `ledgerStore` interface, the type sets, the in-memory store for tests |
| `ledger_store_sql.go` | `ensureLedgerSchema`, `startLedgerStore`, the SQL store on the Nakama database, `DevLedgerSelftestRPC` |
| `ledger_store_conformance.go` | `ledgerStoreConformance`: the store contract. `go test` runs it on the in-memory store, `dev_ledger_selftest` on the SQL store |
| `ledger_dual_write.go` | `ledgerWriteBoth`, `historyWriteBoth`: one write on the legacy document and the store, the truth first |
| `ledger_migration.go` | `StartLedgerReconcile`, the soak, the two markers, `ledgerTruthStore`, `historyTruthStore` (spec 16 sections 3.8 and 3.9) |
| `ledger_history.go` | Clips, stream sessions and weekly recaps as rows; their reconcile; the store reads of `crew_feed`, one page of Crew history |
| `ledger_scrub.go` | The scrub rules of a deleted account. Pure functions |
| `ledger_scrub_leftovers.go` | The scrub rules outside the ledger: the quests record, the crew emoji, the push queues, the invite codes, the creator of the group |
| `ledger_user_scrub.go` | `BeforeDeleteAccount`, `AfterDeleteAccount`, the scrub of a deleted account, `StartLedgerDeletionJob`, `AdminScrubUserRPC` |
| `crew_handover.go` | The new owner of a crew whose only owner deletes the account or leaves the crew (`handOverCrew`), the repair of a crew with no owner (`repairOwnerlessCrew`), the membership rows that Nakama keeps of a deleted account and their sweep (`sweepGoneMembers`) |
| `ledger_delete_selftest.go` | `DevDeleteSelftestRPC`: the SQL statements of the deletion rules on the real tables |
| `ledger_purge.go` | `AfterDeleteCrew`, the purge of a deleted crew, `AdminPurgeCrewRPC` |
| `ledger_purge_chat.go` | The chat part of the purge: the messages of the group channel and the reactions of the crew |
| `admin_media_orphans.go` | `AdminMediaOrphansRPC`: server-to-server scan and delete of clip and snapshot objects that no row points at (§4.5) |
| `s3.go` | S3/R2 presign client singleton, `GeneratePresignedPUT`, `S3PublicURL` helpers; the chat bucket (`MEDIA_S3_BUCKET`, `MEDIA_S3_PUBLIC_URL`) with `GeneratePresignedPUTChat` and `DeleteChatObjects` |
| `chat_images.go` | `ChatUploadURLRPC`, `ChatDeleteImagesRPC`, the chat image key rules and `validateChatImages` for the message hook |
| `chat_reactions.go` | `ChatReactRPC`, `ChatReactionsRPC`; `applyReaction` and `validReactionEmoji` are pure |
| `crew_quests.go` | The quest record of a new crew, the step writers, the `quests` zone (features/CREW-QUESTS.md) |
| `crew_membership.go` | `isMemberState`, `memberCrews`, `crewMates`, `mutualFriends`: who is a member of a crew, for the RPCs that give crew data |
| `crew_gifts.go` | The quest gifts: banner, custom invite name, crew emoji, `giftOpen`, reports, `report_invite_copied`, the grant of step 5 (`questsGrantPlus`) |
| `crew_history_gate.go` | `crewHistoryGate`, the per-viewer gate on Crew history. It is `false`: every member reads every week, and step 5 grants nothing. `crewFeedZones` and `questsMarkSession` read it (features/CREW-FEED-ZONES.md section 7.1). Turn it on only after a client release that draws a locked week |
| `entitlements.go` | `user_plus` and `IsUserPremium`. Read only while `crewHistoryGate` is on |
| `clip_share.go`, `clip_share_site.go` | The link of a game clip for people outside the crew (features/CLIPS.md section 16): the share record and its copies, `clip_share`, `clip_unshare`, `clip_share_used`, the two site RPCs, and what the delete of a crew and of an account do with the shares |
| `admin_media_reports.go` | `AdminMediaReportsListRPC`, `AdminMediaTakedownRPC`, `AdminMediaReportDismissRPC`: server-to-server list and handling of media reports. A report of kind `clip` is a shared clip: the takedown ends its link |
| `admin_live_snapshot.go` | `AdminLiveSnapshotRPC` — server-to-server snapshot of non-empty voice rooms (channel, crew, members) plus active streams (`stream_meta` scan). Powers the admin Live view. |
| `admin_reads.go` | `AdminUsersRPC`, `AdminUserRPC`, `AdminCrewsRPC`, `AdminCrewRecordsRPC`: server-to-server reads of users, crews and crew records (§4.8). They only read. Power the admin user and crew pages and the crew funnel |
| `account_ban.go`, `admin_account_delete.go`, `admin_crew_actions.go` | The operator actions (§4.9): ban, delete, crew members, kick, removal of a crew |
| `account_guard.go` | The pause of new accounts, the two switches, and the actions that a receiver of the service events can ask for (§4.9, §11.1) |
| `admin_capture_policy.go` | `AdminCapturePolicyGetRPC`, `AdminCapturePolicySetRPC` — server-to-server read and conditional write of the game capture hook policy (§4.2). Powers the admin Hook policy page. |
| `discover_curation.go` | `AdminDiscoverCurationGetRPC`, `AdminDiscoverCurationSetRPC`: server-to-server read and conditional write of the Discover curation (§4.3). `readDiscoverCuration` is also read by `DiscoverCrewsRPC`. Powers the admin Discover page. |
| `storage_hooks.go` | `BeforeReadStorageObjects`, `BeforeListStorageObjects`: what a client can read and list through the storage API (§6) |
| `sign_in.go` | The checks and the log of every sign-in and link (§7). The custom sign-ins are in `auth.go` |
| `builtin_api_hooks.go` | The hooks before the group, user, friend and channel calls of Nakama and before the socket messages: what a client can call (§7). `StartJoinRequestSweep` |
| `dev_seed.go` | Development seed data. A reset also deletes the rows of the crew in the durable store |
| `dev_seed_gate.go` | `devSeedEnabled`: `dev_seed_state` (`dev_seed.go`) and `dev_seed_chat` (`dev_seed_chat.go`) exist only with `MELLO_ENABLE_DEV_SEED=1` (§4.7) |

---

## 4. Custom RPCs

**The Auth column.**

| Value | The server accepts |
|---|---|
| Yes | A call with a user session |
| No (`http_key`) | A call with the HTTP key and no session, or a call with a session. A client calls these RPCs before it has a session |
| No (`http_key`, server-to-server only) | A call from a server-side caller: the HTTP key, no user session, and the server secret |

**Server-to-server RPCs.** The handler of each one starts with `requireServerCaller` (`server_caller.go`).

| Rule | Detail |
|---|---|
| A call with a user session | `PERMISSION_DENIED` (7) |
| `MELLO_SERVER_RPC_SECRET` is set in the environment of Nakama | The request must carry the same value in the header `X-Mello-Server-Secret`. A call with no header, or with another value, gets `PERMISSION_DENIED` (7) and changes nothing. The compare does not show how much of a value is right |
| `MELLO_SERVER_RPC_SECRET` is not set, or empty | Every call gets `PERMISSION_DENIED` (7). The start log has a warning that says so |
| No secret, and `MELLO_SERVER_RPC_OPEN=1` | The header is not read. For a local stack only. Only the value `1` opens the RPCs, and an install with a secret does not read the variable. The start log has a warning |
| Who holds the secret | The server-side callers. It is not in a client build, in a web page or in a repository. A caller sends the header only when it holds the secret |
| The RPCs | `admin_dashboard_stats`, `admin_live_snapshot`, `admin_recent_signups`, `admin_users`, `admin_user`, `admin_crews`, `admin_crew_records`, `admin_capture_policy_get`, `admin_capture_policy_set`, `admin_feed_config_get`, `admin_feed_config_set`, `admin_discover_curation_get`, `admin_discover_curation_set`, `admin_media_reports_list`, `admin_media_takedown`, `admin_media_report_dismiss`, `admin_report_action`, `admin_report_evidence`, `admin_unban_user`, `admin_ban_user`, `admin_delete_user`, `admin_crew_members`, `admin_kick_crew_member`, `admin_delete_crew`, `admin_account_guard_get`, `admin_account_guard_set`, `admin_new_accounts_pause`, `admin_media_orphans`, `admin_purge_crew`, `admin_scrub_user`, `guest_crew_feed`, `report_invite_step`, `report_clip_share`, `report_crew_media`, `resolve_clip_share` |
| Never a server-to-server RPC | `discover_crews`, `get_crew_avatar` and `resolve_crew_invite`. Released clients call them with the HTTP key before a session exists, and a client cannot send the secret |
| The test | `server_caller_test.go` reads the module source. It fails when the list of the RPCs changes without the test, and when one of the three client RPCs gets the check |

Set the secret on every install that other people can reach. `backend/docker-compose.yml` is the local stack: it sets `MELLO_SERVER_RPC_OPEN=1` and passes a secret from `backend/.env` when there is one.

| RPC name | Auth | Description |
|----------|------|-------------|
| `create_crew` | Yes | Cleans the name and checks its length (§4.4). An open crew with a listed word in its name or its description gets `PUBLIC_CREW_WORD` (3) (features/MODERATION.md section 5). Creates a Nakama group, stores avatar in storage, generates invite code. Sends a `crew_invite` notification (code 200, not stored) to each id of `invite_user_ids` that shares a crew with the caller: both are owner, admin or member of one crew. An id of any other user gets nothing. Returns crew ID + invite code. |
| `discover_crews` | No (`http_key`) | Paginated list of public (open) crews, with the admin curation applied (§4.3). Accepts `cursor`, returns `crews` + `cursor`. Used during onboarding without auth. With a session, it leaves out the caller's crews. |
| `get_crew_avatar` | No (`http_key`) | Reads crew avatar base64 from storage by crew ID. Returns `{"data":"<base64>"}`. Works without auth for onboarding. |
| `search_users` | Yes | Searches users by display name. The query is at least 2 characters (runes). The match folds case with `strings.ToLower` (Go) and `LOWER` (SQL). Returns friends first (via `nk.FriendsList`), then non-friends matching the query (via SQL `LIKE` on `users` table). Leaves out a user with a block with the caller, in either direction (features/MODERATION.md). Limit 100 friends, 20 results. |
| `join_by_invite_code` | Yes | Looks up invite code in storage, joins the associated crew. Returns crew ID + name. |
| `update_crew` | Yes | Updates crew name, description, avatar, open/closed status, and invite policy. Requires admin role (state ≤ 1). A new name follows §4.4. A listed word in a new name or description of an open crew, or in the name or description of a crew that becomes open, gets `PUBLIC_CREW_WORD` (3) (features/MODERATION.md section 5). |
| `delete_crew` | Yes | Deletes a crew. Requires owner role (state 0). Then ends the voice, the stream and the pushes of the crew, and starts the purge of everything of the crew, with its chat (spec 16 section 10.3). |
| `change_crew_role` | Yes | Promotes/demotes a member between admin (1) and member (2). Requires owner role (state 0). |
| `kick_crew_member` | Yes | `{crew_id, user_id, ban?}`. Removes a member from the crew. Admins can kick members; owner can kick anyone except self. With `ban` the user is banned from the crew and cannot join again (features/MODERATION.md section 4). Ends the kicked user's subscription to the pushes of the crew, and a stream that the kicked user hosts in the crew (see "The stream of a member who leaves" below). Writes a `member_left` ledger event. |
| `get_ice_servers` | Yes | Returns STUN server URLs + TURN server URLs with time-limited HMAC credentials (24h TTL). |
| `start_stream` | Yes | Announces stream start to crew members via crew state stream. The response carries the `capture` block: the hook policy (§4.2). With `resume_session_id`, it re-advertises a stream that the host's SFU session still carries after a Nakama realtime reconnect: the records are still there, or `StreamCleanupUser` removed them less than 10 min ago and the `stream_resume` record restores them (same session id and endpoint; the cleanup's `stream_session` ledger event is removed). The response then has `resumed: true`. Any other resume returns NOT_FOUND (5). With `advertise: "on_live"` (streaming-quality stage 6), it signs the host token and writes only the `stream_sessions` record with the pending advertisement; the response echoes `advertise: "on_live"`, and `stream_live` advertises the stream. Without the field it advertises at once (older clients). `fps` is optional and goes to the push. `igdb_id` (0 or absent: not a catalogue game) goes to `active_streams`, `stream_meta`, the push and the crew state. |
| `stream_live` | Yes | `{crew_id, session_id, width, height, fps, bitrate_kbps}`. The host calls it when its SFU track is open, for a stream that `start_stream` recorded with `advertise: "on_live"`. Writes `active_streams`, `stream_meta` and the host's presence, and pushes `stream_started` with `mode`, `width`, `height`, `fps` and `igdb_id`, so a viewer starts its decoder with no second RPC. Only a crew member, checked first, and only the host of the session (PERMISSION_DENIED, 7); an unknown session is NOT_FOUND (5); a second call for an advertised stream changes nothing. |
| `stream_picture` | Yes | `{crew_id, session_id}` → `{url, count}`. The newest public SFU snapshot of a live session, and how many snapshots there are. The stream card of a viewer that has not joined calls it every 15 s. `{"url": ""}` when the session is not the crew's live stream or the SFU keeps no snapshots. Only a crew member (PERMISSION_DENIED, 7). |
| `refresh_stream_token` | Yes | `{session_id}`. A new 5-minute SFU token for the session: a host token for its host, a viewer token for another crew member. The host must be a crew member too (PERMISSION_DENIED for anyone else). Returns `{sfu_endpoint, sfu_token, role}`. A client that joins the SFU again after its token expired (a reconnect after 5 minutes) uses it. NOT_FOUND (5) when the session is gone. |
| `stop_stream` | Yes | Announces stream end. Only a crew member, checked first: any other caller gets PERMISSION_DENIED (7), nothing is written and no `stream_ended` is pushed. Only the host of the crew's stream can stop it; another member gets PERMISSION_DENIED (7) and nothing changes. The `stream_session` ledger event takes `peak_viewers` and every viewer that watched (`stream_meta.peak_viewers`, `watched_ids`). An optional `session_id` also removes a stream that was never advertised (no `stream_live` yet). |
| `stream_viewer_left` | Yes | `{crew_id, viewer_id}`. The host calls it on the SFU `member_left` of a viewer. Removes the viewer from `stream_meta.viewer_ids`, which `watch_stream` fills; crew state `viewer_count` is its length. Only a crew member, checked first, and only the host can call it (PERMISSION_DENIED otherwise). |
| `stream_thumbnail_upload` | Yes | `{crew_id, stream_id, thumbnail_base64}`. Stores a stream thumbnail (base64, at most 512 KB) in Nakama storage under the stream id. Only a crew member, checked first, and only the host of the live stream of the crew (PERMISSION_DENIED, 7). `stream_id` must be the id of that stream (NOT_FOUND, 5, otherwise). No client calls it. |
| `post_clip` | Yes | Stores clip metadata as a row of the durable store and in the legacy `crew_clips` document (spec 16 section 3.8). The store has no cap. Keeps the crew members of `participants` (who was in the voice channel of the clipper), the clipper first, and sets `guest_heard` when that channel holds a guest. Pushes notification to crew. |
| `crew_feed` | Yes | The crew feed: the zones (Stage, Board, clips and sessions of the free window, People) and one page of Crew history by week (`history_before`). See features/CREW-FEED-ZONES.md. |
| `clip_upload_url` | Yes | Returns a presigned PUT URL for direct S3/R2 upload and the public `media_url`. Only the clipper, a crew member, after `post_clip`. |
| `clip_upload_complete` | Yes | Updates the clip's `media_url` after successful upload. |
| `clip_share` | Yes | `{crew_id, clip_id}` → `{share_id, url, shared_by, shared_at}`. Makes the link of a game clip for people outside the crew, with a copy of its files under `shared/`. A clip with a live link answers with that link. Member. features/CLIPS.md section 16. |
| `clip_unshare` | Yes | `{crew_id, clip_id}` → `{success, state}`. Ends the link: the member who shared the clip stops it (`off`), the clipper, a member in the clip and an owner or admin take it down for good (`blocked`). Deletes the copies. |
| `clip_share_used` | Yes | `{share_id, target, client}`. Counts one press of a share target. Member. |
| `resolve_clip_share` | No (`http_key`, server-to-server only) | `{share_id}` → what the clip page of the site shows: the clipper name, the crew name, the game, the length, the size, the addresses of the two copies, the time. No user id, no crew id. `CLIP_SHARE_GONE` for a share that is not live. Rejects client sessions. |
| `report_clip_share` | No (`http_key`, server-to-server only) | `{share_id}`. Records a report of kind `clip` from the clip page. One open report for a share. Rejects client sessions. |
| `chat_upload_url` | Yes | A presigned PUT on the chat images bucket for a crew member: key `{crew_id}/{user_id}/{uuid}.{ext}`, 15 min, `image/jpeg`, `image/png` or `image/gif`, at most 8 MB. Returns `upload_url`, `media_url`, `key`. Empty URLs when the bucket is off. |
| `chat_delete_images` | Yes | Removes up to four objects from the chat bucket. Only keys whose second segment is the caller's user id. |
| `chat_react` | Yes | Adds or removes the caller under one emoji on one message (`chat_reactions/{message_id}`, system-owned, read by all). At most 20 distinct emoji per message. Every crew member then gets notification 117 with the message's reactions. |
| `chat_reactions` | Yes | The reactions of up to 250 messages of one crew in one read, for the loaded window. |
| `crew_banner_upload_url` | Yes | `{crew_id, mime, bytes}`. A presigned PUT for a banner JPEG of at most 400 KB. Owner only. See features/CREW-QUESTS.md §3.1. |
| `set_crew_banner` | Yes | `{crew_id, kind: "game" \| "upload", game_id \| key}`. Sets the banner; a replaced upload is deleted. Owner only. |
| `clear_crew_banner` | Yes | `{crew_id}`. Removes the banner. Owner only. |
| `check_invite_name` | Yes | `{crew_id, name}` → `{state: "free" \| "taken" \| "not_allowed"}`. |
| `set_invite_name` | Yes | `{crew_id, name}`. The custom invite name. Owner only, gift 2 open. §3.2 of CREW-QUESTS. |
| `crew_emoji_upload_url` | Yes | `{crew_id, mime, bytes}`. A presigned PUT for a crew emoji of at most 256 KB, while a slot is free. Member, gift 3 open. |
| `crew_emoji_add` | Yes | `{crew_id, name, key}`. Adds a crew emoji. Member, gift 3 open. |
| `crew_emoji_remove` | Yes | `{crew_id, name}`. Only a crew member, checked first (NOT_A_MEMBER). The adder or the owner. Deletes the object. |
| `report_crew_media` | No (`http_key`, server-to-server only) | `{crew_id, kind: "banner" \| "emoji", name?}`. Records a report of an uploaded banner or a crew emoji from the join page. One open report for an image. Rejects client sessions. A member reports through `report_content`. |
| `report_content` | Yes | `{crew_id, kind, reason, target_user_id?, message_id?, clip_id?, media?, emoji?, note?}` → `{success, report_id}`. A member reports a person, a message, a clip or the crew. The server copies the evidence. One open report per reporter and target, 20 per hour. features/MODERATION.md section 2. |
| `block_user` | Yes | `{user_id}`. Blocks the user for the caller (Nakama friend state 3) and writes a report row of kind `block`. features/MODERATION.md section 3. |
| `unblock_user` | Yes | `{user_id}`. Removes the block of the caller. |
| `blocked_list` | Yes | `{}` → `{users: [{user_id, display_name, avatar_url}]}`. The users the caller blocked. |
| `crew_bans` | Yes | `{crew_id}` → `{users}`. The users the crew banned. Owner or admin. |
| `unban_crew_member` | Yes | `{crew_id, user_id}`. Lifts a crew ban. Owner or admin. features/MODERATION.md section 4. |
| `report_invite_copied` | Yes | `{crew_id}`. Marks the first copy of an invite link in the quest record. Member. |
| `report_invite_step` | No (`http_key`, server-to-server only) | `{code, step: "opened" \| "install", call?, device?, os?}`. Marks the first open of a crew's invite page, or the first click on its install button, in the quest record. Rejects client sessions. See features/CREW-INVITES.md §4.9. |
| `admin_media_reports_list` | No (`http_key`, server-to-server only) | `{status?: "open"}` → `{reports}`: the media reports, newest first, at most 500, with the crew name, whether the image is still live, and `target_banned` while the account of the target user has a ban. Rejects client sessions. |
| `admin_media_takedown` | No (`http_key`, server-to-server only) | `{report_id, reason, actor}` → `{removed, closed}`. Removes the reported image when it is still the crew's, deletes its object, closes every open report of it. For a report of kind `clip` it ends the link of the shared clip for good and deletes the copies. Rejects client sessions. |
| `admin_media_report_dismiss` | No (`http_key`, server-to-server only) | `{report_id, reason, actor}` → `{closed}`. Closes the reports and keeps the image. Rejects client sessions. |
| `admin_report_action` | No (`http_key`, server-to-server only) | `{report_id, action, reason, actor}` → `{removed, closed}`. `remove_message`, `delete_clip`, `clear_avatar`, `rename_crew` or `ban_user` on a report from the apps. features/MODERATION.md section 6. Rejects client sessions. |
| `admin_report_evidence` | No (`http_key`, server-to-server only) | `{report_id}` → the avatar copy of a report. Rejects client sessions. |
| `admin_unban_user` | No (`http_key`, server-to-server only) | `{user_id, reason, actor}`. Lifts an account ban. Rejects client sessions. |
| `admin_ban_user` | No (`http_key`, server-to-server only) | `{user_id, reason, actor}`. Bans an account (see §4.9). Rejects client sessions. |
| `admin_delete_user` | No (`http_key`, server-to-server only) | `{user_id, username, reason, actor}`. Deletes an account for good (see §4.9). Rejects client sessions. |
| `admin_crew_members` | No (`http_key`, server-to-server only) | `{crew_id}` → `{members, total}` (see §4.9). Rejects client sessions. |
| `admin_kick_crew_member` | No (`http_key`, server-to-server only) | `{crew_id, user_id, reason, actor}`. Takes a member out of a crew (see §4.9). Rejects client sessions. |
| `admin_delete_crew` | No (`http_key`, server-to-server only) | `{crew_id, name, reason, actor}`. Deletes a crew for good (see §4.9). Rejects client sessions. |
| `admin_account_guard_get` | No (`http_key`, server-to-server only) | The switches, the pause and the banned accounts (see §4.9). Rejects client sessions. |
| `admin_account_guard_set` | No (`http_key`, server-to-server only) | `{block, pause, actor}`. Sets one switch or both (see §4.9). Rejects client sessions. |
| `admin_new_accounts_pause` | No (`http_key`, server-to-server only) | `{on, actor}`. Starts or ends a pause of new accounts (see §4.9). Rejects client sessions. |
| `admin_live_snapshot` | No (`http_key`, server-to-server only) | Returns live voice rooms and active streams (see §4.1). Rejects client sessions. Cached 15s, stale served on collect failure. |
| `admin_users` | No (`http_key`, server-to-server only) | One page of the users, with a search and a sort (see §4.8). Rejects client sessions. |
| `admin_user` | No (`http_key`, server-to-server only) | `{user_id}` → `{account, crews}` (see §4.8). NOT_FOUND (5) for an id with no account. Rejects client sessions. |
| `admin_crews` | No (`http_key`, server-to-server only) | One page of the crews, with a search and a sort, or the crews with the given ids (see §4.8). Rejects client sessions. |
| `admin_crew_records` | No (`http_key`, server-to-server only) | One page of a crew collection, for the crew funnel (see §4.8). Rejects client sessions. |
| `admin_capture_policy_get` | No (`http_key`, server-to-server only) | Returns the stored hook policy and its storage version (see §4.2). Rejects client sessions. |
| `admin_capture_policy_set` | No (`http_key`, server-to-server only) | Replaces the stored hook policy, only if the storage version still matches (see §4.2). Rejects client sessions. |
| `admin_discover_curation_get` | No (`http_key`, server-to-server only) | Returns the featured and hidden lists, a summary of each crew, and the storage version (see §4.3). Rejects client sessions. |
| `admin_discover_curation_set` | No (`http_key`, server-to-server only) | Replaces both lists, only if the storage version still matches (see §4.3). Rejects client sessions. |
| `admin_media_orphans` | No (`http_key`, server-to-server only) | Scans the clips and snapshots buckets for objects that no clip and no stream session points at. Deletes only keys that the caller names, and only with `MELLO_MEDIA_ORPHAN_DELETE=1` (see §4.5). Rejects client sessions. |
| `admin_scrub_user` | No (`http_key`, server-to-server only) | `{user_id}`. Runs the scrub of a deleted account again (see §4.6). Refuses while the account exists (FAILED_PRECONDITION, 9). Rejects client sessions. |
| `admin_purge_crew` | No (`http_key`, server-to-server only) | `{crew_id}`. Runs the purge of a deleted crew (see §4.6). Refuses while the group exists (9), and for a crew id this install holds nothing of (NOT_FOUND, 5). Rejects client sessions. |
| `dev_seed_state` | Yes, or `http_key`. Only with `MELLO_ENABLE_DEV_SEED=1` | Dev and test only (§4.7). Writes presence, voice rooms, a stream, game stats, ledger events and invite codes for the users and crews with the seed names. `scripts/seed.sh` calls it. Without the variable the RPC is not registered: NOT_FOUND (5), `RPC function not found`. |
| `dev_seed_chat` | Yes, or `http_key`. Only with `MELLO_ENABLE_DEV_SEED=1` | Dev and test only (§4.7). Writes chat history into the crews named Gamers and Devs. `{"reset": true}` deletes the seeded messages first. Without the variable the RPC is not registered: NOT_FOUND (5). |
| `dev_ledger_selftest` | Yes, or `http_key` | Dev and test only. Runs the store conformance on the real ledger tables, on throwaway crew ids. Needs `MELLO_ENABLE_DEV_FAULT=1`, else FAILED_PRECONDITION (9). Returns `{"success": true, "store": "sql"}`. |
| `dev_delete_selftest` | Yes, or `http_key` | Dev and test only. Runs the SQL statements of the deletion rules (chat messages, reactions, membership rows) on the real tables, on rows it makes and deletes itself, and checks the group update of Nakama. Refuses unless `MELLO_ENABLE_DEV_FAULT=1`. |

Every RPC validates its input and returns typed Nakama errors (`UNAUTHENTICATED`, `INVALID_ARGUMENT`, `NOT_FOUND`, `PERMISSION_DENIED`, `INTERNAL`).

**Crew member checks.** An RPC for crew members checks the group state of the caller in the crew. State 0 (owner), 1 (admin) and 2 (member) are a membership. A pending join request (state 3) and a ban (state 4) are not: the caller gets PERMISSION_DENIED (7). `isCrewMember` reads every page of the member list. `start_stream`, `create_invite_code` and `crew_emoji_remove` use the same rule. Every stream RPC that takes a crew id (`start_stream`, `stop_stream`, `stream_live`, `stream_picture`, `stream_thumbnail_upload`, `update_stream_resolution`, `stream_viewer_left`) checks the membership before it reads the stream. So a caller outside the crew gets one answer, for a crew with a live stream and for a crew without one. `chat_react` sends notification 117 to members only. The crew state, subscription and presence RPCs are in spec 11 section 4, and `crew_catchup` is in spec 16 section 4.1.

**The stream of a member who leaves.** Only a member of the crew hosts a stream in it. A leave, `kick_crew_member` and a kick through the group API end the stream that the user hosts in that crew (`endStreamOnCrewExit`). The server removes the stream records, writes the `stream_session` ledger event and pushes `stream_ended`, as `stop_stream` does. It resets the streaming activity in the presence of the host. It writes no `stream_resume` record, so the host cannot advertise the same stream again. `refresh_stream_token` gives a host token only to a host who is a member, and `stream_live` advertises only for a member. The backend does not close the SFU session of the host: the client of the host stops it.

**Hooks.** `main.go` registers these hooks next to the RPCs:

| Hook | Function | Does |
|---|---|---|
| `AfterJoinGroup` | `AfterJoinCrew` | Writes the `member_joined` ledger event |
| `AfterLeaveGroup` | `AfterLeaveCrew` | Cleans voice, ends the stream that the user hosts in the crew, ends the user's subscription to the pushes of the crew, writes the `member_left` ledger event |
| `BeforeKickGroupUsers` | `BeforeKickCrewMembers` | Notes which ids of the request are members. Never changes or refuses the request |
| `AfterKickGroupUsers` | `AfterKickCrewMembers` | For each noted id that is no member now: cleans voice, ends the stream that the user hosts in the crew, ends the subscription to the pushes of the crew, writes `member_left` |
| `AfterDeleteGroup` | `AfterDeleteCrew` | Starts the purge of the crew (spec 16 section 10.3) |
| `BeforeDeleteAccount` | `BeforeDeleteAccount` | Hands over a crew whose only owner is the user. Writes the scrub record: the names and the crews of the user, and the crews the user is the only member of. Fails the delete (`UNAVAILABLE`, 14) only when a crew with other members cannot be handed over (spec 16 section 10.2) |
| `AfterDeleteAccount` | `AfterDeleteAccount` | Starts the scrub of the user (spec 16 section 10.2). The scrub purges a crew the user was the only member of |
| `BeforeLeaveGroup` | `BeforeLeaveGroup` (`builtin_api_hooks.go`) | Refuses a caller who is no member of the crew (§7). Hands over a crew whose only owner is the caller, when it has other members. Refuses the leave when such a crew cannot be handed over (`UNAVAILABLE`, 14), and the leave of the only member (`INVALID_ARGUMENT`, 3) (spec 16 section 10.1) |

**Background jobs of the durable store.** `StartLedgerReconcile` and `StartLedgerDeletionJob` run at start and every 5 minutes on each node.

### 4.1 `admin_live_snapshot` contract

Request: empty payload. Response:

```json
{
  "voice_rooms": [
    {"channel_id": "ch_abc12345", "crew_id": "crew_xyz", "crew_name": "Vault",
     "channel_name": "General",
     "members": [{"user_id": "user_a", "username": "vex_r", "speaking": false,
                  "muted": false, "deafened": false, "joined_at": 1711900000000}]}
  ],
  "streams": [
    {"stream_id": "stream_123", "crew_id": "crew_xyz", "crew_name": "Vault",
     "streamer_id": "user_c",
     "streamer_username": "k0ji_tech", "title": "PROJECT AVALON",
     "started_at": "2026-03-08T14:00:00Z", "viewer_count": 3,
     "thumbnail_url": "https://..."}
  ]
}
```

Rules:

- Voice rooms come from the in-memory `voiceRooms` map. Empty rooms never appear.
- Channel names resolve from `voice_channels/{crew_id}` storage. A missing definition falls back to the channel ID.
- Crew names resolve with one batched group read. A missing group falls back to the crew ID prefix. Every crew runs a `General` channel, so the crew name is what tells rooms apart.
- Streams come from the `stream_meta` collection scan (same read as stream GC). A record younger than the 60s GC interval can linger briefly after its host leaves.

### 4.2 Game capture hook policy

The policy is gate 1 of the game capture hook (`12-STREAMING.md` §3.1.1). It
is one storage object, `capture_config/hook_policy`, owned by the system user,
read 0 and write 0 (server only).

```json
{"hook_enabled": false, "policy_version": "2026-10-06T12:00:00Z:admin:bob",
 "hook_allow_ids": [1942], "hook_deny_ids": [242408]}
```

| Field | Meaning |
|---|---|
| `hook_enabled` | Global kill switch. |
| `hook_allow_ids` | IGDB ids that may be hooked. |
| `hook_deny_ids` | IGDB ids that are never hooked. Deny wins. |
| `policy_version` | `<UTC time>:admin:<actor>`, stamped on each admin write. Clients get it, so `actor` is a short name and no address of a person. |

**`start_stream`** reads the object on every call and returns it as
`capture`. A missing or unreadable object returns the safe default:
`hook_enabled: false`, empty lists, `policy_version: "none"`. A stored blob
with only the old exe lists (`hook_allow`, `hook_deny`) parses to empty id
lists. The request carries `exe` and `igdb_id`. The server cannot verify
either, and the client makes the hook decision. `exe` is for the logs.
`igdb_id` goes to the stream records, the `stream_started` push and the crew
state, so a viewer's card shows the game.

**`admin_capture_policy_get`** — request: empty. Response:
`{"policy": {…}, "version": "<storage version>", "stored": true, "updated_at": "<RFC 3339>"}`.
With nothing stored: the safe default, `version: ""`, `stored: false`.

**`admin_capture_policy_set`** — request:
`{"hook_enabled", "hook_allow_ids", "hook_deny_ids", "version", "actor"}`.
`version` is the storage version from the last read, `""` when nothing was
stored. Response: `{"policy", "version", "policy_version", "diff"}`, where
`diff` counts the switch change and the ids added to and removed from each
list, for the audit log.

| Rule | Error |
|---|---|
| `actor` missing | `INVALID_ARGUMENT` |
| A list missing, or over 20,000 ids | `INVALID_ARGUMENT` |
| Id 0 on a list | `INVALID_ARGUMENT` |
| One id on both lists | `INVALID_ARGUMENT` |
| Counter-Strike 2 (242408) on the allow list | `INVALID_ARGUMENT` |
| `version` is not the stored version, or a write wins the race between read and write | `ABORTED`: "policy changed since read" |

The lists are sorted and de-duplicated before the write. The write is
conditional on the storage version (`"*"`, create only, when nothing was
stored).

`hook_policy_seed.json` holds the catalogue lists, generated by
`regen_hook_policy_seed.py` from `mello-backlog` `games.csv`, with the switch
off. Tests read it. Nothing writes it to storage.

### 4.3 Discover curation

The admin sets which crews `discover_crews` features and which it hides. The
decisions are in [features/DISCOVER-CURATION.md](./features/DISCOVER-CURATION.md). The
curation is one storage object, `discover/curation`, owned by the system user,
read 0 and write 0 (server only). Crew owners cannot change it.

```json
{"featured": ["<crew id>", "<crew id>"], "hidden": ["<crew id>"],
 "updated_by": "bob", "updated_at": "2026-10-16T21:09:30Z"}
```

| Field | Meaning |
|---|---|
| `featured` | Crews shown first, in this order. At most 8. |
| `hidden` | Crews that `discover_crews` never returns. Sorted. |
| `updated_by` | The admin of the last write. |
| `updated_at` | The time of the last write, RFC 3339. |

A crew on neither list is "listed": it shows in the normal order.

**`discover_crews`** reads the object on every call.

1. If the read fails, or the stored value does not parse, the RPC fails with
   `INTERNAL`. A hidden crew must never show.
2. On the first page (no `cursor`), the featured crews come first, in list
   order. A featured crew does not show if it is invite only, deleted, hidden,
   or the caller is a member.
3. On every page, the `GroupsList` result leaves out the caller's crews, the
   hidden crews, and the featured crews (page 1 already carries them).
4. The response shape does not change. Page 1 holds at most 8 + 50 crews.

Hidden is not a ban. Invite codes and invite links to a hidden crew still work.

**`admin_discover_curation_get`**: request empty. Response:
`{"featured": [summary], "hidden": [summary], "version", "updated_by", "updated_at"}`.
A summary is `{"id", "name", "open", "member_count", "exists"}`. `exists` is
false for a crew deleted after it was curated. With nothing stored: empty lists
and `version: ""`.

**`admin_discover_curation_set`**: request
`{"featured", "hidden", "version", "actor"}`. Both lists are the full new
lists. `version` is the storage version from the last read, `""` when nothing
was stored. Response: `{"featured", "hidden", "version", "diff"}`, where `diff`
holds the ids added to and removed from each list and `order_changed`, for the
audit log.

| Rule | Error |
|---|---|
| `actor` missing | `INVALID_ARGUMENT` |
| A list missing | `INVALID_ARGUMENT` |
| An id that is not a lowercase UUID after trim and lowercase | `INVALID_ARGUMENT` |
| More than 8 featured, or more than 2,000 hidden | `INVALID_ARGUMENT` |
| One crew on both lists | `INVALID_ARGUMENT` |
| A featured crew that does not exist | `INVALID_ARGUMENT` |
| `version` is not the stored version, or a write wins the race between read and write | `ABORTED`: "curation changed since read" |

Duplicates are dropped. The featured list keeps the first position of each id.
A hidden id is not checked against the groups: a deleted crew on the list does
no harm. The write is conditional on the storage version (`"*"`, create only,
when nothing was stored).

### 4.4 Text rules for names

A name can use any script. The rules are in `text_rules.go`. They apply to crew
names, voice channel names and display names.

**A character is one Unicode scalar value** (a Go `rune`, a Rust `char`). Every
limit counts characters, not bytes. "小明" is 2 characters and 6 bytes.

**The clean rule.** The server cleans a name before it checks the length, and
stores the cleaned name.

| Step | Rule |
|---|---|
| 1 | Reject a name that is not valid UTF-8 (`INVALID_ARGUMENT`). |
| 2 | Remove control characters (category Cc). |
| 3 | Remove the bidi embedding, override and isolate characters: U+202A to U+202E, U+2066 to U+2069. |
| 4 | Remove U+200B (zero width space) and U+FEFF (byte order mark). |
| 5 | Trim Unicode white space at both ends. |

The rule keeps U+200D (zero width joiner), U+200C (zero width non-joiner) and
the variation selectors. Emoji sequences and some scripts need them. The rule
does not normalise to NFC: Go has NFC only in `golang.org/x/text`, which the
plugin does not use.

**The limits**, in characters after the clean rule:

| Name | Minimum | Maximum | Where |
|---|---|---|---|
| Crew name | 2 | 24 | `create_crew`, `update_crew` |
| Voice channel name | 1 | 24 | `channel_create`, `channel_rename` |
| Display name | 1 | 32 | `BeforeUpdateAccount` (Nakama `PUT /v2/account`) |

A name that is too short or too long fails with `INVALID_ARGUMENT`, for
example "name must be 2-24 characters". An empty display name passes
unchanged.

**A longer name that exists already.** The old limit was 32 bytes for crew and
channel names, so some names have 25 to 32 characters. An update that sends a
name equal to the stored name passes at any length. The client sends the
present name with other changes (a crew avatar, a profile avatar), so these
updates must not fail. A new name must meet the limit.

**The chat body** is not cleaned. Its limit is 2000 characters
(`features/TEXT-CHAT.md` §2).

**Initials** are not a server rule. See `01-CLIENT.md` §4.2.

### 4.5 `admin_media_orphans` contract

The RPC has two modes. A delete cannot be undone, so a scan never deletes.

**Scan.** Request `{max_objects?, clips_after?, snapshots_after?}`. `max_objects` is 1 to 50,000, default 5,000.

- It lists `crews/` in the clips bucket and `snapshots/` in the snapshots bucket.
- An object is an orphan when its crew is a group on this install, no clip (by `clip_id`) and no stream session (by `session_id`) of the crew points at it, and it is older than 24 hours.
- A crew holds a clip or a session when a legacy document, the live stream record or a store row has it.
- Response: `{dry_run, min_age_hours, store, clips, snapshots}`. Each of `clips` and `snapshots` is `{configured, scanned, orphans, bytes, too_new, unknown, unknown_crew, read_failed, sample, incomplete, next_after}`.

| Field | Meaning |
|---|---|
| `unknown_crew` | The crew id is not a group on this install. Another install can share the bucket. Such an object is never an orphan here |
| `too_new` | Younger than 24 hours. It also counts every snapshot of a session that has a snapshot younger than 24 hours |
| `unknown` | The key does not follow the layout |
| `read_failed` | The crew was not read |
| `sample` | The orphans of the call, `{key, bytes, last_modified_ms}`, at most 500 |
| `incomplete`, `next_after` | The list was cut at `max_objects` or at the time budget (2 minutes). `next_after` is the last key that was judged. Send it as `clips_after` or `snapshots_after` |

**Delete.** Request `{delete: true, clip_keys?, snapshot_keys?}`.

| Rule | Error |
|---|---|
| `MELLO_MEDIA_ORPHAN_DELETE` is not `1` | `FAILED_PRECONDITION` (9) |
| The durable store is not loaded | `FAILED_PRECONDITION` (9) |
| `delete` with no keys | `INVALID_ARGUMENT` (3) |
| Keys with no `delete` | `INVALID_ARGUMENT` (3) |
| More than 500 keys, both lists together | `INVALID_ARGUMENT` (3). Nothing is deleted |

- Each key is judged again as an orphan, with a new read for that key.
- Response: `deleted_clips` and `deleted_snapshots`, each `{deleted: [key], refused: [{key, reason}]}`. Every key of the request is in one of the two lists.
- Reasons: `unknown_key`, `unknown_crew`, `read_failed`, `held`, `not_found`, `too_new`, `session_active`, `delete_failed`, `not_configured`.

### 4.6 `admin_scrub_user` and `admin_purge_crew` contracts

Both repair a deletion of spec 16 section 10 by hand. The deletion job runs the same work every 5 minutes, so a call is needed only for the cases of spec 16 sections 10.5 and 10.6.

**`admin_scrub_user`**: request `{user_id}`, a UUID. One call is one run with a deadline of 2 minutes. Response:
`{user_id, done, incomplete, busy, store_pending, crews_scrubbed, crews_purged, crews_left, dropped, changed, media_deleted, media_pending, media_skipped, errors}`.
Call it again while `done` is false. `busy` is true when a scrub of the user runs in this process. A call on a scrub with no work left looks for the crews of the user again.

**`admin_purge_crew`**: request `{crew_id}`, a UUID. It writes the purge record, then runs one run with a deadline of 2 minutes. Response:
`{crew_id, done, incomplete, store_pending, media_deleted, docs_deleted, store_deleted, chat_deleted, reactions_deleted, media_skipped, errors}`.
Call it again while `done` is false. `chat_deleted` is the number of deleted chat messages, `reactions_deleted` the number of deleted `chat_reactions` documents.

| Rule | Error |
|---|---|
| The id is not a UUID | `INVALID_ARGUMENT` (3) |
| The account or the group still exists | `FAILED_PRECONDITION` (9) |
| `admin_purge_crew`: no purge record, no document, no chat message and no row of the crew on this install | `NOT_FOUND` (5) |
| The account, the group or the record was not read or written | `INTERNAL` (13) |

### 4.7 Dev seed RPCs

`dev_seed_state` and `dev_seed_chat` write test data for a local stack. `scripts/seed.sh` and `scripts/seed.ps1` call them after they make the seed users and crews.

The RPCs find their targets by name, not by id: the users `alice`, `bob`, `charlie`, `diana` and the crews `Devs`, `Gamers`, `Music`, `Design`, `Ops`, `Retro`. They replace the presence, the game stats and the crew ledger of those users and crews, and write invite codes and chat messages for the crews. So they must not exist on an install that other people can reach.

| Rule | Detail |
|---|---|
| Gate | `MELLO_ENABLE_DEV_SEED=1` in the environment of Nakama. Only the value `1` turns the seed on |
| Without it | `main.go` does not register the two RPCs (`registerDevSeedRPCs`). Nakama answers a call as it answers any RPC that does not exist: NOT_FOUND (5), `RPC function not found`. Each handler also checks the variable before it reads or writes |
| Set to 1 | `backend/docker-compose.yml`, when the variable is not set: the local stack and each stack made from that file. `scripts/e2e.sh` |
| Not set | `render.yaml`, `backend/Dockerfile`. Production does not have the two RPCs |
| A compose stack that other people can reach | Set `MELLO_ENABLE_DEV_SEED=0` (`docs/self-hosting.md`) |

A container that was made before the variable was in the compose file does not have it. `docker compose up -d` in `backend/` makes the container again. A restart keeps the old environment.

`dev_fault`, `dev_ledger_selftest` and `dev_delete_selftest` have their own gate, `MELLO_ENABLE_DEV_FAULT=1`.

### 4.8 Admin reads

The admin pages read users and crews with four RPCs (`admin_reads.go`). All are server-to-server and only read. A time is RFC 3339 in UTC, to the second.

**`admin_users`** and **`admin_crews`** take a list request.

| Field | Meaning |
|---|---|
| `query` | A part of the text, in any case. Users: username, display name or id. Crews: name or id. At most 200 bytes. `%` and `_` are letters |
| `sort` | `newest` (default), `oldest`, `name`. Crews also have `members`. Another value is INVALID_ARGUMENT (3) |
| `page` | From 1. A smaller number is 1 |
| `page_size` | Default 50, at most 100 |

| RPC | Request | Answer |
|---|---|---|
| `admin_users` | The list request | `{users: [{id, username, display_name, avatar_url, online, friends, created, banned}], total}`. `total` counts every page. The system user is not in the list |
| `admin_user` | `{user_id}` | `{account, crews}`. `account` has the fields of the list and `updated, location, timezone, metadata, email, custom_id, wallet, devices: [{starts, length}], providers, ban`. `ban` is `{by, reason, at}` for a banned account (§4.9), else null. `providers` has the names of the linked sign-ins, not the ids that they give the person. A device id is a credential, so a device has only its first characters, 8 at most and never more than half. Each crew has `id, name, description, member_count, open, created, role`. `role` is `owner`, `admin`, `member`, `requested` or `banned`. At most 1,000 crews |
| `admin_crews` | The list request, or `{crew_ids}` with at most 100 ids | `{crews: [{id, name, description, creator_id, metadata, member_count, max_count, open, created}], total, open_total}`. `open_total` is the part of `total` that anybody can join. With `crew_ids`, a crew that does not exist is not in the answer |
| `admin_crew_records` | `{collection, cursor?}` | `{objects: [{key, user_id, value, version, create_time, update_time}], next_cursor}`, at most 100 objects. An empty `next_cursor` is the end |

`admin_crew_records` reads `crew_events`, `crew_quests`, `crew_clips`, `crew_last_seen`, `crew_profile` and `crew_emoji`. Another collection is INVALID_ARGUMENT (3), and so is a cursor that Nakama cannot read. The format of a cursor can change with the version of Nakama: a caller that gets this error with a stored cursor starts again without one.

### 4.9 Operator actions

The operator of an install acts on accounts and crews with these RPCs. All are server-to-server. `reason` (1 to 500 characters) and `actor` are required where they are in the request. A missing or wrong field is INVALID_ARGUMENT (3). The log has the ids and the actor, not the reason.

| RPC | Request | Answer |
|---|---|---|
| `admin_ban_user` | `{user_id, reason, actor}` | `{"success":true}`. NOT_FOUND (5) for an unknown account |
| `admin_unban_user` | `{user_id, reason, actor}` | `{"success":true}` |
| `admin_delete_user` | `{user_id, username, reason, actor}` | `{"success":true}`. FAILED_PRECONDITION (9) when `username` is not the username of the account |
| `admin_crew_members` | `{crew_id}` | `{members, total}`. A member has the fields of `admin_users` (§4.8) and `role`. The owner is first, then the admins, then the members, each with the oldest account first. At most 500. A join request and a ban are no membership |
| `admin_kick_crew_member` | `{crew_id, user_id, reason, actor}` | `{"success":true}`. FAILED_PRECONDITION (9) for the owner, NOT_FOUND (5) for a person who is no member |
| `admin_delete_crew` | `{crew_id, name, reason, actor}` | `{"success":true}`. NOT_FOUND (5) for an unknown crew. FAILED_PRECONDITION (9) when `name` is not the name of the crew. INTERNAL (13) with `run admin_purge_crew` when the crew is gone and its purge could not be recorded: then nothing else deletes the data |
| `admin_account_guard_get` | `{}` | The state (below) and `banned`: the 200 newest bans, `{id, username, display_name, avatar_url, created, by, reason, banned_at}` |
| `admin_account_guard_set` | `{block, pause, actor}`, one switch or both. A switch that is not there stays as it is | The state |
| `admin_new_accounts_pause` | `{on, actor}` | The state |

**Ban.** Nakama refuses every sign-in of a banned account and ends its sessions. The server also takes away its seat in voice, ends its streams and shows it as offline. The crews of the account do not change. The record `account_bans/ban` of the account has `{by, reason, at}`. `by` is `admin` or `system`. An unban deletes the record. A ban with no record has `by` and `reason` empty.

**Delete of an account.** It is final. It runs the same steps as a person who deletes the account in the app (spec 16 section 10.2): a crew with other members gets a new owner, a crew with no other member goes too, and the scrub removes the traces of the account. When a crew cannot be handed over, nothing is deleted and the answer is UNAVAILABLE (14).

**Kick.** It does what `kick_crew_member` does. The person can join again with an invite.

**Removal of a crew.** It is final and does what `delete_crew` does: everybody loses the seat in its voice rooms, web guests too, the stream and the pushes of the crew end, and the purge removes everything of the crew (spec 16 section 10.3).

**The account guard.** The state is one object, `account_guard/state`, system-owned. No client can read it.

| Field | Meaning |
|---|---|
| `block` | A receiver of the service events can ask for a ban of a new account (§11.1) |
| `pause` | A receiver of the service events can ask for a pause of new accounts (§11.1) |
| `paused_until` | The end of the pause in Unix seconds. 0: no pause |
| `paused_by` | `admin`, `system` or empty |
| `no_auto_pause_until` | No automatic pause starts before this time. 0: none |

- Both switches are off on a new install.
- A pause takes 30 minutes and ends by itself. It goes on over a restart.
- When the operator ends a pause, no automatic pause starts for 60 minutes. The operator can start one at any time.
- During a pause, a sign-in that would make an account is refused (§7).
- A change that is not stored is not used, and the answer is INTERNAL (13).

---

## 5. Data Models

### User (Nakama built-in + metadata)

| Field | Source | Description |
|-------|--------|-------------|
| `id` | Nakama | UUID |
| `username` | Nakama | Unique handle |
| `display_name` | Nakama | Shown in UI |
| `avatar_url` | Nakama | User avatar URL |
| `metadata` | Nakama JSON | `{ tag, created_at }` |

### Crew (Nakama Group + metadata)

| Field | Source | Description |
|-------|--------|-------------|
| `id` | Nakama group | UUID |
| `name` | Nakama group | Display name |
| `description` | Nakama group | Crew description |
| `open` | Nakama group | Joinable without invite |
| `max_count` | Nakama group | Max members (default: 6) |
| `metadata` | Nakama JSON | `{ max_members, invite_only, created_by, stream_enabled, invite_policy }` |

### Presence Status (via Nakama presence)

```json
{ "status": "online|idle|dnd|offline", "streaming_to": "<crew_id>", "watching_id": "<host_user_id>" }
```

### Signaling Messages (via Nakama channel messages)

```json
{ "type": "offer|answer|ice", "from": "<user_id>", "to": "<user_id>", "session_id": "...", "sdp": "...", "candidate": "...", "sdp_mid": "...", "sdp_mline_index": 0 }
```

---

## 6. Storage Patterns

Nakama's key-value storage is used for data that doesn't fit built-in models:

| Collection | Key | Owner | Value | Used by |
|-----------|-----|-------|-------|---------|
| `crew_avatars` | `{crew_id}` | System user (`""`) | `{"data":"<base64 JPEG>"}` | `create_crew`, `get_crew_avatar` |
| `invite_codes` | `{code}` | System user (`""`) | `{"crew_id":"...","inviter_user_id":"...","strong":true}`. The write of a new code is create-only. The scrub of a deleted account removes `inviter_user_id` | `GenerateInviteCode`, `join_by_invite_code`, the scrub |
| `thumbnails` | `{stream_id}/latest` | System user (`""`) | `{"data":"<base64 JPEG>"}` | `stream_thumbnail_upload` |
| `crew_events` | `{crew_id}` | System user (`""`) | Legacy copy of the ledger events, trimmed to 7 days. The truth until the cutover of phase 1a (spec 16 section 3.8) | Every ledger write (dual write); the readers before the cutover |
| `crew_clips` | `{crew_id}` | System user (`""`) | Legacy copy of the clip metadata, newest 250. The truth until the cutover of phase 1b | `post_clip`, `clip_upload_complete` (dual write); the readers before the cutover |
| `clip_shares` | `{share_id}` | System user (`""`) | One share of a game clip outside the crew: the crew, the clip, the state, the roster at the share, the counts (features/CLIPS.md section 16). Not readable by a client | `clip_share`, `clip_unshare`, `clip_share_used`, `admin_media_takedown`, the delete of a crew and of an account |
| `clip_share_index` | `{crew_id}` | System user (`""`) | The share ids of a crew, and whether the crew chat got the one message about sharing | `clip_share`; read by the delete of a crew and of an account |
| `crew_recaps` | `{crew_id}` | System user (`""`) | Legacy copy of the weekly recaps. The truth until the cutover of phase 1b | `WeeklyRecapJob` (dual write); the readers before the cutover |
| `crew_stream_sessions` | `{crew_id}` | System user (`""`) | Legacy copy of the stream replays, newest 150. The truth until the cutover of phase 1b | `stop_stream`, snapshot backfill; the readers before the cutover |
| `ledger_migration` | `state` | System user (`""`) | `{dual_write_started_ms, events_done_ms}`: the state and the marker of phase 1a. Read 0, write 0. | The reconcile writes, `ledgerTruthStore` reads |
| `ledger_migration` | `history` | System user (`""`) | `{started_ms, done_ms}`: the state and the marker of phase 1b. Read 0, write 0. | The reconcile writes, `historyTruthStore` reads |
| `ledger_migration` | `purge_token` | System user (`""`) | A token that changes with every write of a purge record. A node lists the purge records again only when it changed. | The purge writes, the reconcile and the deletion job read |
| `ledger_migration` | `gone_members_swept` | System user (`""`) | `{done_ms}`. Written when the sweep of membership rows found none (spec 16 section 10.4). | The deletion job |
| `ledger_user_scrub` | `{user_id}` | System user (`""`) | The scrub record of a deleted account (spec 16 section 10.2), with `sole_crews`: the crews the user was the only member of. Deleted when the scrub is over. No client read. | `BeforeDeleteAccount`, `AfterDeleteAccount`, the deletion job, `admin_scrub_user` |
| `ledger_crew_purge` | `{crew_id}` | System user (`""`) | The purge record of a deleted crew: `{crew_id, started_ms, done_ms, settled_ms, store_pending, reactions_done, last_error}`. Kept for good. | `delete_crew`, `AfterDeleteCrew`, the scrub of an only member, the deletion job, the reconcile, `admin_purge_crew` |
| `stream_resume` | `{host user_id}` | System user (`""`) | The stream records that `StreamCleanupUser` removed, the ledger event id and the time. Read 0, write 0. | `StreamCleanupUser` writes, `start_stream` with `resume_session_id` reads and deletes |
| `account_guard` | `state` | System user | The switches of the account guard and the pause of new accounts (§4.9). Read 0, write 0. | `admin_account_guard_get`, `admin_account_guard_set`, `admin_new_accounts_pause`, the sign-in hooks |
| `account_bans` | `ban` | The banned account | `{by, reason, at}` (§4.9). Read 0, write 0. Goes with the account | `admin_ban_user`, `admin_unban_user`, `admin_report_action`, `admin_user`, `admin_account_guard_get` |
| `discover` | `curation` | System user | Featured and hidden crew lists (§4.3). Read 0, write 0. | `discover_crews`, `admin_discover_curation_get`, `admin_discover_curation_set` |

**Client writes and deletes.** The server writes storage through the runtime. Two hooks guard the storage API of Nakama for a client write and a client delete (`storage_write_hooks.go`, `BeforeWriteStorageObjects` and `BeforeDeleteStorageObjects`):

| Client call | Result |
|---|---|
| Write `avatars/current` | Allowed with read permission 2 and write permission 1. The value is `{format, data, style, seed}`. `format` is `svg` or `png`. `data` is not empty. `style` and `seed` are optional, 128 characters at most. The value has no other field and is 128 KB at most. |
| Write `chat_read/{crew_id}` | Allowed with read permission 1 and write permission 1, for a member of the crew. The value is `{message_id, time}`, each 64 characters at most. The value has no other field and is 256 bytes at most. |
| Write any other object | Refused |
| Delete an object | Refused. No client deletes a storage object. |

- The owner of a client write is the caller. Nakama sets it.
- A request has one object. A request with more objects is refused.
- A write names both permissions. A write that leaves one out is refused.
- A refused call gets the error code 7 (`PERMISSION_DENIED`). A value of another shape gets the error code 3 (`INVALID_ARGUMENT`).
- The hooks run for a client call only. A write or a delete from the server runtime (`nk.StorageWrite`, `nk.StorageDelete`) does not pass them.
- The realtime socket has no storage message.
- A new object that a client writes needs a line in this table and in the hook before the client release.

**Durable crew ledger (SQL):** The ledger events, clips, weekly recaps and stream replays are rows of five tables in the Nakama database (`mello_crew_event`, `mello_crew_event_user`, `mello_crew_event_week`, `mello_crew_event_anchor`, `mello_crew_event_deleted`). The module creates them at start. See [16-CREW-EVENT-LEDGER.md](./16-CREW-EVENT-LEDGER.md) section 3.7.

**Cloud object storage (S3/R2):** Clip media files (MP4/AAC) are stored in an S3-compatible bucket (`mello-clips`). Clients upload directly via presigned PUT URLs — no data passes through Nakama. See [CLIPS.md §6](./features/CLIPS.md) for the full flow.

Storage writes use `PermissionRead: 2` and `PermissionWrite: 0` (server-only write) for most system-owned data. The stored read permission does not open an object to a client. Two hooks guard the storage API of Nakama for clients (`storage_hooks.go`, `BeforeReadStorageObjects` and `BeforeListStorageObjects`):

| Client call | Result |
|---|---|
| List a collection | Refused. No collection can be listed, not for the caller's own objects either. |
| Read `avatars/current` of a user | Allowed |
| Read an object that the caller owns | Allowed. Nakama then applies the stored read permission. |
| Read an object of the system user or of another user | Refused |

- A refused call gets the error code 7 (`PERMISSION_DENIED`).
- One object that is not allowed refuses the full read request.
- The hooks run for a client call only. A read from the server runtime (`nk.StorageRead`) does not pass them.
- A client gets crew data from the RPCs (§4), not from the storage API.

---

## 7. Client-Server Communication

### Authentication Flow (Discord OAuth example)

```
┌────────┐                    ┌────────┐                    ┌────────┐
│ Client │                    │ Nakama │                    │Discord │
└───┬────┘                    └───┬────┘                    └───┬────┘
    │                             │                             │
    │ 1. Open Discord OAuth URL   │                             │
    │────────────────────────────▶│                             │
    │                             │                             │
    │                             │ 2. Redirect to Discord      │
    │◀────────────────────────────│────────────────────────────▶│
    │                             │                             │
    │ 3. User authorizes          │                             │
    │──────────────────────────────────────────────────────────▶│
    │                             │                             │
    │ 4. Callback with code       │                             │
    │◀──────────────────────────────────────────────────────────│
    │                             │                             │
    │ 5. AuthenticateCustom       │                             │
    │   (provider: "discord",     │                             │
    │    token: code)             │                             │
    │────────────────────────────▶│                             │
    │                             │                             │
    │                             │ 6. Exchange code for token  │
    │                             │────────────────────────────▶│
    │                             │                             │
    │                             │ 7. Get user info            │
    │                             │◀────────────────────────────│
    │                             │                             │
    │ 8. Session token            │                             │
    │◀────────────────────────────│                             │
    │                             │                             │
```

### Real-Time Communication

```
┌────────┐                              ┌────────┐
│ Client │                              │ Nakama │
└───┬────┘                              └───┬────┘
    │                                       │
    │ 1. Connect WebSocket                  │
    │──────────────────────────────────────▶│
    │                                       │
    │ 2. Join crew channel                  │
    │   channel_join("crew.{crew_id}")      │
    │──────────────────────────────────────▶│
    │                                       │
    │ 3. Receive presence updates           │
    │◀──────────────────────────────────────│
    │                                       │
    │ 4. Send chat message                  │
    │   channel_message_send(...)           │
    │──────────────────────────────────────▶│
    │                                       │
    │ 5. Receive chat messages (broadcast)  │
    │◀──────────────────────────────────────│
    │                                       │
```

Media signaling (SDP offer and answer, ICE candidates) goes to the SFU on its own WebSocket, not through Nakama. The chat channel carries no signaling. `OnChatMessage` and the chat validation still skip `"signal": true` messages, which older clients wrote into chat history.

### Built-in API and socket: what a client can call

A client gets crew data and changes a crew through the RPCs (§4). Of the built-in API of Nakama and of the realtime socket it can use the calls of the two tables. Hooks in `builtin_api_hooks.go` and `storage_hooks.go` refuse every other call with the error code 7 (`PERMISSION_DENIED`). The hooks run for a client call only. A call from the server runtime and the console API do not pass them.

| Built-in call | Rule |
|---|---|
| Account: sign-in and link | See "Sign-in and link" below |
| Account: unlink | Refused. No client removes a sign-in from an account |
| Account: `Authenticate`, `Link` and `Unlink`, which take the name of the provider as text | Refused. Each provider that m3llo uses has a call of its own |
| Account: session refresh, read, update, delete | Not changed by these hooks. `BeforeUpdateAccount` holds the name rule (§4.4) |
| `ListUserGroups` | The crews of the caller only |
| `ListGroups` | With no name: open crews only. With a name: the crew with that full name, when it is open or the caller is a member of it. The wildcards of the name filter are plain characters |
| `JoinGroup` | An open crew. The join of an invite-only crew is refused and makes no join request (§8) |
| `ListGroupUsers` | For the owner, an admin or a member of the crew. The answer has no provider ids |
| `GetUsers` | By user id. A lookup by username or by a provider id is refused. The answer has no provider ids (Apple, Google, Steam, Facebook, Game Center) |
| `ListChannelMessages` | The chat of a crew. Nakama checks that the caller is a member of the crew |
| `LeaveGroup` | For the owner, an admin or a member of the crew. Another caller is refused, with the same answer for a crew that does not exist. The only owner of a crew with other members hands the crew over first: an admin before a member, and among equals the one who joined first (spec 16 section 10.1). The leave is refused with `UNAVAILABLE` (14) when the crew cannot be handed over. The leave of the only member of a crew is refused (`INVALID_ARGUMENT`, 3): Nakama would delete the crew. `AfterLeaveCrew` runs after a leave |
| `CreateGroup` | An open group with a listed word in its name or its description is refused with `PUBLIC_CREW_WORD` (3) (features/MODERATION.md section 5). The after hooks of `crews.go` run |
| `KickGroupUsers`, `DeleteGroup` | Not changed. The role rules of Nakama hold, and the after hooks of `crews.go` and `ledger_purge.go` run |
| Storage | See §6 |
| Every other call: `UpdateGroup`, `AddGroupUsers`, `BanGroupUsers`, `PromoteGroupUsers`, `DemoteGroupUsers`, friends, stored notifications, leaderboards, tournaments, matches, parties, matchmaker, purchases and subscriptions | Refused |

| Socket message | Rule |
|---|---|
| `channel_join` | The chat of a crew (type 3). A room and a direct message are refused. Nakama checks that the caller is a member of the crew |
| `channel_leave`, `channel_message_send`, `channel_message_update`, `channel_message_remove` | Not changed. `BeforeChannelMessageSendHook` checks a message |
| `status_follow` | By user id. The server keeps the ids of the caller and of the members of the crews of the caller, and drops every other id. A follow by username is refused |
| `rpc`, `ping`, `pong` | Not changed |
| Every other message: `status_unfollow`, `status_update`, the match, matchmaker and party messages | Refused |

A member of a crew is its owner, an admin or a member. A join request and a ban are rows of the crew too, and are not a membership.

### Sign-in and link

`registerSignInHooks` (`sign_in.go`) registers the hooks. The rules are the same for a sign-in and for a link of that sign-in to an account.

| Sign-in | The server accepts |
|---|---|
| Device, email | What Nakama accepts |
| Google | An id token that Google signed (Nakama checks that) for one of our client ids: `aud`, and `azp` when the token has it, is `GOOGLE_CLIENT_ID` or one of `GOOGLE_EXTRA_CLIENT_IDS` |
| Apple | An id token that Apple signed (Nakama checks that) for `APPLE_CLIENT_ID` or one of `APPLE_EXTRA_CLIENT_IDS` |
| Custom, with `provider` = `discord` | A token that Discord confirms and that was made for `DISCORD_CLIENT_ID`. Discord names the app of a token (`GET /oauth2/@me`) |
| Custom, with `provider` = `twitch` or `steam` | A token or an OpenID answer that the provider confirms (specs/06-SOCIAL-LOGIN.md). A Steam answer must have each `openid.*` field one time, a signature that covers `claimed_id`, and a `claimed_id` of steamcommunity.com |
| Custom with no provider or with another one | Nothing. `PERMISSION_DENIED` (7) |
| Facebook, Facebook Instant Games, Game Center, the Steam ticket of Nakama | Nothing. `PERMISSION_DENIED` (7). No client uses them |

The two variables with `EXTRA` are lists with commas. With no client id for Google, Apple or Discord, the server refuses every sign-in of that provider. A token that fails the check gets `UNAUTHENTICATED` (16).

**A pause of new accounts (§4.9).** Everybody with an account signs in as usual.

| Sign-in during a pause | The server |
|---|---|
| Device with an account | Accepts it |
| Device with no account | Refuses it with `UNAVAILABLE` (14, HTTP 503) and the text "New accounts are closed for a short time. Try again later." An app can show this text. The desktop app and the web lounge show their own text for a failed sign-in |
| Device, when the look at the devices fails | Lets it go on with `create` false |
| Email, Google, Apple, custom | Sets `create` to false. A person with no account gets the answer of Nakama for an unknown account. The clients never make an account in these ways |

With no pause the server reads no table for a sign-in.

**The log.** The server writes one line for each sign-in and each link that it accepted, and one for each that a check refused. These lines have no token, no name and no email address.

| Line | Fields |
|---|---|
| `sign-in:` | `type` (`device`, `email`, `google`, `apple`, `discord`, `twitch`, `steam`), `user`, `created` |
| `sign-in linked:` | `type`, `user` |
| `sign-in refused:` | `call`, `caller` (empty before a session), and the reason. For a token of another app the reason has its `aud` or `azp`, which is public |

**Join requests.** A join request is a `group_edge` row with state 3. No client shows a join request or accepts one. `StartJoinRequestSweep` removes the join requests that exist, one time after each start of the module. Before it removes a row it logs the row at Info: crew id, user id and the update time of the row, one line for each row. At the end it logs how many rows it removed.

---

## 8. Invite Code System

Invite codes are 8-character alphanumeric strings (format: `XXXX-XXXX`), generated server-side from the secure random source when a crew is created and on each `create_invite_code`. They're stored in Nakama storage with the system user as owner. Lookups of codes that do not exist have a limit (features/CREW-INVITES.md section 2.1).

**Flow:**
1. Creator creates crew → `create_crew` RPC generates code → returns code to client
2. Creator shares code (copy-to-clipboard in the new-crew modal)
3. Recipient enters code → `join_by_invite_code` RPC looks up code → joins the crew
4. Invited users (selected during crew creation) receive Nakama notifications with crew details

**`join_by_invite_code`** adds the caller to the crew with `GroupUsersAdd` and
an empty caller ID (system authority). A valid invite code is the
authorization, for open and private crews.

> **Do not use `GroupUserJoin`.** For a closed group it only files a join
> request (`group_edge.state` 3). New crews are private, so the caller never
> becomes a member, and the crew chat refuses them.

The built-in join of a client on an invite-only crew is refused (§7), so a client makes no join request. The row of the table for a pending join request is for a row that an older server made.

The RPC reads the caller's state in the crew first. `GroupUsersAdd` returns no
error for a banned user and does not add them.

| Case | Result | gRPC code |
|---|---|---|
| Unknown code, or the crew is deleted | `NOT_FOUND` | 5 |
| Caller is already a member | Success. The client opens the crew | — |
| Caller has a pending join request | Success. The request becomes a membership | — |
| Caller is banned | `PERMISSION_DENIED` | 7 |
| Crew is full | `RESOURCE_EXHAUSTED` | 8 |
| The add fails for another reason | `INTERNAL` | 13 |
| Too many lookups of codes that do not exist (features/CREW-INVITES.md section 2.1) | `FAILED_PRECONDITION` | 9 |

The client maps these codes to its text. Keep them stable.

---

## 9. Scaling Considerations

### Beta (Up to 10,000 users)

```
1x Nakama (4 vCPU, 8GB RAM)
1x PostgreSQL (2 vCPU, 4GB RAM)
1x TURN (2 vCPU, 4GB RAM, 1Gbps)

Estimated cost: ~$150-300/mo
```

### Growth (100,000+ users)

```
┌─────────────────────┐    ┌─────────────────────┐
│     US-EAST         │    │     EU-WEST         │
│  3x Nakama (HA)     │    │  3x Nakama (HA)     │
│  CockroachDB node   │◀──▶│  CockroachDB node   │
│  2x TURN            │    │  2x TURN            │
└─────────────────────┘    └─────────────────────┘

Estimated cost: ~$2,000-5,000/mo
```

---

## 10. Security

| Aspect | Implementation |
|--------|----------------|
| Transport | WSS (TLS 1.3) |
| Authentication | Nakama JWT tokens |
| Session | 24h expiry, refresh tokens (7-day) |
| Storage writes by a client | Refused, apart from the avatar of the caller and the chat read cursors of the caller. Every client delete is refused (§6) |
| TURN credentials | Time-limited HMAC-SHA1 (24h TTL) |
| Rate limiting | Nakama built-in + nginx |
| DDoS protection | Cloudflare |
| Built-in API and socket | A client can make the calls that the clients make, each with its rule. Every other call is refused (§7) |
| Storage permissions | System-owned data: server-only write. A client cannot list a collection. A client can read `avatars/current` of a user and its own objects, nothing else (§6) |

---

## 11. Monitoring

| Metric | Source | Alert Threshold |
|--------|--------|-----------------|
| WebSocket connections | Nakama | >90% capacity |
| Message throughput | Nakama | >10k/s per instance |
| SFU connection success rate | Application | <85% |
| TURN relay usage | Coturn | >30% of connections |
| TURN bandwidth | Coturn | >80% capacity |
| Database connections | PostgreSQL | >80% pool |
| API latency (p99) | Nakama | >500ms |

### 11.1 Service events

An install can send small events about itself to a receiver of its own. The code is in `service_events.go`.

| Setting | Value |
|---|---|
| `MELLO_EVENTS_URL` | The full address that gets the events |
| `MELLO_EVENTS_KEY` | The key of the receiver. It goes into the header `Authorization: Bearer` |

Without both settings the server sends nothing. That is the default. Events never go to m3llo from an install of someone else.

One request holds one batch:

```json
{
  "v": 1,
  "service": "nakama",
  "guard": {"block": false, "pause": false},
  "boot": "9f2c4e1a7b3d5f60",
  "version": "f5e765a0",
  "dropped": 0,
  "events": [
    {"kind": "start", "n": 1, "at": 1798217384},
    {"kind": "trap_call", "detail": "AddFriends", "who": "Zk3v9QxT1mLb7RsA", "new": true, "n": 2, "at": 1798217384}
  ]
}
```

| Field | Meaning |
|---|---|
| `guard` | The two switches of the account guard (§4.9): which actions this install carries out |
| `boot` | A random value for each process |
| `version` | The commit of the deploy from `RENDER_GIT_COMMIT`, or empty |
| `dropped` | Events that were lost since the last batch that arrived |
| `events` | 1 to 200 events. Equal events are one entry with a count |
| `kind`, `detail` | Words from the code of the server |
| `who` | A keyed hash of the account id. Empty for a call with no account |
| `new` | The account is less than 24 hours old |
| `n`, `at` | How many, and the time of the first in Unix seconds |

| Kind | When | Detail |
|---|---|---|
| `start`, `alive`, `stopping` | The process starts, runs (once a minute), and gets the signal to stop | |
| `trap_call` | A built-in call that no client makes, refused (§7), or a storage call that is refused (§6) | The name of the call. `rt.` and the message for the socket |
| `refused_server_call` | A server-to-server RPC with no right to call it (§4) | The RPC |
| `new_account` | A sign-in made an account | The way: `device`, `email`, `google`, `apple`, `discord`, `twitch`, `steam` |
| `odd_device` | A new account has a device id that no m3llo app makes | `canary` for the signup check, else `other` |
| `refused_sign_in` | A provider or the server refused the token | The call |
| `provider_down` | Discord, Twitch or Steam gave no answer about a token | The provider |
| `invite_codes_limited` | The shared limit on invite code lookups is reached (§8), once in each window | |
| `account_blocked` | An action banned an account | |
| `accounts_paused` | An action started a pause of new accounts | |
| `action_refused` | An action was not carried out | `unknown_account`, `limit`, `unbanned` (the operator took a ban of the server back), `held` (the operator ended a pause less than 60 minutes ago) or `failed` |

Data rule: an event has no name, email, address, message or raw account id. It never has text that a caller sent.

The sender runs in the background. A request from a client never waits for it. It sends one second after the first event, and then at most every 5 seconds. The receiver answers with a 2xx status. After any other answer the sender keeps the events and tries again later, up to 200 entries. It counts what it cannot keep in `dropped`. A batch that gets status 400 is not sent again.

**Actions.** The receiver can answer a batch with status 200 and actions. The operator allows each of the two with its switch (§4.9). With the switch off, the server ignores the action.

```json
{"actions": [{"do": "block", "who": "Zk3v9QxT1mLb7RsA", "why": "a_word"}, {"do": "pause", "minutes": 30}]}
```

| Action | The server | Limits |
|---|---|---|
| `block` | Bans the account with this `who`, with `by` = `system` and `why` as the reason | Only an account that is less than 24 hours old. At most 20 in one hour. An account that has a ban is left alone. So is an account that this process banned before: when the operator unbans it, the server does not ban it again until a restart |
| `pause` | Pauses new accounts for `minutes` | At most 30 minutes. A pause that runs is not made longer. None starts within 60 minutes after the operator ended one |

- A `block` over the limit is refused, and a pause of 30 minutes starts when its switch is on.
- `who` is the keyed hash of the events. The server compares it with its own accounts, so no account id leaves the install.
- `why` is one word of 1 to 32 characters, `a` to `z` and `_`. Any other text is left out.
- An answer has at most 200 actions and 64 KB. An answer that is not valid has no actions. The batch counts as arrived in every case.
- No action runs while the process stops.
- Use an `https` address for a receiver that answers with actions.

### 11.2 Call log

The server writes which calls an account makes to its own log. It does this for a new account, for 24 hours after the sign-up. It also does it for an account that made a `trap_call` or a `refused_server_call`, for 24 hours after the last one. Other accounts have no line.

```
calls: account=<account id> ok=crew_feed:3,ListGroups:1 refused=join_by_invite_code:5
```

There is one line for each account and minute, and only for a minute with calls. A line has the names of the calls and how many. It has no payload, no crew and no name. A sign-in and a `trap_call` have a line of their own at the time of the call. The lines stay in the log of the install. They are not part of the service events. The code is in `call_log.go`.

---

## 12. API Reference

### REST Endpoints (via Nakama)

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| POST | `/v2/account/authenticate/device` | No | Device auth (onboarding) |
| POST | `/v2/account/authenticate/email` | No | Email login |
| POST | `/v2/account/authenticate/custom` | No | OAuth (Discord, Steam, etc.) |
| GET | `/v2/account` | Yes | Get current user |
| GET | `/v2/user/group` | Yes | List user's crews |
| POST | `/v2/group/{id}/join` | Yes | Join an open crew (§7) |
| POST | `/v2/group/{id}/leave` | Yes | Leave crew. The client calls it for "Leave crew" (§7) |
| POST | `/v2/rpc/create_crew` | Yes | Create crew + avatar + invite code |
| POST | `/v2/rpc/update_crew` | Yes | Update crew name, description, avatar, privacy, invite policy |
| POST | `/v2/rpc/delete_crew` | Yes | Delete crew (owner only) |
| POST | `/v2/rpc/change_crew_role` | Yes | Promote/demote crew member (owner only) |
| POST | `/v2/rpc/kick_crew_member` | Yes | Kick member from crew |
| POST | `/v2/rpc/discover_crews` | No (`http_key`) | Paginated public crew list, curated (§4.3) |
| POST | `/v2/rpc/get_crew_avatar` | No (`http_key`) | Fetch crew avatar base64 |
| POST | `/v2/rpc/search_users` | Yes | Search users by display name |
| POST | `/v2/rpc/join_by_invite_code` | Yes | Join crew via invite code |
| POST | `/v2/rpc/get_ice_servers` | Yes | Get STUN/TURN credentials |
| POST | `/v2/rpc/start_stream` | Yes | Announce stream start |
| POST | `/v2/rpc/stop_stream` | Yes | Announce stream end |
| POST | `/v2/rpc/stream_live` | Yes | Advertise a started stream when the host's track is open |
| POST | `/v2/rpc/stream_picture` | Yes | The newest SFU snapshot of a live stream |
| POST | `/v2/rpc/refresh_stream_token` | Yes | New SFU token for a stream session (host or viewer) |
| POST | `/v2/rpc/stream_thumbnail_upload` | Yes | Upload stream thumbnail |
| POST | `/v2/rpc/post_clip` | Yes | Store clip metadata in the durable store |
| POST | `/v2/rpc/crew_feed` | Yes | The crew feed: the zones and Crew history |
| POST | `/v2/rpc/clip_upload_url` | Yes | Get presigned PUT URL for S3/R2 upload |
| POST | `/v2/rpc/clip_upload_complete` | Yes | Confirm upload, set media_url |
| POST | `/v2/rpc/chat_upload_url` | Yes | Presigned PUT for a chat image |
| POST | `/v2/rpc/chat_delete_images` | Yes | Remove own chat image objects |
| POST | `/v2/rpc/chat_react` | Yes | Add or remove a reaction |
| POST | `/v2/rpc/chat_reactions` | Yes | Reactions of many messages |

### WebSocket Messages

| Type | Direction | Description |
|------|-----------|-------------|
| `channel_join` | Client→Server | Join crew channel |
| `channel_leave` | Client→Server | Leave crew channel |
| `channel_message_send` | Client→Server | Send chat/signal message |
| `channel_message` | Server→Client | Receive chat/signal message |
| `presence_event` | Server→Client | Member join/leave notification |
| `status_follow` | Client→Server | Follow the online state of crew mates (§7) |
| `notifications` | Server→Client | Invite notifications, system alerts |

---

## Voice State Correctness (v0.3)

Backend changes that make the Nakama-authoritative voice roster correct and durable (see authority model in [02-MELLO-CORE.md](./02-MELLO-CORE.md), client behaviour in [11-PRESENCE-CREW-STATE.md](./11-PRESENCE-CREW-STATE.md)).

- **Idempotent same-channel `voice_join`.** Re-joining the channel a user is already in is a no-op for membership: it skips the `voiceLeaveInternal` remove-then-add and the `voice_left`/`voice_joined` churn, preserves `JoinedAt`, and just re-issues the SFU token / returns the snapshot. Prevents roster flicker on reconnect.
- **Atomic join + capacity check.** The three voice maps (`voiceRooms` / `voiceUserChannel` / `voiceChannelCrew`) are mutated in a single critical section, closing the capacity TOCTOU.
- **Voice cleanup on kick / leave-crew.** Kick and `AfterLeaveCrew` paths now evict the user from any voice room (previously left ghosts).
- **Sequenced + coalesced `voice_update`.** Pushes carry a per-crew monotonic `seq` and are debounced to avoid VAD push storms.
- **Tighter GC with grace + consecutive detections.** `voiceRoomGC` now combines: offline grace (`30s`), stale-online threshold (`5m`), and `2` consecutive stale detections before pruning. This reduces false-prune churn during transient reconnects while still removing ghosts.
- **SFU reconcile oracle with miss hysteresis.** For SFU crews, Nakama pulls the SFU admin session API (`/admin/api/session/{id}`, `SFU_ADMIN_PASSWORD`) to correct membership drift, then re-pushes a sequenced update. Pruning requires `2` consecutive SFU misses and respects a `45s` post-join grace. A session that no SFU has counts as a miss: every voice room uses the SFU. A failed lookup does not prune.
- **`dev_fault` RPC (dev/test only).** Alongside `dev_seed_state` (§4.7), injects drift for testing: force a ghost voice member, force `voice_leave`, drop the next push. Used by the reconcile/resync tests.
- **Diagnostic upload URL RPC.** Issues a short-lived presigned PUT URL so production clients can upload a captured diagnostic log bundle (see [15-DEBUG-TELEMETRY.md](./15-DEBUG-TELEMETRY.md)).

---

*This spec defines the backend. For development setup, see [05-GETTING-STARTED.md](./05-GETTING-STARTED.md).*

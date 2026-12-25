# Crew Invites

> **Component:** Invite system (Backend · Cloudflare · Client)
> **Status:** Implemented
> **Related:** [12-NATIVE-PLATFORM.md](./12-NATIVE-PLATFORM.md) §9, [04-BACKEND.md](./04-BACKEND.md) §8, [00-ARCHITECTURE.md](./00-ARCHITECTURE.md), [13-VOICE-CHANNELS.md](../13-VOICE-CHANNELS.md), [SFU-INTEGRATION.md](./SFU-INTEGRATION.md), [mello-sfu 01-SFU.md](https://github.com/mollohq/m3llo-sfu/blob/main/01-SFU.md) §5

---

## 1. Overview

Shareable invite links let any crew member invite people to their crew. A link
pasted anywhere (Discord, iMessage, Reddit) renders an Open Graph preview card.

Opening the link shows the **invite page** (§9). This spec also calls it the
lounge, the name of its folder. The page leads with the member who sent the
link, and its one main button is the install. Browser voice is the bridge:
after the install click, a guest hears the crew and speaks to them while the
app installs, without an account. A phone, and a PC that cannot install, get
browser voice without the install click. Streams, replays, clips and chat need
the app.

**User-facing link format:** `https://m3llo.app/join/{code}`

**Deep link format:** `mello://join/{code}`

The lounge does not fire the deep link on its own. Its "Open in m3llo"
button opens it (§9.2). On a download, the lounge copies the web link to the
clipboard, and a fresh install reads it on its first launch (§7.1).

---

## 2. Invite Code

Format: `XXXX-XXXX` (alphanumeric, uppercase, no I, O, 0 or 1). The characters
come from the secure random source of the system (`crypto/rand`).

A crew gets its first code at creation time, from the `create_crew` RPC. A crew
can have many codes. `create_invite_code` writes a new one on every call and
tags it with the caller's user ID, so a code identifies the member who shared it.

Codes are stored in Nakama Storage under the system user in one collection:

- **`invite_codes`**: the key is the code. The value holds `crew_id`,
  `inviter_user_id` when a member created the code, and `strong: true` for a
  code from the secure random source. An older code has no `strong`.

The write of a new code is create-only. A key that exists keeps its crew, and
the new code gets another key.

There is no crew→code index. A member gets a shareable link by calling
`create_invite_code`, which returns a fresh code. Only a member of the crew
gets a code. A user with a pending join request is not a member and gets
PERMISSION_DENIED (7).

A crew can also have one custom name, a gift of crew quests
(`CREW-QUESTS.md` section 3.2). It is a key in the same collection, with
`custom: true`, so `/join/{name}` works where `/join/{code}` does. A name in
the shape of a generated code is refused. When the crew changes its name, the
old one keeps `held_until` and still leads to the crew for 30 days. The random
codes keep working.

Two helpers in `invite_codes.go` own the storage convention:

| Function | Purpose |
|---|---|
| `normalizeInviteCode` | Trims and upper-cases a user-supplied code |
| `lookupInviteCode` | Resolves a code to `crew_id` and `inviter_user_id` |

Every caller uses them. Do not read the collection directly.

### 2.1 The limit on lookups

**File:** `backend/nakama/data/modules/invite_code_limit.go`

`lookupInviteCode` counts the codes that do not exist, in windows of 10
minutes. A code that exists and a storage failure do not count. The counts are
in the memory of the node.

| Limit | Count | Over the limit |
|---|---|---|
| One account | 10 | Every lookup of the account is refused |
| All callers together, with and without a session | 60 | A code with `strong` resolves. Every other code is refused, with the same answer for a code that exists and one that does not |

The refusal is `FAILED_PRECONDITION` (9), "too many join attempts, try again
later". It is not code 8: a client shows 8 as "This crew is full." The client
shows 9 as a failure to try again. The invite page of the site shows "not
found" for a refused page load, and its voice shows "Too many attempts. Wait a
moment and try again."

The log gets one warning in each window when the shared limit is reached.

---

## 3. Backend RPC: `resolve_crew_invite`

**File:** `backend/nakama/data/modules/invite_codes.go`

**Purpose:** Return public crew info for a given invite code. Called by the Cloudflare landing page (server key), the OG image generator (server key), and the client. The client uses its bearer token, or the HTTP key when no session exists (a fresh install opened from an invite link, §7).

**Request:** `{ "code": "XXXX-XXXX" }`

**Response:** `ResolveCrewInviteResponse`

| Field | Notes |
|---|---|
| `crew_name`, `avatar_seed`, `crew_id` | Always present |
| `highlight` | One line from the latest weekly recap. Empty when no recap exists |
| `member_count`, `members` | Up to 5 previews, shuffled |
| `top_game`, `longest_session_min`, `most_active` | From the latest recap |
| `inviter_display_name`, `inviter_avatar_seed` | Present when the code carries an inviter and that user is the owner, an admin or a member of the crew now. Absent for a code with no inviter, and for an inviter who left, was removed or banned, or has only a join request |
| `banner_url`, `banner_version` | The crew banner (`CREW-QUESTS.md` section 3.1). Absent when the crew has none. The version changes on every save |
| `recent_clips` | Up to 4. **Includes `media_url`** |
| `session_snapshots` | Up to 8 image URLs |

**Logic:**
1. Resolve the code with `lookupInviteCode`. Return `NOT_FOUND` if missing,
   and `FAILED_PRECONDITION` over the limit of §2.1.
2. Read the group for name, member count and members.
3. Name the inviter only while the inviter is a member of the crew. The check
   is the one of the inviter block of `guest_crew_feed` (§4.6,
   `inviterMemberName`). It uses the member list of step 2, so it makes no
   read for a crew whose list fits one page of 100 rows. The account read of
   the inviter is gone for that case.
4. Build `highlight` and the recap fields from the crew event ledger.
5. Read clips and snapshots from the ledger.

A link holder reads the inviter name before the join: the link preview, the
welcome screen and the join modal. The join does not use this field.
`join_by_invite_code` reads the inviter from the code and records it in the
`member_joined` event, also when the inviter left the crew.

The highlight approach was chosen over `online_count` to avoid O(n) presence reads per request.

This RPC is callable with the Nakama HTTP key (via `?unwrap=true&http_key=...`) so Cloudflare Functions can call it without a user session.

> **`recent_clips` and `session_snapshots` carry playable media.** Any caller
> that serves a browser must strip them. The lounge uses `guest_crew_feed`
> (§4) for this reason. Only the OG image generator and the client consume this
> RPC's media fields.

---

## 4. Guest Sessions

**File:** `backend/nakama/data/modules/guest_sessions.go`

A **guest** is an anonymous browser participant who followed an invite link.

| Property | Value |
|---|---|
| Identity | Nakama device account, created on join |
| Crew membership | None. The guest never joins the Nakama group |
| `isCrewMember` | False |
| Capability | Voice only |

The guest sits in the real voice room next to members. Every native client sees
the guest arrive.

### 4.1 What a guest can do

| Action | Guest | Member |
|---|---|---|
| Hear the crew | Yes | Yes |
| Speak | Yes | Yes |
| See who is in the channel | Yes | Yes |
| See clip and session metadata | Yes | Yes |
| Play a clip or a replay | No | Yes |
| Watch a live stream | No | Yes |
| Send chat | No | Yes |
| Stream, clip, overlay | No | Yes |

### 4.2 `guest_voice_join`

Auth: a device session. Crew membership is **not** required.

**Request:** `{ "code": "XXXX-XXXX", "nickname": "…", "channel_id": "…" }`

`channel_id` is optional and defaults to the crew's default channel. A
`channel_id` that is not a channel of the crew of the code fails with
`CHANNEL_NOT_FOUND` (code 5). An invite of one crew gives no seat in a channel
of another crew.

**Response:** `success`, `crew_id`, `channel_id`, `channel_name`, `voice_state`,
`mode` (always `sfu`), `sfu_endpoint`, `sfu_token`, `expires_in`.

**Order of checks:**
1. Resolve the code with `lookupInviteCode`.
2. Reject when the crew of the code no longer exists. The error is the one for
   an unknown code (`invalid invite code`, code 5). A code outlives its crew:
   the purge of a deleted crew does not list the codes.
3. Reject when `guest_policy` is `off`.
4. Apply the per-code rate limit.
5. Reject when SFU auth is not configured.
6. Resolve the channel with `resolveVoiceChannel`. Reject a `channel_id` that
   is not in the channel list of the crew.
7. Reject when the channel is at the guest cap.
8. Seat the guest with `joinVoiceRoom`. It rejects a room that another crew
   owns (`13-VOICE-CHANNELS.md` section 3.2).
9. Sign the SFU token. On failure, release the seat and return an error.

### 4.3 Two rules that differ from `voice_join`

**No membership check.** Holding a valid invite code is the authorization.

**No crew kill switch.** The SFU is the only voice transport, for members
and guests. `voice_join` also checks the crew flag `"sfu_enabled": false`;
the guest join does not. When the SFU cannot issue a token, the RPC fails. It
does not seat a guest who can neither speak nor hear.

Both paths call the same `resolveVoiceChannel`, `joinVoiceRoom` and
`issueVoiceSFUToken` in `voice_state.go`. Do not fork them. A second copy will
drift from the roster, presence and push behaviour that members see.

### 4.4 Guests and the weekly recap

`joinVoiceRoom` calls `recordLedgerSession`, which returns early for a guest.

The crew event ledger feeds the weekly recap. Without this guard, a visitor who
sits in voice for 40 minutes can become the crew's most active member.
`updateLastSeen` is skipped for the same reason.

Two tests fail if the guard is removed.

### 4.5 `guest_voice_leave`

Auth: a device session. Releases the seat and forgets the guest session.

### 4.6 `guest_crew_feed`

Auth: the Nakama HTTP key. No user session. A call with a user session gets
PERMISSION_DENIED (7).

This is the read path for the lounge. It returns a **public-safe projection**.

| Data | Guest sees |
|---|---|
| Crew name, member count, member names | Yes |
| Inviter name | Yes, while the inviter is a member of the crew |
| Head2head titles that the inviter holds | The id and the name of each title |
| The inviter's own head2head values | Yes, when the request asks for them. Ten of the 13 titles, no clock time |
| Head2head titles and values of other members | No |
| Weekly recap, including per-player win/loss | Yes |
| Clip type, clipper, duration, game | Yes |
| Clip file address | No |
| Stream name, duration, viewers | Yes |
| Stream snapshot images | No. A `has_snapshots` flag only |
| User IDs | No |

The guest-visible structs have no field for `MediaURL`, `LocalPath` or
`SnapshotURLs`. A leak therefore needs a new field, not a missed condition. The
tests serialize the payload and search the text for forbidden strings.

`collectGuestClips` reads clips from both places a crew keeps them: the durable
`crew_clips` document and `clip` events in the event ledger. Reading one source
under-reports. It de-duplicates on clip ID.

#### The inviter

**File:** `backend/nakama/data/modules/guest_inviter.go`

The page of a link is the page of the member who shares it. The feed names
that member in the `inviter` block.

**Request:** `{ "code": "XXXX-XXXX", "inviter_values": true }`

`inviter_values` is optional. The page load sends it. The voice poll sends
the code only.

```json
"inviter": {
  "display_name": "Jonas",
  "badges": [
    { "key": "the_carry", "name": "The Carry" }
  ],
  "values": [
    { "key": "the_carry", "name": "The Carry", "value": "4,167", "unit": "h" },
    { "key": "the_collector", "name": "The Collector", "value": "37", "unit": "installed" },
    { "key": "locked_in", "name": "Locked In", "value": "21.5", "unit": "h" }
  ]
}
```

| Field | Content |
|---|---|
| `display_name` | The display name of the inviter, else the username. The same text as `inviter_display_name` |
| `badges` | The head2head titles that the inviter holds in this crew now (`HEAD2HEAD.md` section 8). Never null. Empty for an inviter who holds no title |
| `badges[].key` | The title id, one of the 13 ids of `HEAD2HEAD.md` section 2 |
| `badges[].name` | The English name of the title |
| `values` | The inviter's own head2head values (`own_values`, `HEAD2HEAD.md` section 5). Present only when the request has `inviter_values: true`. Then never null: empty for an inviter with no value yet |
| `values[].key`, `values[].name` | The title id and the English name, as in `badges` |
| `values[].value` | The value as text, as the head2head card draws it: `"4,167"`, `"21.5"` |
| `values[].unit` | `h`, `installed`, `games`, `%`, `min`, `clips`, `sessions` or `wins` |

Both lists are in the display order of the head2head card: The Carry, Night
Owl, The Collector, Locked In, Has a Life, Sampler, One Trick, then the six
session titles.

Three of the 13 titles are never in `values`. A badge can name each of them.

| Title | Why it is not in `values` |
|---|---|
| `night_owl` | The value is a local clock time. A clock time does not leave the crew |
| `last_one_up` | The value is a local clock time |
| `has_a_life` | The value repeats `locked_in`. Both are the game hours of the last 7 days: in a crew the titles differ by who holds them, the most or the fewest. For one member the figure is the same |

So the order of `values` is: `the_carry`, `the_collector`, `locked_in`,
`sampler`, `one_trick`, `mouth`, `marathon`, `clipper`, `rage_quit`, `winner`.
The page draws the list as it gets it.

- A badge has no value, no unit, no time and no user ID.
- `values` has an entry for each title that the inviter has data for,
  contested or not. A title with no data is not in the list. So the inviter
  of a crew of one has values and no badge.
- A value is the figure of the member, not of the crew. A member has the same
  values in every crew.

| Case | `inviter` | `inviter_display_name` |
|---|---|---|
| The inviter is the owner, an admin or a member of the crew | Present | Present |
| The link has no inviter: the custom invite name of the crew (§2), or a code with no `inviter_user_id` | Absent | Absent |
| The inviter left the crew, was removed or banned, or has only a join request | Absent | Absent |
| The account of the inviter is deleted | Absent | Absent |

- The two fields are both present or both absent. `inviter_display_name` stays
  for a page that does not read the block.
- There is no consent check and no setting. A member shares the titles and
  the values when the member shares the link.
- No title and no value of another member is in the feed.
- `resolve_crew_invite` (§3) makes the same membership check for its
  `inviter_display_name`.

**Cost.** The lounge calls this RPC every few seconds for the voice roster.

- The membership check uses the page of the member list that the feed reads
  for the member names. When that page is the whole list, the check makes no
  read. For a crew of more than 100 rows, and an inviter not on the page, the
  feed reads the state of the inviter in the crew and the account.
- The feed reads only the holder of each title from the holders doc. It never
  computes the doc. A crew with no doc has no badge until a member opens the
  crew feed.
- The server keeps the holders of a crew in memory for 60 seconds
  (`guestHoldersTTL`), in each Nakama process. So a title that changed hands
  shows on the page up to 60 seconds late. A failed read is not kept.
- The values cost three storage reads: the library doc, the game stats docs
  and the activity doc of the inviter. The server makes them only for a
  request with `inviter_values: true`. It does not keep the values.
- A link with no inviter, and an inviter who is not a member, cost no read
  for the values.
- Measured: the read of the holders costs 2 ms for a crew of 50 and 9 ms for a
  crew of 100, one time in 60 seconds for each crew.

### 4.7 Limits

Every limit is enforced on the server. The browser cannot change them.

| Limit | Value | Constant |
|---|---|---|
| Guests per voice channel | 3 | `MaxGuestsPerVoiceChannel` |
| Session length | 30 minutes | `GuestSessionTTL` |
| Joins per invite code | 1 per 2 seconds | `GuestJoinMinInterval` |
| Nickname length | 24 runes | `maxGuestNicknameLen` |

The voice reconciler calls `ExpireGuestSessions` on each tick. A closed browser
tab sends no leave, so the TTL is the only thing that removes that guest.

`sanitizeGuestNickname` cleans the name before the crew sees it. It removes
control characters, collapses whitespace, and truncates on runes, not bytes.

### 4.8 Cost

Guests always use the SFU. An invite to any crew can therefore create SFU
traffic, including for crews without the premium entitlement. Voice is about
40 kbit/s for each participant. The limits in §4.7 bound the exposure.

### 4.9 `report_invite_step`

Auth: a server-to-server RPC (spec 04 section 4): the Nakama HTTP key, and the
server secret when one is set. The RPC refuses a call with a user session, so
a client cannot set a step.

The invite page reports two steps (§9.6). The server keeps the first time of
each step in the crew's quest record (CREW-QUESTS.md section 2).

| Field | Content |
|---|---|
| `code` | The invite code, or the custom invite name, of the link |
| `step` | `opened`: the page loaded in a browser. `install`: a click on a download button |
| `call` | With `opened`: true when a member was in voice |
| `device` | With `opened`: `desktop` or `phone` |
| `os` | With `install`: `windows`, `macos` or `linux` |

- The first report of a step wins. A later report changes nothing.
- A value the server does not know is stored as empty.
- An unknown step is refused (code 3). An unknown code is refused (code 5).
- A crew without a quest record gets no write.
- The payload says nothing about the visitor: no id, no name, no address.
- The write sends no `feed_changed`.

`joinVoiceRoom` marks `guest_voice_ms` in the same record the first time a
guest and a member sit in one voice room.

---

## 5. Client: Deep Link Parsing

**File:** `client/src/deep_link.rs`

The `DeepLink` enum handles two URL patterns:

- `mello://join/{code}` → `DeepLink::Join { code }`
- `mello://crew/{id}` → `DeepLink::Crew { id }`

`parse_invite_input(text)` reads what a user types or pastes into an invite field. It returns the code as `XXXX-XXXX`, or `None`. It accepts:

- a web link: `https://m3llo.app/join/{code}`, with or without the scheme and `www.`, and with a trailing slash, a query or a fragment
- a deep link: `mello://join/{code}`
- a bare code, in any case, with or without the dash

Leading and trailing spaces do not matter. The invite-code card (§8.5) and the Discover field (§8.4) both call this function.

`lounge_link_code(text, lounge_host)` reads the clipboard at startup (§7.1). It is stricter than `parse_invite_input`, because the user did not type the text. It accepts only `https://{lounge_host}/join/{code}`, with `http`, `www.`, a trailing slash, a query or a fragment. A bare code, a deep link, a text longer than 256 bytes and any other text return `None`. An empty `lounge_host` accepts any host.

`extract_deep_link()` reads `argv[1]` at startup. The `mello://` scheme is registered in `Cargo.toml` via `osx_url_schemes = ["mello"]` for macOS app bundles.

---

## 6. Client: Deep Links to a Running App

**Files:** `client/src/ipc.rs`, `client/src/platform/macos_url_events.rs`, `client/src/poll_loop.rs`

A deep link can reach an app that already runs. Windows and Linux start a second instance with the URL in argv. macOS does not.

### 6.1 Windows and Linux: IPC relay

When m3llo is already running and the OS launches a second instance (via `mello://join/...`), the second instance must relay the URL to the running instance instead of silently dropping it.

**Mechanism:** Platform-specific one-shot IPC using a shared endpoint derived from the app lock name (`app.mello.desktop`).

- **macOS/Linux:** Unix domain socket at `/tmp/app.mello.desktop.sock`. The first instance binds a non-blocking `UnixListener`. The second instance connects, writes the URL as a newline-terminated string, and exits.
- **Windows:** Named pipe at `\\.\pipe\app.mello.desktop`. The first instance runs a background thread that blocks on `ConnectNamedPipe` in a loop, reading one line per connection and forwarding it via `mpsc` channel. The second instance opens the pipe as a regular file and writes the URL.

**Cleanup:** The `IpcListener` removes the socket file on drop (Unix). The socket is also cleaned up before bind to handle stale files from crashes.

### 6.2 macOS: Apple Event

macOS never puts the URL in argv, and it does not start a second instance. LaunchServices sends a `kAEGetURL` Apple Event to the app: at a cold start, and while the app runs.

`macos_url_events::install()` registers a handler with `NSAppleEventManager`. `lib.rs` calls it before any Slint code. AppKit can install its own `kAEGetURL` handler while the app finishes launching. The module therefore also registers again on `NSApplicationWillFinishLaunchingNotification`. The handler queues the URL.

At a cold start the event arrives after startup. The URL takes the path of §6.3, not `pending_deep_link`.

### 6.3 Dispatch

The poll loop (`poll_loop.rs`, 100 ms timer) takes the relayed URLs and the macOS queue on each tick. `dispatch_running_link` parses each URL with `deep_link::parse()` and sends `Command::ResolveCrewInvite` or `Command::SelectCrew` at once. It does not use `pending_deep_link`.

The resolve answer decides the screen (`handlers::crew`). For a fresh install, `opens_onboarding` is true on step 1, and the answer opens the welcome screen (§7). For anyone else it opens the join modal (§8.3).

> **The relay on step 1 is the lounge's second way in.** The installer can
> start the app before the user presses "Open in m3llo". The link then
> reaches an app that shows step 1. It must open the welcome screen, not the
> join modal. `flow_tests::a_relayed_join_link_on_step_one_opens_the_welcome_screen`
> sends the link over a real IPC endpoint and checks this.

---

## 7. Client: Startup Deep Link Dispatch

**File:** `client/src/main.rs`, `client/src/handlers/auth.rs`

On startup, `extract_deep_link()` parses `argv[1]` into a `DeepLink` and stores it in `AppContext::pending_deep_link`.

**Fresh install** (no session, no device account, onboarding before the account exists): a join link is resolved at once, before an account exists. Onboarding skips step 1 and opens the welcome screen. It names the inviter and the crew. "Join {crew}" opens step 2, and finalize joins the crew by its invite code. "Not now" opens step 1 and forgets the invite. Step 2 has "Back", which opens the welcome screen again with the invite kept. The crew tile on these screens shows the crew avatar (§8.3). See [01-CLIENT.md](../01-CLIENT.md) §6.2. File: `client/src/onboarding_invite.rs`.

An invite typed in the card on step 1 (§8.5) takes the same path, also for a machine with a device account.

### 7.1 The invite on the clipboard

The installer cannot carry the invite. On a download the lounge copies `https://m3llo.app/join/{code}` to the clipboard (§9.2). The app reads it once, in `onboarding_invite::dispatch_at_startup`.

The client reads the clipboard only when all of these are true:

- The machine is a fresh install: `opens_onboarding` is true.
- Startup resumes `Loading`. This is the first launch. A later launch is on step 1 or further. An invite that the user declined with "Not now" must not open again.
- No deep link arrived in argv.

The client reads the text with `lounge_link_code` (§5) and the lounge host. A valid code becomes `pending_deep_link`, and takes the path of a deep link.

Any other text is ignored. The client does not log, store or send it. The client does not change the clipboard.

**e2e.** An `e2e` build reads the file in `MELLO_E2E_CLIPBOARD_FILE` instead of the system clipboard. The driver gives each journey run one file, the clipboard of its machine. `qa/journeys/invite-lounge-download.ts` (flow INV-10) drives the local lounge and both ways into the app. It needs the lounge on `localhost:8788` (`npm run dev` in mello-site).

**Lounge host.** `Config::lounge_host` in mello-core, next to `nakama_host`. It is set at compile time from `LOUNGE_HOST`. `release.yml` sets `m3llo.app`. A build without it has an empty host, and accepts a join link on any host. Use this for a local lounge.

**macOS.** A deep link at a cold start arrives after startup (§6.2). Startup can then read the clipboard first. When both hold an invite, the deep link resolves last and replaces the clipboard invite.

**A second way in.** The user can copy something else before the first launch. The lounge's "Open in m3llo" button then carries the invite (§6.3).

**Any other case:** the link is dispatched after authentication completes:

- **Returning user:** dispatched on `Event::LoggedIn` (after `Command::LoadMyCrews`).
- **Device account in onboarding:** dispatched on `Event::OnboardingReady` (after onboarding finishes and crews are loaded).

`dispatch_pending_deep_link()` takes the pending link and sends the appropriate command to mello-core.

---

## 8. Client: In-App Flows

### 8.1 Sharing an invite link

**Entry points:**
- "Invite" icon button in the crew panel header (`crew_panel.slint`)
- "Invite your crew" in the People zone of the crew feed, while a seat of the first five is open (`feed_board.slint`)

**Flow:**
1. User clicks invite button.
2. `invite-share-requested` callback fires. Rust reads the `invite_code` from the active crew's data model.
3. Constructs the full URL: `https://m3llo.app/join/{name}` when the crew has a custom name (`invite_name` in crew state), else `https://m3llo.app/join/{code}`. A copy also calls `report_invite_copied` once per crew.
4. Opens the `InviteShareModal` (`invite_share_modal.slint`) showing the URL and a "Copy link" button.
5. Clicking "Copy link" writes the URL to the system clipboard via `arboard` and visually confirms with "Copied!" + green button state.

### 8.2 Invite in the crew feed

**Files:** `client/src/handlers/zones.rs`, `client/ui/components/feed_board.slint` (`PeopleZone`)

The People zone of the feed (CREW-FEED-ZONES.md section 5) draws the first five: an octagon for each member, an open seat for each free one, and the red "Invite your crew" button while a seat is open. The button opens the invite share modal (section 8.1). Once the first five are complete the button goes, and the share link stays in the crew menu.

### 8.3 Join Crew confirmation screen

**File:** `client/ui/panels/join_crew_modal.slint`

Full-screen modal overlay shown when `DeepLink::Join` is dispatched:

- Inviter line: the inviter as an octagon, and "{inviter} invited you". No line when the invite has no inviter.
- Crew avatar (large, centered). The resolve answer has no avatar. The client sends `FetchCrewAvatars` with the crew ID, and the tile shows the initials until `CrewAvatarLoaded` arrives, and when the crew has none. Core calls `get_crew_avatar`, which needs no session.
- Crew name (large text)
- Sub line: the member count and the highlight from the weekly recap (if available), e.g. "4 members · 7h hangout · 3 clips"
- Primary button: **"Join crew"** — calls `join_by_invite_code` RPC, navigates to the crew on success
- Secondary text link: **"Not now"** — dismisses the modal

The modal stays open while the join runs. The button reads "Joining…" and does
not accept a click. `InviteJoined` closes the modal. `InviteJoinFailed` keeps it
open with the error above the button, and the button accepts a retry.

> **Do not close the modal before the join returns.** For a user with a device
> account who is in onboarding, the modal sits on top of step 3. No other
> surface there can show the error. A fresh install does not get the modal: it
> joins the crew in onboarding (§7).

**Error states.** mello-core maps the gRPC code of the RPC error to
`InviteError`. The client picks the text.

| `InviteError` | gRPC code | Resolve failure | Join failure |
|---|---|---|---|
| `InvalidCode` | 3, 5 | "This invite link is no longer valid." with a dismiss button | Same text |
| `CrewFull` | 8 | — | "This crew is full." |
| `NotAllowed` | 7 | — | "You cannot join this crew." |
| `Failed` | Any other, or no code | "Could not load this invite. Try again." | "Could not join the crew. Try again." |

Only `InvalidCode` blames the invite. A server or network failure is `Failed`.

A user who typed the code (§8.5) did not follow a link. For this user the `InvalidCode` resolve text reads "This invite code is not valid."

### 8.4 Invite code field in Discover

**File:** `client/ui/panels/discover_panel.slint`

The "Join a Private Crew" field also calls `join_by_invite_code`. It takes the same input as the invite-code card (§8.5): a link or a code. The client reads the input with `parse_invite_input` and sends the normalised code. An input that is no invite shows "This invite code is not valid." under the field, and no command goes to core. When the join
modal is not open, `InviteJoinFailed` shows under the field. `InvalidCode` reads
"This invite code is not valid." The other texts are the join texts in §8.3.

### 8.5 Invite-code card on onboarding step 1

**Files:** `client/ui/panels/onboarding.slint` (`InviteCodeCard`), `client/src/onboarding_invite.rs`

The web lounge cannot always hand an invite to the app. A user who installs the app then has no link to follow. Step 1 has a card for this user. See [01-CLIENT.md](../01-CLIENT.md) §6.4.

- The card shows for every user on step 1. It sits right of "Create your own crew".
- The user pastes a link or a code, and presses "Open invite" or Enter.
- The client reads the text with `parse_invite_input`. A text that is no invite shows "This invite code is not valid." in the card and marks the field. No command goes to core.
- A valid code sends `ResolveCrewInvite`. Without a session, core uses the `http_key`, as for a deep link. The button reads "Checking…" and ignores clicks until the answer arrives.
- `CrewInviteResolved` takes the path of a deep link: the client stores the invite and opens the welcome screen (§7).
- `CrewInviteResolveFailed` shows the message in the card and marks the field. `InvalidCode` reads "This invite code is not valid." Any other error reads "Could not load this invite. Try again."
- Editing the field clears the message.
- "Not now" on the welcome screen opens step 1 with the field empty.

The button is white: it opens the invite and commits nothing. The red button that commits is "Join {crew}" on the welcome screen.

**After a logout.** The machine has a device account, and the user has no session. The join modal cannot join without a session. An invite typed in the card therefore opens the welcome screen. Finalize sends `device_id` and `invite_code`. Core authenticates the device, which opens the existing account, and calls `join_by_invite_code`.

---

## 9. Web Lounge (Cloudflare Pages Function)

**Files:** `mello-site/functions/join/[code].ts`, `mello-site/lounge/*`

**URL:** `https://m3llo.app/join/{code}`

The page is server-side rendered so Open Graph tags are in the initial HTML.
Link previewers do not execute JavaScript. The lounge itself is a set of plain
ES modules. The site has no build step.

The page has one invite card. Its left side names the inviter and the crew,
and shows the people in the call and a seat for the visitor. Its right side is
the install panel (§9.2). Under the card are the cards of §9.4.

| Visitor | Page |
|---|---|
| A PC that the app has a build for | The install panel. Browser voice comes after the install click (§9.3) |
| A phone, or a PC that the app has no build for | Browser voice first, a button that sends the link to a PC, and no install button |

| File | Purpose |
|---|---|
| `lounge/main.js` | Entry point. Owns the flow, browser voice and the voice poll |
| `lounge/model.js` | The page as data: the crew, the inviter, the flow (`arrive`, `bridge`, `call`, `ended`) and the view of each state. Pure functions |
| `lounge/page.js` | Draws a view |
| `lounge/voice.js` | Device auth, guest RPCs, WebRTC to the SFU |
| `lounge/speaking.js` | Finds who speaks from the audio level of each stream |
| `lounge/links.js` | The installer list, the system of the browser, the deep link, the clipboard write |
| `lounge/steps.js` | The page steps (§9.6) |
| `lounge/data.js` | Reads the bootstrap payload, the stored name and what a reload keeps |
| `lounge/dom.js` | Element helpers and the analytics call |
| `lounge/fixtures.js` | Sample data for `?mock=1` |

### 9.1 Request flow

1. Extract `code` from the URL path.
2. Call `resolve_crew_invite` and `guest_crew_feed` in parallel, with the HTTP key.
   The feed call asks for the inviter's values (`inviter_values`, §4.6).
3. On `NOT_FOUND` from the invite: render an "invite not found" page.
4. Render the shell with OG tags and a JSON bootstrap payload
   (`id="lounge-boot"`). The payload holds only what the page draws: no member
   list, no recap and no banner address.

The page polls `/api/lounge/{code}/voice` every 5 seconds for the voice
channels and the live streams. The poll does not ask for the inviter's values.

`?mock=1` skips both RPCs and renders from fixtures. Use it to work on the page
with no backend running.

The page does not draw the crew banner (`CREW-QUESTS.md` section 3.1). The
link preview card does (§10).

Pages include `<meta name="robots" content="noindex, nofollow">`.

### 9.2 Design source and the install panel

The page follows `designs/design-system.html`. Its tokens are in
`mello-site/assets/graphite.css`, copies of the values in
`client/ui/theme.slint`. A test in `mello-site` fails when the two differ.

The heading of the invite card is "{inviter} invited you to {crew}". The
inviter comes from the `inviter` block of `guest_crew_feed` (§4.6) and from no
other field. Without the block the heading is "You're invited to {crew}". The
inviter shows as "In a call" when exactly one member in voice has that name.

The install panel has the one main button of the page. The page takes the
system from the browser. Links under the button select another system.

| System | Button | File |
|---|---|---|
| Windows | "Install m3llo" | `m3llo-win-x64-stable-Setup.exe` |
| macOS, Apple Silicon | "Install m3llo for Apple Silicon" | `m3llo-osx-arm64-stable-Setup.pkg` |
| Linux, x64 | "Download m3llo" | `m3llo-linux-x64-stable.AppImage` |

The top bar has an **"Open in m3llo"** link. It opens `mello://join/{code}`
for a visitor who has the app installed. The installed app then shows the welcome
screen ([01-CLIENT.md](../01-CLIENT.md) §6.2). The download URL has no `?invite=`
parameter: an installer cannot read it.

**On a download** (`main.js`, `download`), a click on the install button:

1. The lounge writes `https://m3llo.app/join/{code}` to the clipboard with
   `navigator.clipboard.writeText`. The write happens first, inside the click:
   a browser allows it only during a user gesture.
2. The browser downloads the installer. The page stays.
3. The install panel changes to the install steps: "Downloaded" with the file
   name, the step that runs the file, and "m3llo opens in {crew}". An
   **"Open in m3llo"** link is under the steps. On Linux the link works after
   the first start of the app, which registers the `mello://` scheme.
4. The join of browser voice shows in the invite card (§9.3).
5. When the write succeeds, the last step shows "Invite copied". When it
   fails, the step shows no line. The link stays.

The app reads the clipboard on its first launch (§7.1).

### 9.3 Joining voice

The page offers browser voice when all three are true:

- The guest policy of the crew is `open` (§14).
- The deployment has `NAKAMA_SERVER_KEY` (§11).
- A member is in a voice channel. With no member in a call, there is nobody
  to talk to, and the page offers no voice.

| Visitor | Where the join is |
|---|---|
| A PC, after the install click | In the invite card: "Talk to {inviter} while it installs", a name field and "Join voice" |
| A PC that cannot install | The link "Talk in the browser" in the install panel opens the same join, with no download |
| A phone, or a PC that the app has no build for | In the invite card from the start |

The join goes to the channel of the inviter. When the inviter is not in a
call, it goes to the channel with the most members.

> **The "Join voice" button is required, not decorative.** Browsers refuse to play
> audio, and Safari refuses `getUserMedia`, until the user interacts with the
> page. A guest joined automatically sits in the room and hears silence. Do not
> replace this button with an automatic join.

One click stores the name, unblocks audio playback, satisfies the gesture
requirement and joins the channel talking. After a leave, "Join voice again"
opens the join again while a member is in a call.

A blocked microphone does not fail the join. The guest still hears the crew. A
silent placeholder track holds the sender open, so granting the microphone later
is a `replaceTrack` and not a renegotiation.

The join reports progress and failure in place: the button says "Joining",
and a failed join shows its line next to the button. A call that ends by
itself returns to the join, and the page gives the seat back with
`guest_voice_leave` (§4.5).

The app does not take the seat over. After a download the call shows "Leave
voice here when m3llo is open", because two clients of one person in one call
echo.

### 9.4 What needs the app

The page plays no stream, replay or clip and has no chat. It has no install
dialog. Cards under the invite card show what the app has:

- The head2head card: the values of the inviter (§4.6), four at most, against
  sealed values of the visitor. Without values both sides are sealed.
- One more card: a live stream, else the crew's numbers for a crew of more
  than five, else the newest clip, else a list of what the app has. A phone
  does not get the list.

A stream card and a clip card have a link that opens `mello://join/{code}`
("Watch in m3llo", "Play in m3llo").

The page sends one analytics event, `Download` with the system, on the install
click. The page steps are in §9.6.

### 9.5 Open Graph tags

```html
<meta property="og:title"       content="Join {crew_name} on m3llo" />
<meta property="og:description" content="{highlight}" />
<meta property="og:image"       content="https://m3llo.app/og/{code}?v={banner_version}" />
<meta property="og:image:width" content="1200" />
<meta property="og:image:height" content="630" />
<meta property="og:url"         content="https://m3llo.app/join/{code}" />
<meta property="og:type"        content="website" />
<meta name="twitter:card"       content="summary_large_image" />
```

### 9.6 Page steps

**Files:** `mello-site/lounge/steps.js`,
`mello-site/functions/api/lounge/[code]/step.ts`

The lounge reports two steps to its own origin: `opened` when the page has
loaded, and `install` on a click on a download button.

1. The browser posts `{step, call, device, os}` to `/api/lounge/{code}/step`
   with `navigator.sendBeacon`. A download does not wait for the answer.
2. `opened` goes after the first refresh of the voice channels, so `call` is
   what the visitor saw.
3. A step goes once for each tab session.
4. The function accepts the two steps and keeps the known values. It calls
   `report_invite_step` (§4.9) with the HTTP key.
5. The function answers 204, also when Nakama does not answer.
6. After Nakama took a report, the edge remembers the code and the step for a
   day and makes no call for them.

The `?mock=1` view reports nothing. A link preview runs no script, so it
reports nothing.

The function reads no cookie and passes no address on. The page makes no id
for the visitor.

---

## 10. OG Image Generator (Cloudflare Pages Function)

**File:** `mello-site/functions/og/[code].ts`

**URL:** `https://m3llo.app/og/{code}`

Generates a 1200×630 PNG Open Graph card on demand using `@resvg/resvg-wasm`.

### 10.1 Pipeline

1. Call `resolve_crew_invite` on Nakama with HTTP key.
2. Fetch the crew avatar PNG from `avatar.m3llo.app/{seed}.png`, and the crew
   banner when `banner_url` is set. PNG and JPEG only; any other type, a failed
   fetch or a large file draws the card without it. The banner sits inside the
   card, under the card colour from the left, so the name and the stats read.
   `?v=` carries the banner version, so a new banner is a new card.
3. Build an SVG card with crew avatar, name, highlight text, and m3llo branding.
4. Rasterize to PNG using `resvg-wasm` with embedded font buffers.
5. Return with `Content-Type: image/png`. Cached via `caches.default`.

### 10.2 Font embedding

Fonts are subsetted to Latin characters and stored as `.ttf.bin` files (the `.bin` extension is required for Cloudflare Pages Functions bundler to treat them as binary imports):

- `functions/_shared/fonts/Oxanium-Latin.ttf.bin`
- `functions/_shared/fonts/Barlow-Latin.ttf.bin`
- `functions/_shared/fonts/Audiowide-Latin.ttf.bin`

These are imported as `ArrayBuffer` and passed to the `Resvg` constructor via `fontBuffers`.

### 10.3 SVG card layout

```
┌──────────────────────────────────────────────────────────────────┐  1200×630
│                                                                  │
│   [avatar 120×120]   {crew_name}                    m3llo        │
│   rounded square     Oxanium 48px white             Audiowide    │
│                                                     22px #EB4D5F │
│                      {highlight}                                 │
│                      Barlow 28px #888                            │
│                                                                  │
│   Background #0D0D0F                                             │
└──────────────────────────────────────────────────────────────────┘
```

Avatar is embedded as a base64 data URI in SVG `<image>` with `rx="16"` for rounded corners.

---

## 11. Shared Nakama Client (Cloudflare)

**File:** `mello-site/functions/_shared/nakama.ts`

Shared utility used by both Pages Functions. It calls Nakama RPCs with the HTTP
key passed as a query parameter (`&http_key=...`). With `MELLO_SERVER_RPC_SECRET`
set, each call also carries the header `X-Mello-Server-Secret`: `guest_crew_feed`
and `report_invite_step` are server-to-server RPCs (spec 04 section 4), and
Nakama refuses them without the secret, except on a local stack.

| Function | Used by |
|---|---|
| `resolveCrewInvite(env, code)` | The lounge shell and the OG image |
| `guestCrewFeed(env, code)` | The lounge feed |
| `reportInviteStep(env, code, step)` | The page steps (§9.6) |

The `Env` interface:

| Variable | Type | Purpose |
|---|---|---|
| `NAKAMA_BASE_URL` | Required | Nakama address, used server-side |
| `NAKAMA_HTTP_KEY` | Required, secret | Admin-level. **Never send to a browser** |
| `MELLO_SERVER_RPC_SECRET` | Required, secret | The server secret of the Nakama install. Only a local stack runs without one. **Never send to a browser** |
| `NAKAMA_SERVER_KEY` | Optional | Public client key. The browser needs it for device auth |
| `NAKAMA_PUBLIC_URL` | Optional | Browser-reachable Nakama address, when it differs from `NAKAMA_BASE_URL` |

Without `NAKAMA_SERVER_KEY` the lounge renders read-only and hides voice. Set
both optional variables in the Cloudflare Pages environment for production.

The bootstrap payload sent to the browser carries `NAKAMA_SERVER_KEY` and never
`NAKAMA_HTTP_KEY` or `MELLO_SERVER_RPC_SECRET`.

---

## 12. Dev Seed

**File:** `backend/nakama/data/modules/dev_seed.go`

The dev seed script writes one invite code for each of the 6 sample crews into
the `invite_codes` collection.

| Crew | Code |
|---|---|
| Devs | `DEVS-0001` |
| Gamers | `GAME-0001` |
| Music | `MUSC-0001` |
| Design | `DSGN-0001` |
| Ops | `OPS0-0001` |
| Retro | `RETR-0001` |

Use `http://localhost:8788/join/DEVS-0001` to open the lounge against the local
stack.

---

## 13. Invite Policy

Crew admins can control who is allowed to generate invite codes via the `invite_policy` field in group metadata:

| Policy | Who can create invites |
|--------|----------------------|
| `everyone` (default) | Any crew member |
| `admins` | Only owner (state 0) and admins (state 1) |

The policy is set via the `update_crew` RPC and enforced in `CreateInviteCodeRPC`. The setting is exposed in the crew settings Overview tab as a two-state selector ("Everyone" / "Admins").

---

## 14. Guest Policy

Crew admins control whether the invite page offers browser voice, via the
`guest_policy` field in group metadata.

| Policy | Effect |
|--------|--------|
| `open` (default) | Anyone with the code can join voice from a browser. The page offers the join while a member is in a call (§9.3) |
| `off` | `guest_voice_join` refuses. The page still renders and offers the download, with no join and no "Talk in the browser" link |

The policy is set via `update_crew` and read by `guestPolicyFor`. A crew that
never sets it is open. `parseGuestPolicy` treats absent, malformed and unknown
values as `open`, so a crew must opt out on purpose.

Setting `guest_policy` does not clear `invite_policy`. `update_crew` loads the
existing metadata once and writes both.

**Not yet exposed in the client.** The field has no control in the crew settings
Overview tab.

---

## 15. Out of Scope (this version)

- Per-invite usage analytics
- Expiring or single-use invites
- Playing clips, replays or live streams in the browser
- Sending chat from the browser
- Switching crews in the lounge
- Invite link in crew discovery or public directory
- A `guest_policy` control in crew settings

- Deferred deep link through the installer or a server. The installer does
  not carry the code. The server keeps no state for an install: no machine ID
  and no IP address. The invite goes through the clipboard (§7.1), and the
  lounge's "Open in m3llo" button (§9.2) is the second way in.

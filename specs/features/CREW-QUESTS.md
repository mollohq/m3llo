# CREW-QUESTS

> **Component:** Crew quests (server `crew_quests.go`, `crew_gifts.go`,
> `og_badge.go`, `entitlements.go`; client `handlers/quests.rs`,
> `callbacks/quests.rs`, `feed_quests.slint`, `og_badge.slint`,
> `cursor_picker.slint`, `cursor.rs`)
> **Status:** built
> **Related:** `CREW-FEED-ZONES.md` (the Stage, Crew history), `SEALED-REVEAL.md`
> (the sealed gift), `TEXT-CHAT.md` (crew emoji), `CREW-INVITES.md` (the custom
> link, the banner on the join page and the link card), `16-CREW-EVENT-LEDGER.md`
> (the stores)

A new crew gets a quest card on the Stage for its first 14 days. The card has
five steps and five gifts. Each step unlocks a gift. The owner opens a gift
with the sealed reveal.

## 1. Steps and gifts

| # | Step | Done when | Row action | Gift |
|---|---|---|---|---|
| 1 | Crew made | `create_crew` | none | Crew banner |
| 2 | A friend joins | The first member who is not the owner joins | Invite (opens the invite modal) | Custom invite link |
| 3 | First call | A second person joins a voice room of the crew. A browser guest counts | Start voice (joins the default channel) | Five crew emoji |
| 4 | First clip | The first clip posted to the crew, voice or game | The clip key | Custom cursors |
| 5 | First session | The first `game_session` event of the crew, or the first voice hangout of 20 minutes or more with 2 or more members | Settings, when game activity is off | OG badge |

- Crew made is done at the start, so the card opens at 1 / 5.
- Step 3 has no length. A re-join of the channel a user is in does not count.
- Step 5 by a hangout is for a crew where every member has only the phone.
  The server checks it when the last member leaves a voice session. The
  minutes count from the join of the second member to that leave. A guest
  is not a member. The step keeps its name, and its game fields stay empty.
- A step done after the 14 days still unlocks its gift. Only the card ends.
- A crew made before quests has no record and no card. Its banner, invite
  link and crew emoji are open in Crew settings, and it opens the cursors for
  its members. It gives no OG badge.

## 2. The quest record

`crew_quests/{crew_id}`, system-owned, written by the server only.

| Field | Content |
|---|---|
| `owner_id` | The crew's creator, who opens the gifts |
| `made_ms`, `ends_ms` | The crew's creation, and 14 days later |
| `steps.friend` | `done_ms`, `user_id`, `name`, `invited_by`, `invited_by_name` |
| `steps.call` | `done_ms`, `user_ids`, `names`, `guests` (a count), `channel_id`, `channel_name` |
| `steps.clip` | `done_ms`, `clip_id`, `clip_type`, `clipper_id`, `clipper_name`, `game` |
| `steps.session` | `done_ms`, `game_id`, `game_name`, `game_igdb_id`, `minutes`, `user_ids`, `names`. A hangout has no game fields, and `user_ids` are the members of the call |
| `plus_granted` | The members who got the m3llo+ grant of step 5. Empty while the history gate is off (section 3.6) |
| `invite_copied_ms` | The first copy of an invite link. Not a step |
| `invite_opened_ms` | The first open of the invite page in a browser. Not a step |
| `invite_opened_call` | True when a member was in voice at that open |
| `invite_opened_device` | `desktop` or `phone` at that open |
| `invite_install_ms` | The first click on the install button of the invite page. Not a step |
| `invite_install_os` | The installer of that click: `windows`, `macos` or `linux` |
| `guest_voice_ms` | The first time a browser guest and a member sat in one voice room. Not a step |

- A step that is not done is absent. A done step never changes.
- The writers sit where the events happen: `recordMemberJoined`, `joinVoiceRoom`,
  the clip store, the `game_session` writer, and the last leave of a voice
  session (`questsMarkHangout`).
- A write uses the storage version and retries on a conflict.
- After a write the server sends `feed_changed` (reason `quest`) to the
  members who have the crew open, so the card updates at once.
- The invite page fields and `guest_voice_ms` send no `feed_changed`. The card
  does not show them. `report_invite_step` writes the page fields
  (CREW-INVITES.md section 4.9). `joinVoiceRoom` writes `guest_voice_ms`.

## 3. The gifts on the server

`giftOpen(crew, gift)` decides if a gift works:

| Gift | Open when |
|---|---|
| banner | Always |
| link, emoji | The crew has no quest record, or its step 2 (link) or step 3 (emoji) is done |
| cursors | The crew has no quest record, or its step 4 is done |
| week, plus | The founding week and m3llo+, kept with the inactive Crew history gate. No RPC reads them |

The OG badge (section 3.5) is the user's, not the crew's, so `giftOpen` does
not decide it.

Opening is the owner's moment on the device. The server checks only that the
step is done, so a gift works on a device where it was never opened.

### 3.1 Crew banner

| Item | Value |
|---|---|
| Kinds | `game`: the wide hero art of a game, from the art Worker (`GAME-ART.md`). `upload`: a JPEG the client made |
| Upload | The client crops to 1200 by 630 and sends a JPEG of at most 400 KB. Key `crew-banners/{crew_id}/{id}.jpg` on the media bucket |
| Stored | `crew_profile/{crew_id}`: `banner {kind, game_id, key, url, version}`. The version changes on every save |
| RPCs | `crew_banner_upload_url`, `set_crew_banner {crew_id, kind, game_id \| key}`, `clear_crew_banner`. Owner only |
| Shows | The client crew header (88 px with a banner), the join page head and the link card (`CREW-INVITES.md`) |

A new upload or a clear deletes the replaced object from the bucket.

### 3.2 Custom invite link

| Item | Value |
|---|---|
| Name | 3 to 24 lower-case letters, digits or dashes. It starts and ends with a letter or a digit |
| Not allowed | A short list (m3llo, admin, support, join and the like), and a name in the shape of a generated code |
| Stored | A key in `invite_codes` with `{crew_id, custom: true}`, and `crew_profile.invite_name` |
| RPCs | `check_invite_name {crew_id, name}` answers `free`, `taken` or `not_allowed`. `set_invite_name {crew_id, name}`. Owner only |
| Change | The old name stays with the crew for 30 days, then any crew can take it |

The random code keeps working. The invite modal shares the custom link first.

### 3.3 Crew emoji

| Item | Value |
|---|---|
| Slots | 5 for every crew |
| Who | Any member adds. The adder and the owner remove. A user who left the crew removes nothing |
| Image | The client sends a square PNG of 128 px, at most 256 KB. Key `crew-emoji/{crew_id}/{id}.png` |
| Name | 2 to 24 lower-case letters, digits or underscores, unique in the crew. Written `:name:` |
| Stored | `crew_emoji/{crew_id}`: `emoji [{id, name, url, key, added_by, added_by_name, added_ms}]` |
| RPCs | `crew_emoji_upload_url`, `crew_emoji_add`, `crew_emoji_remove` |

How chat uses them is in `TEXT-CHAT.md`.

### 3.4 Cursors

| Item | Value |
|---|---|
| The cursors | Ten cursors of Kenney's Cursor Pack 1.1 (CC0, Outline style), in `CursorCatalog` |
| Who | A user has them while any crew they are in opens them (`giftOpen`, cursors). System, the cursor of the OS, is always there |
| Stored | Nothing on the server. The choice is in the settings of the device (`cursor`) |
| Crew state | `cursors`: the crew opens them. The sidebar state carries it too, so the client sees every crew of the user |

The first clip of a crew clears its cached crew state and sends `crew_gifts`
(gift `cursors`) to the members who have the crew open.

### 3.5 The OG badge

The badge belongs to the user, in every crew.

| Item | Value |
|---|---|
| Record | `og_badges/og` of the user: `crew_id`, `at_ms` (the crew whose step 5 gave it, and when), `hidden`. System-written, the user reads it |
| Who | Every member of a crew (state 0 to 2) at the moment its step 5 is done. A member who joins later gets none from that crew |
| Once | The write only creates: a user who has the badge keeps the first one, also after leaving that crew |
| Owed | The write that marks step 5 lists those members in `og_owed` of the quest record. A grant reads the badges, writes only the missing ones, and takes each user who has a badge off the list. A failed write stays on it, and a crew state load runs the grant again while the list is not empty. When the member list fails, step 5 waits for the next session |
| End | `ogBadgeGrantOpen` decides, at the time of step 5, if the step still gives it. It is open: the end rule is not set. A member owed the badge keeps the debt after the end |
| Hide | `set_og_badge_hidden {hidden}`. The user keeps the badge. A user with no badge is refused (code 9) |
| Crew state | A member has `og` while their badge is shown. `my_og_badge` is the caller's own badge: `shown`, `hidden` or empty. Both read the records of the members in one storage read |

After step 5, and after a hide or a show, the open crews get `crew_gifts`
(gift `og`), so the members load again.

**The backfill.** Every account that is in a crew at the deploy gets the OG
badge, once, with no quest record or step 5 needed. A lounge guest never joins
a crew, so no guest gets it, and a user in no crew gets none. A join request,
the system user, a disabled account and an account made after the cutoff get
none. `og_backfill.go` runs in the background at each module start. Before the
first user it writes the cutoff to `og_backfill/crew_members`, and a later run
keeps that cutoff. The badge is dated at the cutoff and carries the first crew
the run found the user in. The run goes through every crew and every member
page, writes only missing badges, sends no push, and drops the cached crew
state of a crew it changed. It marks the record done only when every crew went
through. After the deploy a badge comes from step 5 of a crew (`og_owed`).

### 3.6 The m3llo+ grant of step 5 (off)

The server has a m3llo+ grant for step 5 that is off with the Crew history
gate (`crewHistoryGate`, `CREW-FEED-ZONES.md` section 7.1). With the gate off,
no `user_plus` record is written and `plus_granted` stays empty. With the gate
on, every member at that moment gets a `user_plus/{user_id}` record of 30 days
(`entitlements.go`), once per user. The OG badge does not use it.

### 3.7 Reports

A member reports an uploaded banner or a crew emoji with `report_content`
(kind `crew`, `media` banner or emoji). The join page reports with
`report_crew_media {crew_id, kind, name?}` through the server key, with no
user. Both write `media_reports/{id}`. See `MODERATION.md`.

## 4. Payload

`crew_feed` adds `quests` to the zones while `ends_ms` has not passed. It is
absent for a crew with no record and after `ends_ms`.

| Field | Content |
|---|---|
| `owner_id`, `made_ms`, `ends_ms` | From the record |
| `steps` | From the record |
| `gifts` | What each gift holds now: `banner_url`, `banner_game_id`, `invite_name`, `emoji_count`, `first_emoji_url`. The server also sends `founding_weeks` and `plus_granted`; the client does not read them |

The server still picks its `stage` while `quests` is present, and keeps the
Stage entry in Clips, so the Stage is ready the moment the card goes.

## 5. The quest card

The card stands on the Stage after a live stream and ahead of the server's
Stage (`CREW-FEED-ZONES.md` section 2).

- A gift track of five tiles on top, the last one big, then the five step
  rows.
- A gift that is not open shows `DROP 1` to `DROP 5`. An open gift shows its
  name: BANNER, INVITE LINK, CREW EMOJI, CUSTOM CURSORS, OG BADGE.
- A gift is `locked` (its step is not done), `ready` (done, not opened) or
  `open`.
- Only the owner opens a gift. A member sees a gift open once it holds
  content (a banner, a name, an emoji), and ready before that. The cursors
  and the badge are open for a member once their step is done.
- An open tile draws the gift: the banner, the link icon, the first emoji,
  a cursor, the viewer's avatar with the badge. An open banner or emoji gift
  with nothing in it draws a banner outline or the emoji icon.
- A done row shows what happened: the crew name, who joined, who was in the
  call and the channel, who clipped and the game, the session length.
- An open row has its action: Invite, Start voice, the clip key, or Settings.

The card goes when every step is done and, for the owner, the five gifts are
opened. It goes for everyone when the server stops sending `quests`.

## 6. The sealed gift

A ready gift opens with the sealed reveal in the centre of the feed
(`SEALED-REVEAL.md`, kind `quest`).

| Gift | Label | The moment | The gift | Actions |
|---|---|---|---|---|
| Banner | `QUEST · CREW MADE` | The crew name, the date | A banner preview | Game art, Upload |
| Link | `QUEST · A FRIEND JOINS` | Who joined, who invited them | The suggested link | Set the link |
| Emoji | `QUEST · FIRST CALL` | Who was in the call, the guests, the channel | Five empty slots | Add emoji |
| Custom cursors | `QUEST · FIRST CLIP` | Who clipped, the game | Five of the cursors | Pick a cursor (Settings, PROFILE) |
| OG badge | `QUEST · FIRST SESSION` | The length and the game, who played. A hangout has no game | The viewer's avatar with the badge | none |

- The opened state is per device and per gift: the key
  `quest:{step}:{crew_id}` in the sealed store (`SEALED-REVEAL.md` section 4).
- An action on the face closes the view and opens its screen: the banner
  picker, the invite name screen, the add emoji screen.

## 7. Client screens

- **Banner picker.** Tab "Game art": the crew's games first, then a search of
  the game catalogue. Tab "Your image": a file, cropped to the link card's
  shape. Save sets it.
- **Invite name screen.** The field starts with a name from the crew name. The
  state (free, taken, not allowed) shows as you type. Save sets it.
- **Add emoji screen.** Choose image, a name, Save. The list of the crew's
  emoji, each with Remove for the adder and the owner.
- **Crew header.** 88 px with the banner, a band of it at `center 30%` under a
  black wash, the crew name over it.
- **The OG badge.** A gold crown with "OG" in it, on the top-right corner
  of the avatar, turned 18 degrees clockwise (`og_badge.slint`). The crown
  is the Tabler Icons "crown" icon, filled (MIT, in the third-party
  notices). It goes past the top and the right side of the avatar, so it
  takes no space. It scales with the avatar.
  It shows on every avatar of a user who shows the badge, at every size:
  the voice list, recaps and small rows too. `UserAvatar` takes the user id
  (`user-id`) and asks `OgBadge.shows`. The client fills that set from crew
  state: the members with `og`, and the viewer with `my_og_badge` "shown".
  An avatar with no user id (Discover, an invite page, onboarding, the
  testers in About) has no crown. A sealed belt passes no id. The test
  `og_avatar_lint.rs` fails on a `UserAvatar` that passes no `user-id`
  and is not on its list.
- **Settings, PROFILE.** `Show my OG badge`, for a user who has the badge.
  Then the Custom cursors row: System and the ten cursors. Until a crew of the user
  opens them, a cursor is dim, takes no press, and the row says so.

## 8. Test hooks

`dev_fault` (`MELLO_ENABLE_DEV_FAULT=1`) has four quest actions:

| Action | Effect |
|---|---|
| `quests_reset` | A new record for `crew_id`, made now, `user_id` the owner, no step done |
| `quests_clear` | Deletes the record: the crew is like one made before quests |
| `quests_expire` | Moves `ends_ms` into the past: the card is gone |
| `backdate_voice_session` | Moves the open voice session of `channel_id` back by `count` minutes, so the next last leave ends a long hangout |

An `e2e` build reads the image pickers' file from `MELLO_E2E_PICK_FILE`
instead of a dialog.


## 9. Tests

- Go: `crew_quests_test.go` (the record, each writer, the window, the call
  rules), `crew_quests_hangout_test.go` (step 5 by a hangout: 19 and 20
  minutes, one member, a guest, time alone, written once, the OG badge), `crew_gifts_test.go` (each gift, `giftOpen`, the invite name rules,
  the m3llo+ grant of step 5 with the gate on, reports),
  `crew_history_gate_test.go` (step 5 grants no m3llo+ with the gate off),
  `crew_founders_test.go` (the OG badge, its hide, the cursors in crew
  state), `admin_media_reports_test.go`,
  `guest_sessions_test.go` (`report_invite_step`: the first report wins, a
  client session is refused, no `feed_changed`).
- Harness: `client/src/flow_tests/quests.rs`, `client/src/cursor.rs`.
- Previews: `PreviewFeedQuests1-7`, `PreviewRevealQuest1-5`,
  `og_badge_preview.slint`, the cursor picker `Preview` and `PreviewLocked`.
- Journey: `qa/journeys/feed-quests.ts` (flow FEED-13).

## 10. Out of scope

- iOS shows no quest card. The iOS feed skips the Stage kind. iOS has no
  badge and no cursors.
- A crew emoji inside a sentence shows as `:name:` text.
- A push or a desktop notification when a step is done.

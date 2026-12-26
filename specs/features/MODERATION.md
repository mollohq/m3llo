# MODERATION

> **Component:** Reports, blocks, crew bans and the word list for open crews
> (backend `moderation_reports.go`, `moderation_blocks.go`, `public_crew_words.go`,
> `admin_moderation.go`, `admin_media_reports.go`, `crews.go`; mello-core
> `blocked.rs`, `client/moderation.rs`)
> **Status:** backend and mello-core built on branch `feat/moderation`. No
> UI yet: the iOS app, the desktop client and the admin Reports page call
> these RPCs and commands in later changes.
> **Related:** `04-BACKEND.md` (the RPC table), `02-MELLO-CORE.md` (commands
> and events), `TEXT-CHAT.md` (chat), `CLIPS.md` (clips and shares),
> `CREW-QUESTS.md` section 3.7 (the older media reports),
> `LOOKING-TO-PLAY.md` (the asks), `LOCALIZATION.md` (the error tokens)

## 1. What it is

A member can report a person, a chat message, a clip or the crew. A member
can block another user. An owner or an admin can kick a member and keep
the member out. An open crew cannot have a listed word in its name or its
description. The operator
sees the reports and acts on them.

The App Store asks for these four things for an app with user content: a
filter, a report, a block and a contact.

Chat is not filtered. The word list is for open crews only.

## 2. Reports

### 2.1 `report_content`

A user session. The reporter must be a member of the crew (`NOT_A_MEMBER`).

| Field | Value |
|---|---|
| `crew_id` | The crew where the reporter saw the content |
| `kind` | `user`, `message`, `clip` or `crew` |
| `reason` | `spam`, `harassment`, `sexual`, `violence`, `hate` or `other` |
| `target_user_id` | Kind `user`: the person. Not the reporter |
| `message_id` | Kind `message`: the id of a message of the crew chat |
| `clip_id` | Kind `clip`: the id of a clip of the crew |
| `media` | Kind `crew`, optional: `banner` or `emoji`. Empty reports the crew name and avatar |
| `emoji` | With `media: "emoji"`: the emoji name |
| `note` | Optional, at most 500 characters |

The answer is `{"success": true, "report_id": "..."}`.

| Error token | When |
|---|---|
| `BAD_REQUEST` (3) | A field is missing or wrong, or a report of yourself |
| `NOT_A_MEMBER` (7) | The reporter is not a member of the crew |
| `REPORT_TARGET_NOT_FOUND` (5) | The person, the message, the clip or the image does not exist in the crew |
| `REPORT_RATE_LIMITED` (8) | The reporter made 20 reports in the last hour |

Rules:

- One open report per reporter and target. A second report of the same
  target answers success with the id of the open report and stores nothing.
- 20 reports per reporter per hour.
- A report of the banner or of an emoji is stored with kind `banner` or
  `emoji`, as the older reports. The operator takes it down with
  `admin_media_takedown`.

### 2.2 The evidence

The server copies the evidence when the report is made. A later edit or
delete does not change the report.

| Kind (stored) | What the report keeps |
|---|---|
| `user` | The display name (`excerpt`), the avatar path (`url`), and a copy of the avatar object in `media_report_evidence/{report_id}` |
| `message` | The sender (`target_user_id`), the body (`excerpt`), the image URLs (`images`), the GIF URL (`url`) |
| `crew_clip` | The clipper (`target_user_id`), the clip type and game (`excerpt`), the video URL (`url`), the poster URL (`images`) |
| `crew` | The crew name (`excerpt`), the avatar path (`url`), and a copy of the crew avatar object in `media_report_evidence/{report_id}` |
| `banner`, `emoji` | The image URL (`url`) and the emoji name (`name`) |

The message images and the clip media are not copied: the report keeps
their URLs. A sender who deletes the images of a message removes them.

### 2.3 `report_crew_media`

Server to server only (the join page of the site, with the server key).
`{crew_id, kind: "banner" | "emoji", name?}`. One open anonymous report per
image. A member in the app reports through `report_content`.

### 2.4 What the server stores, and for how long

| Record | Holds | Kept |
|---|---|---|
| `media_reports/{id}` (system owned, no client access) | crew id, kind, reason, reporter id, target user id, message or clip id, excerpt, image URLs, note, time, and the close: status, reason, actor, time, action | Until the operator closes it, then 90 days. A daily job deletes it |
| `media_report_evidence/{id}` (system owned, no client access) | The copy of the avatar object of a person or a crew | As the report |

A block is not stored by m3llo apart from the block edge of Nakama (section
3). It also writes a report row of kind `block` with the two user ids and
the name of the blocked user, so the operator learns of it. That row
follows the same rules.

## 3. Blocks

### 3.1 The RPCs

| RPC | Request | Answer |
|---|---|---|
| `block_user` | `{user_id}` | `{"success": true}`. `BAD_REQUEST` for yourself or no id, `USER_NOT_FOUND` (5) for an unknown user |
| `unblock_user` | `{user_id}` | `{"success": true}` |
| `blocked_list` | `{}` | `{"users": [{"user_id", "display_name", "avatar_url"}]}`: the users the caller blocked, at most 1000 |

A block is the friend edge of Nakama with state 3, from the user who blocks
to the blocked user (`nk.FriendsBlock`). The client cannot call the friend
API of Nakama (`04-BACKEND.md` section 7). The blocked user is not told.
`unblock_user` removes the block of the caller only. A block the other user
made stays.

### 3.2 What a block does

A block works in both directions on the server: a block by either user
counts.

| Where | What |
|---|---|
| Pushes | No message, mention, Looking to play, join or `crew_invite` push between the two. A Looking to play push does not name a member with a block with the asker. A failed read of the blocks sends no push |
| `search_users` | Each user is left out of the results of the other |
| Crew membership | Not changed. An owner or an admin can still kick. Leaving the crew is the strong option |

mello-core hides what a user the member blocked wrote (one direction: the
blocker's view):

| Where | What |
|---|---|
| Chat | Messages of a blocked sender are dropped, live and in every history page. Nothing shows in their place. Edits are dropped too |
| Reactions | A blocked user is left out of the reactions. An emoji with no one left is dropped |
| Message previews | Previews of a blocked sender are dropped (notification 115) |
| Looking to play | Asks of a blocked asker are dropped |
| Feed | Cards a blocked user owns are dropped: clips, sessions, the Stage entry, the items of Crew history and the joined line. Recaps and cards of many members stay |
| Voice | The peer volume of a blocked user is 0 at the load, at the block and at each voice join. `SetPeerVolume` cannot raise it. An unblock sets 1.0, then the UI sets its own value |

The blocked list loads at sign-in, before the crews. Logout and account
delete clear it.

## 4. Kick and ban

`kick_crew_member {crew_id, user_id, ban?: bool}`. With `ban` the server
bans the user from the crew (`nk.GroupUsersBan`, state 4 on the crew edge).
The same roles apply as for a kick. The ban ends voice, a stream and the
pushes of the crew, and writes `member_left`, as a kick does.

Nakama keeps a ban as one row from the crew to the user. The crews list of
the user does not show it, so the server reads the banned rows of the crew
(`crewBanned`). A banned user cannot join again:

- `join_by_invite_code` refuses.
- The join of an open crew refuses (the before hook of `JoinGroup`). Without
  the hook Nakama answers success and adds nothing.

The member lists leave join requests and bans out: crew state, the invite
preview, the guest page, the library card and co-play.

An owner or an admin lifts a ban:

| RPC | Request | Answer |
|---|---|---|
| `crew_bans` | `{crew_id}` | `{"users": [{"user_id", "display_name", "avatar_url"}]}`: the banned users, at most 500 |
| `unban_crew_member` | `{crew_id, user_id}` | `{"success": true}`. The user can join again by a code or by the join of an open crew |

A member gets `ADMIN_ONLY` (7), a user who is not in the crew
`NOT_A_MEMBER` (7). An unban of a user with no ban gets `NOT_BANNED` (5).
The unban deletes the ban row with a kick of Nakama: the member count and
the ledger do not change.

## 5. The word list for open crews

An open crew shows in the crew list to every user. Its name and its
description must not have a listed word. The server refuses the change with
`PUBLIC_CREW_WORD` (3). The app can then ask the member to change the text
or to make the crew invite only. The core gives the token in `code` of
`CrewCreateFailed`, `CrewUpdateFailed` and, for the crew create of
onboarding, `OnboardingFailed` (`02-MELLO-CORE.md` section 3).

| Call | Checked |
|---|---|
| `create_crew` of an open crew | The name and the description |
| `update_crew` of an open crew | A new name or a new description. A field that does not change is not checked |
| `update_crew` that makes an invite-only crew open | The name and the description, new or stored |
| Built-in `CreateGroup` of an open group (before hook) | The name and the description |

Not checked: an invite-only crew, voice channel names, display names, names
from a sign-in, chat, the invite name and emoji names. The built-in
`UpdateGroup` is refused for every client (`04-BACKEND.md` section 7).

The list is `backend/nakama/data/modules/public_crew_words.txt`: slurs and
hate words, 51 entries. The match folds the text and the entries to lower
case:

| Entry | Matches |
|---|---|
| With a `*` in front in the file (13 entries) | Anywhere in the text, also inside a longer word |
| Every other entry | Whole words only. "raccoon", "spice", "Pakistan", "among" and "Gato Negro" pass |
| Two words | The two words next to each other, in order, with any space or sign between them |

The text is cut into words at every character that is not a letter, a digit
or a mark.

## 6. The operator

All server to server only (`requireServerCaller`).

| RPC | Request | Answer |
|---|---|---|
| `admin_media_reports_list` | `{status?: "open"}` | `{reports}` with every kind. `live` is false for a message or a clip that is gone. For `user`, `crew` and `block` it is true. `target_banned` is true while the account of `target_user_id` has a ban, and is left out otherwise. A `block` report has no crew and no `crew_name` |
| `admin_report_action` | `{report_id, action, reason, actor}` | `{removed, closed}` |
| `admin_report_evidence` | `{report_id}` | The evidence object: `{"avatar": {format, data}}`. NOT_FOUND (5) when the report has none |
| `admin_unban_user` | `{user_id, reason, actor}` | `{"success": true}` |
| `admin_ban_user`, `admin_delete_user`, `admin_crew_members`, `admin_kick_crew_member`, `admin_delete_crew` | specs/04-BACKEND.md section 4.9 | The actions with no report |
| `admin_media_takedown`, `admin_media_report_dismiss` | As before | Takedown is for `banner`, `emoji` and `clip` (a share). Dismiss closes a report of any kind |
| `admin_dashboard_stats` | As before | Adds `reports_open`: the reports with no status |

The actions of `admin_report_action`:

| Action | Report kinds | What it does |
|---|---|---|
| `remove_message` | `message` | Removes the message (`nk.ChannelMessageRemove`, the members in the chat see it go), deletes its chat images and its reactions |
| `delete_clip` | `crew_clip` | Ends a live share of the clip for good, deletes the clip row and the entry of the clips document, deletes the video and the poster. A recap that counted the clip keeps its count |
| `clear_avatar` | `user`, `crew` | Deletes the avatar object of the person or of the crew. The apps draw the default |
| `rename_crew` | `crew` | Gives the crew its id as name. The owner can pick a new name |
| `ban_user` | `user`, `message`, `crew_clip`, `block` | Bans the account of the target user as `admin_ban_user` does, with the ban record (specs/04-BACKEND.md section 4.9): no sign-in |

Each action closes the report and every open report of the same target with
the status `taken_down` and the action. An action on a report of another
kind is `INVALID_ARGUMENT` (3).

## 7. mello-core

Commands:

| Command | RPC |
|---|---|
| `ReportContent {crew_id, kind, reason, target_user_id?, message_id?, clip_id?, media?, emoji?, note?}` | `report_content` |
| `BlockUser {user_id}` | `block_user` |
| `UnblockUser {user_id}` | `unblock_user` |
| `LoadBlocked` | `blocked_list` |
| `KickCrewMember {crew_id, user_id, ban}` | `kick_crew_member`. `ban` is optional in the payload and false by default |
| `LoadCrewBans {crew_id}` | `crew_bans` |
| `UnbanCrewMember {crew_id, user_id}` | `unban_crew_member` |

Events:

| Event | When |
|---|---|
| `ContentReported {crew_id, kind}` | A report was stored, or the open report was found |
| `ReportFailed {code}` | A report failed. `code` is the server token, or empty |
| `BlockedLoaded {users}` | The blocked list loaded |
| `BlockChanged {user_id, blocked}` | A block or an unblock went through |
| `BlockFailed {user_id, code}` | A block or an unblock failed |
| `CrewBansLoaded {crew_id, users}` | The banned users of a crew loaded |
| `CrewMemberUnbanned {crew_id, user_id}` | An unban went through |
| `CrewBanFailed {crew_id, user_id, code}` | A ban list load (empty `user_id`) or an unban failed |

## 8. Not in this change

- No UI on any platform.
- No mask of chat words.
- Sidebar previews that come inside crew state or the sidebar batch are not
  filtered by the block.

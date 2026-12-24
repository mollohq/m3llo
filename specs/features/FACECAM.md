# FACECAM

> **Component:** Streaming (client `panels/facecam.slint`,
> `panels/stream_source_menu.slint`, `panels/control_bar.slint`,
> `panels/settings_modal.slint`, `client/src/facecam.rs`; mello-core
> `client/facecam.rs`; libmello `video/camera_*`, `video/face_*`)
> **Status:** built (Windows and macOS)
> **Related:** [12-STREAMING.md](../12-STREAMING.md) section 3.8 (the pipeline,
> the numbers, the C API), [03-LIBMELLO.md](../03-LIBMELLO.md) (the camera
> threads), [STREAM-SNAPSHOTS-CLIENT.md](./STREAM-SNAPSHOTS-CLIENT.md) (the
> stills of a stream), [CLIPS.md](./CLIPS.md) section 15 (game clips)

Facecam puts a member's camera into the stream that the member hosts. The
camera is drawn into the stream picture on the member's computer, before the
encode.

The viewers get one video, as without Facecam. The viewer, the media path and
the app version that a viewer needs do not change. No viewer can hide the
camera.

This spec says what the member can do and what the rules are. The pipeline is
in 12-STREAMING.md section 3.8.

## 1. The rules

| Rule | As built |
|---|---|
| Off until turned on | Facecam is off at each app start. The switch is never saved |
| Two controls turn it on | The switch of the Facecam row (section 2) and TURN ON in the camera panel (section 3). Nothing else |
| No button on the bar | The control bar has no camera button. It shows the state only (section 5) |
| The camera is open only for a use | The device is open only while its picture goes somewhere: a preview, the stream or the camera test (section 8) |
| A fault never stops the stream | A camera that fails or is unplugged leaves the stream running (section 9) |
| Settings turns nothing on | Settings has no on switch, and it opens no camera by itself (section 6) |
| macOS asks in one place | Only ALLOW on the Camera row makes macOS ask for the camera (section 10) |

## 2. The Facecam row

The caret beside STREAM (label `Stream options`) opens the stream menu. The
Facecam row is under the sources. Facecam is not a source: the camera goes
into the source that the member streams.

| State | The row |
|---|---|
| A camera | `Facecam`, the name of the camera, SET UP, a switch |
| No camera | `Facecam`, `No camera found`, a switch that does nothing. No SET UP |
| A camera fault while Facecam is on | `Camera is not available` in the place of the name |

- The list of cameras is read when the menu opens, not at the app start.
- SET UP opens the camera panel.
- The row shows on Windows and macOS. A Linux build has no row.

## 3. The camera panel

The panel is 400 px wide and stands on the control bar, in the place of the
menu. A click outside the panel closes it.

It opens in two ways:

1. By itself, the first time ever that the switch goes on. The member sees the
   picture before the crew does. The settings keep that the panel was seen
   (`facecam_panel_seen`). A press on SET UP counts as seen too.
2. From SET UP, each time after that.

| Part | Content |
|---|---|
| Head | `Facecam`, and the name of the game that the place belongs to |
| Picture | A 16:9 picture with the camera in its place, as the stream shows it. The member's own picture is mirrored. The stream is not |
| Camera | The camera picker. Only with two cameras or more |
| Spot | Six marks: `Top left`, `Top right`, `Middle left`, `Middle right`, `Bottom left`, `Bottom right` |
| Size | `S`, `M`, `L` |
| Follow my head | A switch (section 7) |
| Button | TURN ON while Facecam is off, TURN OFF while it is on. The same switch as the row |

- The picture is live while the panel is open, also before TURN ON. A preview
  puts nothing into the stream.
- A change of the spot or the size shows at once, in the panel and in a
  running stream.
- TURN ON is the white button of the panel. While the panel is open, STREAM is
  not white.
- In a short window the picture gives up height and stays 16:9. With the list
  of cameras open, a list that does not fit scrolls. The panel is never taller
  than the room above the control bar.

## 4. The place

The camera is a square with its four corners cut: the octagon of a person.
The place is a share of the game picture, so it is the same at every stream
size.

| Item | Value |
|---|---|
| Spots | Six: top right, top left, middle left, middle right, bottom left, bottom right |
| Start spot | Top right, for every game |
| Sizes | S, M, L: the side is 18 %, 24 % or 31 % of the picture height |
| Start size | M |
| Margin | 1.6 % of the picture height |
| Corner cut | 27 % of the side |

The spot and the size are kept per game (`camera_places`, by game id). A
window and the whole screen share one place. The place follows the game that
the sensor finds: each game has its HUD in another part of the picture.

## 5. The control bar

| State | The bar |
|---|---|
| Facecam on | A camera mark on the source pill, also before a stream. The mark is not a button |
| The picture goes out now | A red pip on the mark. All four are true: Facecam on, a hosted stream, not paused, the camera open |
| A camera fault | The struck-out camera, dimmed, with no pip |
| Facecam on, no game pill | A small pill of its own for the mark |
| The member hosts a stream | The caret stays beside END STREAM. Its menu holds the Facecam row alone |

The caret while live lets the member turn the camera off and on without an
end of the stream. It is not red and not white: it commits nothing.

## 6. Settings

Settings, AUDIO & VIDEO, has a CAMERA section on Windows and macOS.

| Part | Content |
|---|---|
| Picture | The 16:9 picture of the panel, 300 px wide. The camera shows in it while Facecam is on, and while the camera test runs. At other times a mark shows where the camera goes |
| CAMERA | The camera picker. With no camera: `No camera found` |
| Follow my head | The same switch as in the panel |
| Test button | `Start Test`, then `Stop Testing`. Under the picture, with the look of the microphone test |
| Camera row | macOS, while the camera is not allowed (section 10) |

The section has no on switch. The camera never opens because Settings opens,
or because the member opens the tab.

**The camera test.** With Facecam off, Start Test opens the camera for the
picture of the section. The member can try the camera choice and Follow my
head. Stop Testing closes the camera.

| Rule | As built |
|---|---|
| The button shows | Only when a test can run: Facecam off, no hosted stream, a camera, and (macOS) the camera allowed |
| The test ends by itself | When the member leaves the tab, closes Settings, starts a stream or turns Facecam on. Also when no camera is left |
| The switch | The test never changes the Facecam switch |
| The stream | The test never puts the camera into a stream |

## 7. Follow my head

Follow my head is on by default. The choice is saved (`camera_follow_head`).

- On: the square shows the part of the camera picture with the head in its
  middle, and glides after the head.
- Off: the square shows the middle of the camera picture.

| Item | Rule |
|---|---|
| Detector | The face detector of the OS, on Windows and on macOS. No model ships with m3llo |
| Rate | About two calls per second, on a copy of the frame that is 320 pixels wide |
| Thread | A thread of its own. The stream never waits for the detector |
| Two faces | The largest face is followed |
| No face | After 3 s the square goes back to the middle of the camera picture |
| No detector | The square keeps the middle of the camera picture |

**Privacy.** The detector finds where a face is, not whose face it is. The
face boxes stay in memory. They are not stored, not logged and not sent.

The motion rules are in 12-STREAMING.md section 3.8, "Head following".

## 8. When the camera is open

The device is open only while its picture goes somewhere.

| State | Camera | In the stream |
|---|---|---|
| Facecam off, no preview | Closed | No |
| Facecam on, no stream, no preview | Closed | No |
| The camera panel is open | Open | Only with Facecam on and a hosted stream |
| Facecam on, a hosted stream | Open | Yes |
| Facecam on, the stream is paused | Open | No. The viewers see the pause card |
| The AUDIO & VIDEO tab is open, Facecam on | Open | Only with a hosted stream |
| The camera test runs | Open | No |
| The AUDIO & VIDEO tab is open, Facecam off, no test | Closed | No |

The member closes the panel with Facecam on and no stream: the camera closes.
It opens again when the stream starts.

## 9. A camera fault, and no camera

| Case | Result |
|---|---|
| The camera does not open, is unplugged, or another app takes it | The stream goes on without it. The row reads `Camera is not available`. The mark is the struck-out camera |
| The frames of the camera stop for 1 s | The camera is no longer drawn. It is drawn again when frames come |
| A new try after a fault | The switch off and on |
| The saved camera is not there | The first camera of the list is used |
| No camera is left when the list is read | The switch goes off |
| No camera | The row reads `No camera found`. Nothing turns Facecam on |

## 10. The camera question of macOS

macOS asks the member once whether m3llo may use the camera.

While the camera is not allowed, a Camera row shows: `Camera`,
`macOS asks before m3llo can use your camera.`, and the button ALLOW. The row
is in the camera panel, in the place of the picture, and in the CAMERA section
of Settings.

| Rule | As built |
|---|---|
| What asks | Only ALLOW. Not the app start, not the switch, not the start of a stream |
| The switch with no permission | It stays off and opens the panel. The panel has no TURN ON then: ALLOW is the step |
| After a "no" | macOS does not ask again. ALLOW opens the Camera list of System Settings. The camera opens by itself when the member turns m3llo on there |
| Permission lost while Facecam is on | The switch goes off, so the mark never says that a camera is on |
| A camera that is not allowed | It does not open |

The text of the question is `NSCameraUsageDescription` in
`client/macos/Info.plist`.

## 11. In the stream

| Item | Rule |
|---|---|
| A paused stream | No camera picture goes out while the viewers see the pause card. It comes back at the resume |
| A still game picture | The camera keeps moving in the stream (12-STREAMING.md section 3.8, "A still game picture") |
| The stream key | A stream that the stream key starts with Facecam on says so. The notification reads `You are live. Camera is on`. The same line goes to the HUD toast; the HUD is off in this build (`hud_manager::HUD_AVAILABLE`) |
| The stills of a stream | The SFU takes stills of a running stream. It takes them of a stream with Facecam too, and the camera is in them: it is part of the picture. The stills show on the card of a stream before the watch (12-STREAMING.md section 7.9) and on the session cards of the crew feed ([STREAM-SNAPSHOTS-CLIENT.md](./STREAM-SNAPSHOTS-CLIENT.md)) |

| Platform | Camera source | The draw |
|---|---|---|
| Windows | Media Foundation | On the GPU, after the convert |
| macOS | CoreMediaIO | On the CPU, before the encode |
| Linux | None | None. The Linux host ignores Facecam |

## 12. What is saved

| Setting | Content |
|---|---|
| `camera_device` | The chosen camera. Empty: the first camera |
| `camera_places` | The spot and the size per game |
| `camera_follow_head` | Follow my head. Default on |
| `facecam_panel_seen` | The panel opened once |

The Facecam switch is not saved.

## 13. Cost

Measured with `mello_facecam_probe`. The method and the full tables are in
12-STREAMING.md section 3.8, "Cost".

| Item | Windows | macOS |
|---|---|---|
| RAM, the camera in the stream | About 7 MB | About 8 MB |
| RAM, Follow my head | About 13 MB more | About 22 MB more |
| Frame rate at 1080p60 | 58 fps with the camera off and with it on | Unchanged |

## 14. Known limits

| Limit | Impact |
|---|---|
| A window 1024 px wide | 1024 px is the window minimum. The control bar then has 444 px. The bar of a member who hosts a stream with a game pill is wider. The chat column covers the part that does not fit, and the caret beside END STREAM is in that part. The bar is too wide for this window without Facecam too |
| macOS, Facecam on over a fully still picture | The camera shows with the next game frame |
| A camera that slows down in low light | Its picture in the stream moves at the rate that the camera gives |

## 15. Tests

- Harness: `client/src/flow_tests/facecam.rs`, and the camera cases of
  `client/src/flow_tests/small_window.rs`.
- Unit: `client/src/facecam.rs` (the preview and the test rules),
  `mello-core/src/client/facecam.rs` (when the camera is open, the place).
- Journey: `qa/journeys/stream-facecam.ts` (flows STREAM-01 and STREAM-08). It
  uses the test camera (`MELLO_TEST_CAMERA`) and opens no real camera.
- Previews: `facecam.slint` (`PreviewPanel` and the other panel states),
  `stream_source_menu.slint` (`PreviewFacecam`, `PreviewFacecamNoCamera`),
  `control_bar.slint` (`PreviewFacecamOn`, `PreviewHostingFacecam`,
  `PreviewHostingFacecamFault`, `PreviewHostingWindowFacecam`),
  `settings_modal.slint` (`PreviewAudioCamera` and the other CAMERA states).
- The e2e state port reports `facecam`.
- libmello: 12-STREAMING.md section 3.8, "Tests".

## 16. Out of scope

- Facecam in game clips. A game clip has no camera.
- A stream of the camera alone. The menu row `Camera only` reads
  `Not available yet`.
- Linux.
- Camera tiles in the voice channel.

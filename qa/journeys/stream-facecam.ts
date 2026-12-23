// STREAM-01, STREAM-08: alice streams a game with Facecam on. bob watches the
// stream and decodes it. Then alice turns the camera off while live and the
// stream goes on. The stream runs through the local SFU.
//
// A journey cannot start a real game and must not open a real camera.
// - The game comes through the e2e-only fake sensor (POST /fake-game). A fake
//   game has no window, so its stream plays the reference clip of
//   mello_core::e2e_game.
// - The camera is the test pattern camera: MELLO_TEST_CAMERA makes it the only
//   camera of the app, and it draws a face that moves.
//
// The camera is drawn into the stream picture on Windows and macOS. On
// another host the journey still runs the menu, the panel, the preview, the
// stream and the viewer, and skips the check of the camera in the stream.
// The test camera needs no camera permission of macOS.
//
// Over SSH on Windows the NVIDIA decoder of the viewer does not start. Run
// it there with MELLO_WINDOWS_DECODER=mf in the shell.

import type { AppState } from "../../tools/mello-driver/src/app.ts";
import { journey } from "../../tools/mello-driver/src/journey.ts";
import { twoUsersInOneCrew } from "./lib/setup.ts";

const GAME_ID = "rocket-league";
const CAMERA_OPEN = 2;
const CAMERA_CLOSED = 0;

export default journey({
  id: "stream.facecam",
  flows: ["STREAM-01", "STREAM-08"],
  needs: ["sfu"],
  async run(ctx) {
    const { step, expect } = ctx;
    // Before the apps start: they read it at their start.
    process.env.MELLO_TEST_CAMERA = "1";
    const draws = process.platform === "win32" || process.platform === "darwin";
    const { alice, bob, aliceName } = await twoUsersInOneCrew(ctx);

    await step("alice plays a game: the bar names it, and Facecam is off", async () => {
      await alice.fakeGame("start", GAME_ID);
      const s = await alice.waitFor("the source pill names the game", (st) => st.facecam.game_name !== "");
      expect(s.facecam.supported, "this build shows Facecam");
      expect(!s.facecam.need_permission, "the test camera needs no permission");
      expect(!s.facecam.on, "Facecam is off at the app start");
    });

    await step("alice opens the STREAM menu: the Facecam row names the camera", async () => {
      await alice.click("Stream options");
      const s = await alice.waitFor("the row names the test camera", (st) => st.facecam.device_name !== "");
      expect(s.facecam.device_name === "Test camera", `the camera is the test camera, got ${s.facecam.device_name}`);
      expect(s.facecam.camera_status === CAMERA_CLOSED, "the list opens no camera");
    });

    await step("alice turns Facecam on: the panel opens by itself with her picture", async () => {
      await alice.click("Facecam");
      const s = await alice.waitFor(
        "Facecam on, the panel open, the camera picture in it",
        (st) => st.facecam.on && st.facecam.panel_open && st.facecam.has_preview && st.facecam.camera_status === CAMERA_OPEN,
        20_000,
      );
      expect(s.facecam.follow_head, "Follow my head is on by default");
      expect(s.facecam.spot === 0 && s.facecam.size === 1, `a new game starts top right, medium, got ${s.facecam.spot}/${s.facecam.size}`);
      await alice.checkpoint("facecam-panel");
    });

    await step("alice puts the camera bottom left, large, and closes the panel", async () => {
      await alice.click("Bottom left");
      await alice.click("Large");
      await alice.waitFor("the place is bottom left, large", (st) => st.facecam.spot === 4 && st.facecam.size === 2);
      await alice.checkpoint("facecam-panel-bottom-left-large");
      await alice.dismiss("camera_panel");
      // On, and its picture goes nowhere: the camera closes.
      await alice.waitFor(
        "the camera closes with the panel",
        (st) => st.facecam.on && !st.facecam.has_preview && st.facecam.camera_status === CAMERA_CLOSED,
        10_000,
      );
    });

    await step("alice starts the stream: the camera opens and goes into it", async () => {
      await alice.click("STREAM");
      await alice.waitFor("alice hosts", (st) => st.stream.hosting, 40_000);
      await alice.waitFor("the camera is open for the stream", (st) => st.facecam.camera_status === CAMERA_OPEN, 15_000);
      if (draws) {
        await alice.waitFor("pictures with the camera go out", (st) => st.facecam.frames_in_stream > 30, 20_000);
      }
      await alice.checkpoint("live-with-facecam");
    });

    let framesWithCamera = 0;
    await step("bob watches the stream and decodes it", async () => {
      await bob.waitFor(
        "bob sees alice's stream card",
        (st) => st.stream.cards.some((c) => c.streamer_name === aliceName && c.can_watch),
        20_000,
      );
      await bob.click(`Watch ${aliceName}`);
      const s = await bob.waitFor("bob decodes the stream", (st: AppState) => st.stream.watching && st.stream.frames_presented > 30, 40_000);
      framesWithCamera = s.stream.frames_presented;
      await bob.checkpoint("watching-the-stream-with-facecam");
    });

    await step("while live, the caret opens the Facecam row alone: alice turns the camera off, the stream goes on", async () => {
      await alice.click("Stream options");
      const controls = await alice.controls();
      expect(!controls.some((c) => c.label === "Pick a window"), "no source to pick while live");
      await alice.click("Facecam");
      await alice.waitFor(
        "Facecam off and the camera closed, still hosting",
        (st) => !st.facecam.on && st.facecam.camera_status === CAMERA_CLOSED && st.stream.hosting,
        10_000,
      );
      await alice.dismiss("source_menu");
      await bob.waitFor("bob still gets frames", (st) => st.stream.watching && st.stream.frames_presented > framesWithCamera + 30, 20_000);
    });

    await step("alice ends the stream, bob's watch ends", async () => {
      await alice.click("END STREAM");
      await alice.waitFor("alice no longer hosts", (st) => !st.stream.hosting, 20_000);
      await bob.waitFor("bob no longer watches", (st) => !st.stream.watching, 20_000);
    });

    await step("no hidden errors on either side", async () => {
      for (const u of [alice, bob]) {
        const errors = (await u.events()).filter((e) => e.message).map((e) => e.message);
        expect(errors.length === 0, `${u.name} has no Error events, got: ${errors.join(" | ")}`);
      }
    });
  },
});

// FEED-15: Crew history with game sessions (specs/features/CREW-FEED-ZONES.md
// section 7, #267).
//
// sara, a seeded member, played Rocket League 9 days ago and Valheim 16 days
// ago: two past weeks that hold a game session and nothing else.
//
// bob joins the crew after that. Every member reads every week of Crew
// history (the history gate is off, section 7.1), so bob gets both weeks
// open, each with its session card, with no quest gift. alice's quest card
// marks step 5 done and has five gifts: gift 5 is the OG badge.
//
// Not covered: a clip or a stream in a past week. No hook puts one there.

import type { App } from "../../tools/mello-driver/src/app.ts";
import { journey, type JourneyContext } from "../../tools/mello-driver/src/journey.ts";
import { onboardFromInvite, onboardWithNewCrew } from "./lib/onboarding.ts";
import { scrollToText, waitText } from "./lib/screen.ts";
import { GAME_POOL, seedMember, type SeedProfile } from "./lib/seed.ts";
import { readInviteCode } from "./lib/setup.ts";

const ROCKET_LEAGUE = { ...GAME_POOL[1], playtimeMin: 3_000 };
const VALHEIM = { ...GAME_POOL[7], playtimeMin: 2_000 };
const GAMES = [ROCKET_LEAGUE.name, VALHEIM.name];

/** alice makes a crew. sara joins it and reports one session in each of two past weeks. */
async function crewWithPastSessions(ctx: JourneyContext): Promise<{ alice: App; crew: string; code: string }> {
  const { runId, launch, step } = ctx;
  const crew = `History ${runId}`;
  const alice = await launch("alice");
  let code = "";
  await step("setup: alice creates a crew; sara joins with a session 9 days ago and one 16 days ago", async () => {
    await onboardWithNewCrew(alice, crew, `alice${runId}`, "Public");
    code = await readInviteCode(alice);
    const sara: SeedProfile = {
      name: "Sara",
      games: [ROCKET_LEAGUE, VALHEIM],
      sessions: [
        { game: ROCKET_LEAGUE, durationMin: 45, endLocalMin: 21 * 60, daysAgo: 9 },
        { game: VALHEIM, durationMin: 80, endLocalMin: 22 * 60, daysAgo: 16 },
      ],
      clips: 0,
      hue: 1,
    };
    await seedMember(code, sara.name, sara, runId);
    await alice.waitFor("alice sees sara", (s) => s.members.includes("Sara"), 20_000);
  });
  return { alice, crew, code };
}

/** The sessions are older than the free window: no card of them in the Sessions zone. */
function noFreeSession(app: App, ctx: JourneyContext, sessions: { game_name: string }[]): void {
  ctx.expect(
    sessions.every((c) => !GAMES.includes(c.game_name)),
    `${app.name}'s Sessions zone has no session of the past weeks, got ${sessions.map((c) => c.game_name).join(", ")}`,
  );
}

export const openWeeks = journey({
  id: "feed.history-sessions",
  flows: ["FEED-15"],
  async run(ctx) {
    const { runId, launch, step, expect } = ctx;
    const { alice, crew, code } = await crewWithPastSessions(ctx);

    await step("the first session of the crew is quest step 5: the row is done, and the card has five gifts", async () => {
      const s = await alice.waitFor("First session is done", (st) => !!st.feed_zones.quests?.rows[4]?.done, 30_000);
      const q = s.feed_zones.quests!;
      expect(q.rows.length === 5, `five steps, got ${q.rows.length}`);
      expect(q.gifts.length === 5, `five gifts, got ${q.gifts.length}`);
    });

    const bob = await launch("bob", `mello://join/${code}`);
    await step("bob joins after the sessions: his feed has the crew of three", async () => {
      await onboardFromInvite(bob, crew, `bob${runId}`);
      await bob.waitFor("bob's feed with three members", (st) => st.feed_zones.people.members === 3, 30_000);
    });

    await step("bob has two open weeks of Crew history, each with one session card", async () => {
      // The feed loads again after a join. The check is on the feed at rest.
      await bob.settle(["FeedLoaded"], 2_000, 20_000);
      const s = await bob.waitFor("two weeks of Crew history", (st) => st.feed_zones.history.length === 2, 30_000);
      const z = s.feed_zones;
      for (const w of z.history) {
        expect(w.clips === 1, `"${w.label}" has one card, got ${JSON.stringify(w)}`);
      }
      expect(z.history[0].label !== z.history[1].label, "two different weeks");
      noFreeSession(bob, ctx, z.sessions);
    });

    await step("the weeks show sara's sessions: Rocket League in the newer week, Valheim in the older one", async () => {
      const weeks = (await bob.state()).feed_zones.history.map((w) => w.label.toUpperCase());
      await bob.scrollToControl(weeks[0], 700, 500, 20);
      expect(await scrollToText(bob, ROCKET_LEAGUE.name, 700, 500), `${ROCKET_LEAGUE.name} is on screen`);
      await bob.checkpoint("week-newer");
      await bob.scrollToControl(weeks[1], 700, 500, 20);
      expect(await scrollToText(bob, VALHEIM.name, 700, 500), `${VALHEIM.name} is on screen`);
      expect(await waitText(bob, "Sara"), "the card names sara");
      const labels = (await bob.controls()).map((c) => c.label);
      expect(labels.every((l) => !l.startsWith("Locked ")), "no locked tile");
      const texts = await bob.ui.texts();
      expect(texts.every((t) => !t.includes("Unlock your crew") && !t.includes("Coming soon")), "no strip and no modal");
      await bob.checkpoint("week-older");
    });
  },
});

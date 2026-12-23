// Crew steps shared by the crew journeys: the crew menu and crew settings.

import type { App } from "../../../tools/mello-driver/src/app.ts";

/**
 * The items of the crew menu (crew_panel.slint). "Crew settings" and "Add channel" show only for an owner or an admin.
 * "Notifications" shows for a plain member: it opens crew settings on the NOTIFICATIONS tab.
 */
export type CrewMenuItem = "Crew settings" | "Add channel" | "Invite" | "Leave crew" | "Notifications";

/** The tabs of crew settings (crew_settings_modal.slint). */
export type CrewSettingsTab = "OVERVIEW" | "CHANNELS" | "MEMBERS";

/**
 * Open the crew menu of the active crew and choose an item. The menu is a
 * PopupWindow: its items take `activate`, not a pointer click (see
 * App.activate). The item is chosen at once after the menu opens.
 */
export async function crewMenu(app: App, item: CrewMenuItem): Promise<void> {
  await app.click("Crew menu");
  await app.activate(item);
}

/**
 * Open crew settings from the crew menu, on a tab. Waits until the modal is
 * open. The modal keeps the last tab, so the tab is always clicked.
 */
export async function openCrewSettings(app: App, tab: CrewSettingsTab = "OVERVIEW"): Promise<void> {
  await crewMenu(app, "Crew settings");
  await app.waitFor("crew settings open", (s) => s.open_modals.includes("crew_settings"), 5_000);
  await app.click(tab);
}

/** Close crew settings with its "Close" button. Waits until the modal is closed. */
export async function closeCrewSettings(app: App): Promise<void> {
  await app.click("Close");
  await app.waitFor("crew settings closed", (s) => !s.open_modals.includes("crew_settings"), 5_000);
}

/** The value of a text field by its label, as `controls()` reads it. */
export async function fieldValue(app: App, label: string): Promise<string> {
  return (await app.find(label)).value;
}

/**
 * Open the invite modal of the active crew. The one red invite on the feed is
 * "Invite your crew", in the People zone while the first five have an open
 * seat. Without it the crew menu has "Invite". Both open the same modal, so a
 * copy change touches this one function.
 *
 * The modal opens when the new invite code comes back. The wait reads the
 * state port, not the screen: on the Windows PC a busy UI thread handled the
 * code 4.8 s after the server sent it, and a 5 s find of "Invite link" lost.
 */
export async function openInvite(app: App): Promise<void> {
  const labels = (await app.controls()).map((c) => c.label);
  if (labels.includes("Invite your crew")) {
    await app.click("Invite your crew");
  } else {
    await crewMenu(app, "Invite");
  }
  await app.waitFor("the invite modal open", (s) => s.open_modals.includes("invite_share"), 15_000);
}

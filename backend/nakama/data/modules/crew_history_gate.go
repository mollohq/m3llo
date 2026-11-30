package main

// crewHistoryGate turns the per-viewer gate on Crew history on or off.
//
// The gate is off. Every member of a crew reads every week of Crew history,
// and step 5 of the crew quests grants nothing. The crew_feed payload keeps
// its fields: it says plus: true, and every week says locked: false.
//
// The clients no longer know what a locked week is. They skip a week with
// nothing to show and draw no upsell. Turn the gate on only after a client
// release that draws a locked week again.
//
// The code behind the gate stays: user_plus, IsUserPremium, the locked weeks
// and their teasers, the founding weeks, the admin RPCs. It is a var so the
// tests of that code can set the gate on.
//
// It is read in two places: crewFeedZones (who reads a week open) and
// questsMarkSession (the grant of step 5).
var crewHistoryGate = false

package main

// The OG badge, gift 5 of the crew quests. It belongs to the user, not to a
// crew: og_badges/og under the user, system-written. Every member of a crew
// at the moment its step 5 is done gets it, once, and keeps it in every crew.

const (
	OgBadgeCollection = "og_badges"
	OgBadgeKey        = "og"
)

// OgBadge is og_badges/og of a user.
type OgBadge struct {
	// CrewID is the crew whose step 5 gave the badge, and AtMs when.
	CrewID string `json:"crew_id"`
	AtMs   int64  `json:"at_ms"`
	// Hidden: the user does not show the badge. They keep it.
	Hidden bool `json:"hidden,omitempty"`
}

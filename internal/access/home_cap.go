package access

// HomeMaturityCap is the server-wide maturity ceiling on the rows of the home
// screen and of library pages (config.AccessHomeMaxContentRatingSettingKey and
// config.AccessHomeHideUnratedSettingKey). It narrows what discovery rows show
// without hiding anything from search, the library grid or item detail, which
// a profile's MaturityLimits would. The zero value caps nothing.
type HomeMaturityCap struct {
	// MaxContentRating is the ceiling home rows apply ("PG-13", "TV-14",
	// "FSK 12"), resolved the way a profile's max_content_rating is. Only ""
	// means no cap; a value that resolves to no age blocks every rated and
	// unrated title, as an unusable profile ceiling does.
	MaxContentRating string
	// HideUnrated keeps titles with no rating out of capped home rows. Off,
	// the cap admits them for viewers whose own limits do. It has no effect
	// without MaxContentRating.
	HideUnrated bool
}

// Active reports whether the cap restricts anything.
func (c HomeMaturityCap) Active() bool {
	return HasCeiling(c.MaxContentRating)
}

// Apply returns m narrowed by the cap; it never widens m. The content-rating
// ceiling becomes the stricter of the two. A title with no rating stays
// visible only when m already admitted it (no ceiling of its own, or
// access.unrated_content set to allow) and HideUnrated is off. The profile's
// allowed titles are dropped: the cap is the same for every viewer, and an
// allowance lifts a title past every limit, the cap included.
func (c HomeMaturityCap) Apply(m MaturityLimits) MaturityLimits {
	if !c.Active() {
		return m
	}
	allowUnrated := !HasCeiling(m.MaxContentRating) || m.AllowUnratedContent
	m.MaxContentRating = StricterCeiling(m.MaxContentRating, c.MaxContentRating)
	m.AllowUnratedContent = allowUnrated && !c.HideUnrated
	m.AllowedTitleIDs = nil
	return m
}

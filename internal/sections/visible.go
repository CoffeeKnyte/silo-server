package sections

import (
	"encoding/json"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// VisibleSections returns the rows of a page that a viewer may see: the
// admin rows merged with the profile's overrides (Resolve: hidden and removed
// rows dropped, renames and limit overrides applied), less the rows whose
// configured libraries all lie outside the viewer's access. Native Home and
// the Jellyfin-compatible views both build on it, so a row stays off one
// surface exactly when it stays off the other. Callers apply ForClient for
// the client they answer.
func VisibleSections(admin []*PageSection, overrides []ProfileSectionOverride, filter catalog.AccessFilter) []ResolvedSection {
	return FilterByAccess(Resolve(admin, overrides), filter)
}

// FilterByAccess drops, in place, the rows whose configured libraries all lie
// outside filter. A row that names no library is kept: its fetch is scoped by
// the filter itself.
func FilterByAccess(resolved []ResolvedSection, filter catalog.AccessFilter) []ResolvedSection {
	if filter.AllowedLibraryIDs == nil && len(filter.DisabledLibraryIDs) == 0 {
		return resolved
	}

	out := resolved[:0]
	for _, section := range resolved {
		if AllowedByAccess(section, filter) {
			out = append(out, section)
		}
	}
	return out
}

// AllowedByAccess reports whether the viewer behind filter may see a row: one
// that names no library, or one that names at least one library the filter
// permits.
func AllowedByAccess(section ResolvedSection, filter catalog.AccessFilter) bool {
	configLibraryIDs := ParseConfigFilters(section.Config).LibraryIDs()
	if len(configLibraryIDs) == 0 {
		return true
	}

	_, none := filter.LibraryScope(configLibraryIDs)
	return !none
}

// ProfileOverridesFromStore converts a profile's stored section overrides to
// the resolver's form.
func ProfileOverridesFromStore(storeOverrides []userstore.SectionOverride) []ProfileSectionOverride {
	result := make([]ProfileSectionOverride, len(storeOverrides))
	for i, o := range storeOverrides {
		var cfg json.RawMessage
		if o.Config != "" {
			cfg = json.RawMessage(o.Config)
		}
		var userCfg json.RawMessage
		if o.UserConfig != "" {
			userCfg = json.RawMessage(o.UserConfig)
		}
		result[i] = ProfileSectionOverride{
			ID:          o.ID,
			ProfileID:   o.ProfileID,
			Scope:       o.Scope,
			LibraryID:   o.LibraryID,
			SectionID:   o.SectionID,
			Position:    o.Position,
			Hidden:      o.Hidden,
			Removed:     o.Removed,
			SectionType: SectionType(o.SectionType),
			Title:       o.Title,
			Featured:    o.Featured,
			ItemLimit:   o.ItemLimit,
			Config:      cfg,
			CreatedAt:   o.CreatedAt,
			UpdatedAt:   o.UpdatedAt,
			// User-added recipe fields. Without these the resolver sees
			// SectionType="" / IsUserAdded=false on every load and silently
			// drops profile-built sections.
			IsUserAdded:     o.IsUserAdded,
			UserSectionType: SectionType(o.UserSectionType),
			UserConfig:      userCfg,
			UserTitle:       o.UserTitle,
		}
	}
	return result
}

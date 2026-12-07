package playback

import (
	"strings"

	"github.com/Silo-Server/silo-server/internal/lang"
	"github.com/Silo-Server/silo-server/internal/models"
)

// MaxVersionTriesWithoutEncode bounds how many other versions a start, a replan
// or a Jellyfin PlaybackInfo tries for one that plays without a video encode:
// each try is a full plan or negotiation.
const MaxVersionTriesWithoutEncode = 3

// SubtitleChoice is one subtitle track in the shape the native planner and the
// Jellyfin negotiation can both describe. Index is whatever the caller
// addresses the track by: a combined ordinal or a Jellyfin stream index.
type SubtitleChoice struct {
	Index           int
	Language        string
	Title           string
	Codec           string
	Forced          bool
	HearingImpaired bool
}

// hearingImpaired also reads the title: Blu-ray PGS tracks are commonly titled
// "SDH" with no stream flag, while their sidecars carry the flag.
func (c SubtitleChoice) hearingImpaired() bool {
	if c.HearingImpaired {
		return true
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(c.Title), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		if word == "sdh" {
			return true
		}
	}
	return false
}

// MatchTextSubtitle returns the Index of the text track that best stands in for
// want, or -1. A stand-in has the same language and forced state: a full track
// never replaces forced-only dialog. Among those the hearing-impaired variant
// is preferred, then the same title, then list order.
func MatchTextSubtitle(want SubtitleChoice, candidates []SubtitleChoice) int {
	language := lang.PrimaryLanguage(want.Language)
	if language == "" {
		return -1
	}
	best, bestScore := -1, -1
	for _, candidate := range candidates {
		if candidate.Forced != want.Forced || !isTextSubtitleV3(candidate.Codec) || lang.PrimaryLanguage(candidate.Language) != language {
			continue
		}
		score := 0
		if candidate.hearingImpaired() == want.hearingImpaired() {
			score += 2
		}
		if strings.EqualFold(strings.TrimSpace(candidate.Title), strings.TrimSpace(want.Title)) {
			score++
		}
		if score > bestScore {
			best, bestScore = candidate.Index, score
		}
	}
	return best
}

// SubtitleChoicesFromFileV3 lists file's tracks by the combined ordinals
// BuildSubtitleInventoryV3 publishes.
func SubtitleChoicesFromFileV3(file *models.MediaFile, additional []SubtitleInventoryEntryV3) []SubtitleChoice {
	if file == nil {
		return nil
	}
	choices := make([]SubtitleChoice, 0, len(file.ExternalSubtitles)+len(file.SubtitleTracks)+len(additional))
	for i, track := range file.ExternalSubtitles {
		choices = append(choices, SubtitleChoice{
			Index: i, Language: track.Language, Title: track.Title, Codec: track.Format,
			Forced: track.Forced, HearingImpaired: track.HearingImpaired,
		})
	}
	for i, track := range file.SubtitleTracks {
		choices = append(choices, SubtitleChoice{
			Index: len(file.ExternalSubtitles) + i, Language: track.Language, Title: track.Title, Codec: track.Codec,
			Forced: track.Forced, HearingImpaired: track.HearingImpaired,
		})
	}
	for _, entry := range additional {
		choices = append(choices, SubtitleChoice{
			Index: entry.CombinedIndex, Language: entry.Language, Title: entry.Label, Codec: entry.Codec,
			Forced: entry.Forced, HearingImpaired: entry.HearingImpaired,
		})
	}
	return choices
}

// TextSubtitleStandInV3 returns the combined index of the text track on target
// that MatchTextSubtitle picks for the external or embedded subtitle request
// selects on source, or false when request selects none of those or target has
// no such track.
func TextSubtitleStandInV3(source, target *models.MediaFile, request StartRequestV3) (int, bool) {
	selected, ok := requestedSubtitleIndexV3(source, request)
	if !ok || selected < 0 {
		return -1, false
	}
	for _, choice := range SubtitleChoicesFromFileV3(source, nil) {
		if choice.Index == selected {
			index := MatchTextSubtitle(choice, SubtitleChoicesFromFileV3(target, nil))
			return index, index >= 0
		}
	}
	return -1, false
}

// SameAudioLanguage reports whether moving from one audio language to another
// keeps what the viewer hears. An unknown language cannot be compared, so it
// does not refuse the move.
func SameAudioLanguage(current, candidate string) bool {
	a, b := lang.PrimaryLanguage(current), lang.PrimaryLanguage(candidate)
	return a == "" || b == "" || a == b
}

// VersionSlot is what makes two files the same version of a title.
type VersionSlot struct {
	EditionKey           string
	PresentationKind     string
	PresentationGroupKey string
}

// SameVersionSlot reports whether candidate can stand in for source without
// changing the edition or presentation the viewer is watching.
func SameVersionSlot(source, candidate VersionSlot) bool {
	if source.EditionKey != candidate.EditionKey {
		return false
	}
	if source.PresentationGroupKey != "" && candidate.PresentationGroupKey != "" && source.PresentationGroupKey != candidate.PresentationGroupKey {
		return false
	}
	return source.PresentationKind == "" || candidate.PresentationKind == "" || source.PresentationKind == candidate.PresentationKind
}

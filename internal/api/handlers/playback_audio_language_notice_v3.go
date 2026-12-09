package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/Silo-Server/silo-server/internal/lang"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

// audioLanguageNoticeTTL is how long a notice waits for a player that has not
// opened its realtime socket yet: a start's player opens it right after the
// start answers.
const audioLanguageNoticeTTL = 2 * time.Minute

// audioLanguageNoticeReason is the reason an audio language notice carries.
const audioLanguageNoticeReason = "audio_language_changed"

// audioLanguageChangeV3 returns the two languages when playing to's track at
// toIndex instead of from's track at fromIndex changes the language the viewer
// hears. A version swap remaps the viewer's audio to the closest track on the
// other version, which can be a dub when that version has no track in the
// viewer's language. Unknown languages report no change.
func audioLanguageChangeV3(from *models.MediaFile, fromIndex int, to *models.MediaFile, toIndex int) (wanted, playing string, changed bool) {
	wanted = noticeLanguageV3(audioTrackLanguageAtV3(from, fromIndex))
	playing = noticeLanguageV3(audioTrackLanguageAtV3(to, toIndex))
	return wanted, playing, wanted != "" && playing != "" && wanted != playing
}

// noticeLanguageV3 is the language a track tag names, as the notice compares
// and names it: a macrolanguage member as its macrolanguage ("cmn" as "zh"),
// and empty for a tag that names no single spoken language (undetermined,
// multiple, none, uncoded, or private use).
func noticeLanguageV3(value string) string {
	primary := lang.PrimaryLanguage(value)
	switch {
	case primary == "", primary == "mul", primary == "zxx", primary == "mis":
		return ""
	case len(primary) == 3 && primary >= "qaa" && primary <= "qtz":
		return ""
	}
	// Only a code x/text knows: it reads an unknown one ("jp") as "und" and
	// then guesses English for it.
	if _, err := language.ParseBase(primary); err != nil {
		return primary
	}
	tag, err := language.Macro.Canonicalize(language.Make(primary))
	if err != nil {
		return primary
	}
	if base, confidence := tag.Base(); confidence == language.Exact {
		return base.String()
	}
	return primary
}

func audioTrackLanguageAtV3(file *models.MediaFile, index int) string {
	if file == nil || index < 0 || index >= len(file.AudioTracks) {
		return ""
	}
	return file.AudioTracks[index].Language
}

// audioLanguageNameV3 is the English name of a language code, or the code.
func audioLanguageNameV3(code string) string {
	tag, err := language.Parse(code)
	if err != nil {
		return code
	}
	if name := display.English.Languages().Name(tag); name != "" {
		return name
	}
	return code
}

// audioLanguageNoticeMessageV3 is the notice a viewer gets when the version
// that plays has no audio in the language they chose.
func audioLanguageNoticeMessageV3(wanted, playing string) (title, message string) {
	return "Audio language changed", fmt.Sprintf("This version has no %s audio, so it plays in %s.", audioLanguageNameV3(wanted), audioLanguageNameV3(playing))
}

// noticeAudioLanguageChangeV3 tells the session's player, with a
// display_message, that a start plays a version in another language than the
// one the viewer chose on the requested file. The plan itself is unchanged.
// It is a best effort: a player that never opens its realtime socket, or a
// client that does not show display_message, gets no notice.
func (h *PlaybackHandler) noticeAudioLanguageChangeV3(ctx context.Context, sessionID string, from *models.MediaFile, fromIndex int, to *models.MediaFile, toIndex int) {
	if from == nil || to == nil || from.ID == to.ID || otherPartOfSameVersionV3(from, to) {
		return
	}
	if wanted, playing, changed := audioLanguageChangeV3(from, fromIndex, to, toIndex); changed {
		h.sendAudioLanguageNoticeV3(ctx, sessionID, wanted, playing, from.ID, to.ID)
	}
}

// noticeReplanAudioLanguageChangeV3 is noticeAudioLanguageChangeV3 for a
// replan that moved playback to another version. It runs before the replan
// answers, so a notice still held for the version left behind is dropped
// before the player can connect for it. The viewer is told when the new
// version's language is not the one they chose and is either new to this
// session or follows a new choice: a session that already fell back to a dub
// is not told again, one that returns to the viewer's language is not told at
// all, and a viewer who picks another language that the new version lacks is.
func (h *PlaybackHandler) noticeReplanAudioLanguageChangeV3(ctx context.Context, sessionID string, previous, updated *playback.AttemptRecordV3, plan *playback.PlanV3) {
	if h == nil || h.fileResolver == nil || previous == nil || updated == nil || plan == nil ||
		previous.EffectiveMediaFileID == updated.EffectiveMediaFileID {
		return
	}
	h.CommandDispatcher.ClearHeld(sessionID)
	from, err := h.fileResolver.GetByID(ctx, previous.EffectiveMediaFileID)
	if err != nil || from == nil {
		return
	}
	to, err := h.fileResolver.GetByID(ctx, updated.EffectiveMediaFileID)
	if err != nil || to == nil || otherPartOfSameVersionV3(from, to) {
		return
	}
	was := noticeLanguageV3(audioTrackLanguageAtV3(from, selectedAudioIndexV3(&previous.CurrentPlan, from, -1)))
	playing := noticeLanguageV3(audioTrackLanguageAtV3(to, selectedAudioIndexV3(plan, to, -1)))
	chosenBefore := desiredAudioLanguageNoticeV3(previous.DesiredTracks)
	wanted := desiredAudioLanguageNoticeV3(updated.DesiredTracks)
	if wanted == "" {
		wanted = was
	}
	if wanted == "" || playing == "" || playing == wanted {
		return
	}
	if playing == was && chosenBefore == wanted {
		return
	}
	h.sendAudioLanguageNoticeV3(ctx, sessionID, wanted, playing, from.ID, to.ID)
}

// otherPartOfSameVersionV3 reports a move between parts of one multi-part
// version, such as a resume into its second part: not another version.
func otherPartOfSameVersionV3(from, to *models.MediaFile) bool {
	return from.PresentationPartTotal > 1 && to.PresentationPartTotal > 1 &&
		from.PresentationGroupKey == to.PresentationGroupKey && from.PresentationPartIndex != to.PresentationPartIndex
}

// desiredAudioLanguageNoticeV3 is the language of the audio track the viewer
// chose, as the notice compares it, or empty.
func desiredAudioLanguageNoticeV3(desired *playback.DesiredTracksV3) string {
	if desired == nil || desired.Audio == nil {
		return ""
	}
	return noticeLanguageV3(desired.Audio.Track.Language)
}

// sendAudioLanguageNoticeV3 sends the notice now, or when the player opens
// its realtime socket (CommandDispatcher.DispatchWhenConnected).
func (h *PlaybackHandler) sendAudioLanguageNoticeV3(ctx context.Context, sessionID, wanted, playing string, fromID, toID int) {
	if h == nil || h.CommandDispatcher == nil || sessionID == "" {
		return
	}
	title, message := audioLanguageNoticeMessageV3(wanted, playing)
	payload, _ := json.Marshal(map[string]string{displayMessageTitleKey: title, displayMessageTextKey: message}) // a string map always encodes
	command, err := playback.NewCommandEnvelope(sessionID, uuid.NewString(), playback.CommandDisplayMessage, payload)
	if err != nil {
		return
	}
	command.Reason = audioLanguageNoticeReason
	command.IssuedBy = &playback.CommandIssuedBy{Kind: "server"}
	dispatch := func(ctx context.Context) {
		if err := h.CommandDispatcher.DispatchWhenConnected(command, audioLanguageNoticeTTL); err != nil {
			slog.InfoContext(ctx, "audio language notice not sent", logComponentKey, playbackLogValueV3, "session", sessionID, "error", err)
		}
	}
	if h.RealtimeHub.HasLane(sessionID) {
		// A socket write can stall for its whole timeout; the start or replan
		// answers without waiting for it. Holding for a later socket is
		// immediate.
		go dispatch(context.WithoutCancel(ctx))
	} else {
		dispatch(ctx)
	}
	slog.InfoContext(ctx, "playback version plays another audio language", logComponentKey, playbackLogValueV3,
		"session", sessionID, "from_file_id", fromID, "effective_file_id", toID, "wanted_language", wanted, "playing_language", playing)
}

// selectedAudioIndexV3 is the audio ordinal plan selects on file, or fallback
// when the plan names no audio track there.
func selectedAudioIndexV3(plan *playback.PlanV3, file *models.MediaFile, fallback int) int {
	if plan == nil || plan.SelectedTracks.Audio == nil || file == nil {
		return fallback
	}
	if fileID, kind, ordinal, ok := playback.ParseTrackIDV3(plan.SelectedTracks.Audio.ID); ok && kind == "audio" && fileID == file.ID {
		return ordinal
	}
	return fallback
}

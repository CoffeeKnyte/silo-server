package handlers

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/playback"
)

type noticeTestConn struct {
	mu       sync.Mutex
	messages []playback.CommandEnvelope
}

func (c *noticeTestConn) WriteJSON(v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if command, ok := v.(playback.CommandEnvelope); ok {
		c.messages = append(c.messages, command)
	}
	return nil
}

func (c *noticeTestConn) notices(t *testing.T) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var texts []string
	for _, command := range c.messages {
		if command.Name != playback.CommandDisplayMessage {
			continue
		}
		var payload map[string]string
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if command.Reason != audioLanguageNoticeReason {
			t.Fatalf("notice reason = %q", command.Reason)
		}
		texts = append(texts, payload[displayMessageTitleKey]+": "+payload[displayMessageTextKey])
	}
	return texts
}

// waitNotices waits for the replan's notice, which is sent off the request.
func (c *noticeTestConn) waitNotices(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := c.notices(t)
		if len(got) >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func withNoticeHubV3(handler *PlaybackHandler) *playback.RealtimeHub {
	hub := playback.NewRealtimeHub()
	handler.RealtimeHub = hub
	handler.CommandDispatcher = playback.NewCommandDispatcher(playback.NewSessionManager(0, 0), hub, nil)
	return hub
}

// A start that Auto moves to a smaller version in another language still
// plays it, and the player is told once it opens its realtime socket.
func TestStartNoticesAudioLanguageChange(t *testing.T) {
	for _, tc := range []struct {
		name            string
		siblingLanguage string
		want            []string
	}{
		{name: "other language", siblingLanguage: "fr", want: []string{"Audio language changed: This version has no English audio, so it plays in French."}},
		{name: "same language", siblingLanguage: "eng"},
		{name: "untagged sibling", siblingLanguage: ""},
		{name: "multiple-language sibling", siblingLanguage: "mul"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, source, alternate, startRequest := cellularMultiVersionFixtureV3(t)
			hub := withNoticeHubV3(handler)
			source.AudioTracks = []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo", Default: true, Language: "en"}}
			alternate.AudioTracks = []models.AudioTrack{{Codec: "aac", Channels: 2, Layout: "stereo", Default: true, Language: tc.siblingLanguage}}
			startRequest.QualityPreference = playback.QualityAutoV3
			startRequest.BandwidthCapKbps = new(10_000)

			started, err := handler.startPlaybackV2ForTest(t, startRequest)
			if err != nil || started.PlaybackPlan == nil {
				t.Fatalf("start: err=%v response=%#v", err, started)
			}
			t.Cleanup(func() { handler.tm.CloseTranscodeSession(started.SessionID, "") })
			if started.PlaybackPlan.EffectiveMediaFileID != alternate.ID {
				t.Fatalf("played file %d, want the sibling %d: the notice must not change the plan", started.PlaybackPlan.EffectiveMediaFileID, alternate.ID)
			}

			conn := &noticeTestConn{}
			hub.Register(started.SessionID, conn)
			if got := conn.notices(t); len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
				t.Fatalf("notices = %q, want %q", got, tc.want)
			}
		})
	}
}

func dubNoticeFixtureV3(t *testing.T, quality string) (*versionChangeFixtureV3, *playback.RealtimeHub) {
	t.Helper()
	var hub *playback.RealtimeHub
	f := newVersionChangeFixtureV3(t, func(f *versionChangeFixtureV3) {
		hub = withNoticeHubV3(f.handler)
		f.source.AudioTracks = []models.AudioTrack{{Language: "en", Codec: "aac", Channels: 6, Layout: "5.1", Default: true}}
		f.source.ExternalSubtitles = nil
		f.alternate.AudioTracks = []models.AudioTrack{{Language: "fr", Codec: "aac", Channels: 2, Layout: "stereo", Default: true}}
		english := 0
		f.startRequest.AudioTrackIndex = &english
		f.startRequest.AudioTrackID = playback.TrackIDV3(f.source.ID, "audio", english)
		f.startRequest.SubtitleTrackIndex, f.startRequest.SubtitleTrackID = nil, ""
		f.startRequest.QualityPreference = quality
	})
	t.Cleanup(func() { f.handler.tm.CloseTranscodeSession(f.started.SessionID, "") })
	return f, hub
}

const frenchDubNoticeV3 = "Audio language changed: This version has no English audio, so it plays in French."

// A quality replan that moves a connected player to a 1080p dub tells it, and
// a replan back to the viewer's language does not.
func TestReplanNoticesAudioLanguageChange(t *testing.T) {
	f, hub := dubNoticeFixtureV3(t, playback.QualityOriginalV3)
	if f.started.PlaybackPlan.EffectiveMediaFileID != f.source.ID {
		t.Fatalf("start played file %d, want the 4K source %d", f.started.PlaybackPlan.EffectiveMediaFileID, f.source.ID)
	}
	conn := &noticeTestConn{}
	hub.Register(f.started.SessionID, conn)

	dub := f.replan(t, f.started, "dub-notice-0001", playback.ReplanOperationQualityChangeV3, "1080p", f.started.PlaybackPlan.SelectedTracks)
	if dub.PlaybackPlan.EffectiveMediaFileID != f.alternate.ID {
		t.Fatalf("1080p replan played file %d, want the 1080p version %d", dub.PlaybackPlan.EffectiveMediaFileID, f.alternate.ID)
	}
	if got := conn.waitNotices(t, 1); len(got) != 1 || got[0] != frenchDubNoticeV3 {
		t.Fatalf("notices after the 1080p replan = %q, want %q", got, frenchDubNoticeV3)
	}

	back := f.replan(t, dub, "dub-notice-0002", playback.ReplanOperationQualityChangeV3, playback.QualityOriginalV3, dub.PlaybackPlan.SelectedTracks)
	if back.PlaybackPlan.EffectiveMediaFileID != f.source.ID {
		t.Fatalf("original replan played file %d, want the 4K source %d", back.PlaybackPlan.EffectiveMediaFileID, f.source.ID)
	}
	// The replan decided before it answered: a notice would already be on
	// its way, and the earlier one has arrived.
	time.Sleep(20 * time.Millisecond)
	if got := conn.notices(t); len(got) != 1 {
		t.Fatalf("returning to English added notices: %q", got)
	}
}

// A start's notice held for a player that has not connected is dropped when a
// replan moves playback back to the viewer's language first.
func TestReplanDropsStaleHeldNotice(t *testing.T) {
	f, hub := dubNoticeFixtureV3(t, "1080p")
	if f.started.PlaybackPlan.EffectiveMediaFileID != f.alternate.ID {
		t.Fatalf("start played file %d, want the 1080p version %d", f.started.PlaybackPlan.EffectiveMediaFileID, f.alternate.ID)
	}
	back := f.replan(t, f.started, "stale-notice-0001", playback.ReplanOperationQualityChangeV3, playback.QualityOriginalV3, f.started.PlaybackPlan.SelectedTracks)
	if back.PlaybackPlan.EffectiveMediaFileID != f.source.ID {
		t.Fatalf("original replan played file %d, want the 4K source %d", back.PlaybackPlan.EffectiveMediaFileID, f.source.ID)
	}
	conn := &noticeTestConn{}
	hub.Register(f.started.SessionID, conn)
	if got := conn.notices(t); len(got) != 0 {
		t.Fatalf("a player that connects after the replan got %q", got)
	}
}

// Without the replan, the held start notice reaches the player.
func TestStartNoticeWaitsForPlayer(t *testing.T) {
	f, hub := dubNoticeFixtureV3(t, "1080p")
	conn := &noticeTestConn{}
	hub.Register(f.started.SessionID, conn)
	if got := conn.notices(t); len(got) != 1 || got[0] != frenchDubNoticeV3 {
		t.Fatalf("notices = %q, want %q", got, frenchDubNoticeV3)
	}
}

func TestOtherPartOfSameVersion(t *testing.T) {
	single := &models.MediaFile{ID: 1}
	part1 := &models.MediaFile{ID: 2, PresentationPartIndex: 1, PresentationPartTotal: 2, PresentationGroupKey: "a"}
	part2 := &models.MediaFile{ID: 3, PresentationPartIndex: 2, PresentationPartTotal: 2, PresentationGroupKey: "a"}
	otherPart1 := &models.MediaFile{ID: 4, PresentationPartIndex: 2, PresentationPartTotal: 2, PresentationGroupKey: "b"}
	if !otherPartOfSameVersionV3(part1, part2) {
		t.Error("parts of one version must count as the same version")
	}
	if otherPartOfSameVersionV3(single, part1) || otherPartOfSameVersionV3(part1, single) || otherPartOfSameVersionV3(part1, otherPart1) {
		t.Error("a single file and a multi-part version, or two multi-part versions, are different versions")
	}
}

func TestAudioLanguageNoticeLanguages(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		changed  bool
	}{
		{"en", "fr", true},
		{"eng", "en-US", false},
		{"zh", "cmn", false},
		{"en", "jp", true},
		{"en", "und", false},
		{"en", "zxx", false},
		{"", "fr", false},
	} {
		from := &models.MediaFile{ID: 1, AudioTracks: []models.AudioTrack{{Language: tc.from}}}
		to := &models.MediaFile{ID: 2, AudioTracks: []models.AudioTrack{{Language: tc.to}}}
		if _, _, changed := audioLanguageChangeV3(from, 0, to, 0); changed != tc.changed {
			t.Errorf("%q -> %q changed = %v, want %v", tc.from, tc.to, changed, tc.changed)
		}
	}
	if _, message := audioLanguageNoticeMessageV3("ja", "en"); message != "This version has no Japanese audio, so it plays in English." {
		t.Errorf("message = %q", message)
	}
}

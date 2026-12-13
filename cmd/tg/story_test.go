package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-faster/errors"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/cli/internal/output"
)

// imageJPEG is a photo's MIME type in these tests.
const imageJPEG = "image/jpeg"

func TestParseStoryPrivacy(t *testing.T) {
	for _, tc := range []struct {
		in    string
		kind  string
		users []string
		str   string
	}{
		{"everyone", storyPrivacyEveryone, nil, "everyone"},
		{" Everyone ", storyPrivacyEveryone, nil, "everyone"},
		{"public", storyPrivacyEveryone, nil, "everyone"},
		{storyPrivacyContacts, storyPrivacyContacts, nil, storyPrivacyContacts},
		{"close-friends", storyPrivacyCloseFriends, nil, "close-friends"},
		{"close_friends", storyPrivacyCloseFriends, nil, "close-friends"},
		{"selected:@a,@b", storyPrivacySelected, []string{"@a", "@b"}, "selected:@a,@b"},
		{"Selected: @a , ,id:42 ", storyPrivacySelected, []string{"@a", "id:42"}, "selected:@a,id:42"},
	} {
		got, err := parseStoryPrivacy(tc.in)
		if err != nil {
			t.Errorf("parseStoryPrivacy(%q): %v", tc.in, err)
			continue
		}
		if got.kind != tc.kind || strings.Join(got.users, "|") != strings.Join(tc.users, "|") || got.String() != tc.str {
			t.Errorf("parseStoryPrivacy(%q) = %+v (%s), want %s %v (%s)", tc.in, got, got, tc.kind, tc.users, tc.str)
		}
	}
	for _, bad := range []string{"", "friends", "selected", "selected:", "selected: , ", "only:@a"} {
		_, err := parseStoryPrivacy(bad)
		var usage usageError
		if !errors.As(err, &usage) {
			t.Errorf("parseStoryPrivacy(%q) error = %v, want a usage error", bad, err)
		}
	}
}

func TestStoryPrivacyRules(t *testing.T) {
	users := []tg.InputUserClass{&tg.InputUser{UserID: 1, AccessHash: 2}, &tg.InputUser{UserID: 3, AccessHash: 4}}
	for _, tc := range []struct {
		kind string
		want any
	}{
		{storyPrivacyEveryone, (*tg.InputPrivacyValueAllowAll)(nil)},
		{storyPrivacyContacts, (*tg.InputPrivacyValueAllowContacts)(nil)},
		{storyPrivacyCloseFriends, (*tg.InputPrivacyValueAllowCloseFriends)(nil)},
		{storyPrivacySelected, (*tg.InputPrivacyValueAllowUsers)(nil)},
	} {
		rules := storyPrivacy{kind: tc.kind}.rules(users)
		if len(rules) != 1 {
			t.Fatalf("%s: %d rules, want 1", tc.kind, len(rules))
		}
		switch r := rules[0].(type) {
		case *tg.InputPrivacyValueAllowAll:
			if _, ok := tc.want.(*tg.InputPrivacyValueAllowAll); !ok {
				t.Errorf("%s -> %T", tc.kind, r)
			}
		case *tg.InputPrivacyValueAllowContacts:
			if _, ok := tc.want.(*tg.InputPrivacyValueAllowContacts); !ok {
				t.Errorf("%s -> %T", tc.kind, r)
			}
		case *tg.InputPrivacyValueAllowCloseFriends:
			if _, ok := tc.want.(*tg.InputPrivacyValueAllowCloseFriends); !ok {
				t.Errorf("%s -> %T", tc.kind, r)
			}
		case *tg.InputPrivacyValueAllowUsers:
			if _, ok := tc.want.(*tg.InputPrivacyValueAllowUsers); !ok {
				t.Errorf("%s -> %T", tc.kind, r)
			}
			if len(r.Users) != 2 || r.Users[1].(*tg.InputUser).UserID != 3 {
				t.Errorf("selected users = %v", r.Users)
			}
		default:
			t.Errorf("%s -> unexpected %T", tc.kind, r)
		}
	}
}

func TestParseStoryPeriod(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 0, 6 * time.Hour: 21600, 24 * time.Hour: 86400, 48 * time.Hour: 172800} {
		got, err := parseStoryPeriod(d)
		if err != nil || got != want {
			t.Errorf("parseStoryPeriod(%s) = %d, %v; want %d", d, got, err, want)
		}
	}
	for _, d := range []time.Duration{time.Hour, 36 * time.Hour, -time.Hour} {
		var usage usageError
		if _, err := parseStoryPeriod(d); !errors.As(err, &usage) {
			t.Errorf("parseStoryPeriod(%s) error = %v, want a usage error", d, err)
		}
	}
}

func TestStoryCaption(t *testing.T) {
	text, ents, err := storyCaption(`New <b>drop</b>: <a href="https://example.com/x">shop</a>`, true)
	if err != nil {
		t.Fatal(err)
	}
	if text != "New drop: shop" {
		t.Errorf("text = %q", text)
	}
	var bold, link bool
	for _, e := range ents {
		switch v := e.(type) {
		case *tg.MessageEntityBold:
			bold = true
		case *tg.MessageEntityTextURL:
			link = v.URL == "https://example.com/x"
		}
	}
	if !bold || !link {
		t.Errorf("entities = %v, want bold and a text_url", ents)
	}

	text, ents, err = storyCaption("<b>not parsed</b>", false)
	if err != nil || text != "<b>not parsed</b>" || len(ents) != 0 {
		t.Errorf("plain caption = %q %v %v", text, ents, err)
	}
	if text, ents, err = storyCaption("", true); err != nil || text != "" || ents != nil {
		t.Errorf("empty caption = %q %v %v", text, ents, err)
	}
}

// buildTestStoryRequest builds a request the way postStory does, from parsed
// flags.
func buildTestStoryRequest(t *testing.T, privacy string, keep, noforwards bool, period time.Duration, caption string) *tg.StoriesSendStoryRequest {
	t.Helper()
	p, err := parseStoryPrivacy(privacy)
	if err != nil {
		t.Fatal(err)
	}
	secs, err := parseStoryPeriod(period)
	if err != nil {
		t.Fatal(err)
	}
	text, ents, err := storyCaption(caption, true)
	if err != nil {
		t.Fatal(err)
	}
	var viewers []tg.InputUserClass
	for i := range p.users {
		viewers = append(viewers, &tg.InputUser{UserID: int64(i + 1)})
	}
	r := storyRequest{
		peer: &tg.InputPeerSelf{}, caption: text, entities: ents, privacy: p.rules(viewers),
		pinned: keep, noforwards: noforwards, period: secs, randomID: 99,
	}
	media := storyMedia(fileKindVideo, &tg.InputFile{ID: 1, Name: "clip.mp4"}, "clip.mp4", storyVideoMIME,
		videoMeta{Duration: 12.5, Width: 1080, Height: 1920})
	return r.build(media)
}

func TestStoryRequestBuild(t *testing.T) {
	req := buildTestStoryRequest(t, "everyone", true, false, 0, `Hi <a href="https://t.me/x">there</a>`)
	if !req.Pinned || req.Noforwards {
		t.Errorf("pinned = %t, noforwards = %t; want true, false", req.Pinned, req.Noforwards)
	}
	if c, ok := req.GetCaption(); !ok || c != "Hi there" {
		t.Errorf("caption = %q, %t", c, ok)
	}
	ents, ok := req.GetEntities()
	if !ok || len(ents) != 1 {
		t.Fatalf("entities = %v, %t", ents, ok)
	}
	if u, isURL := ents[0].(*tg.MessageEntityTextURL); !isURL || u.URL != "https://t.me/x" || u.Offset != 3 || u.Length != 5 {
		t.Errorf("entity = %#v", ents[0])
	}
	if len(req.PrivacyRules) != 1 {
		t.Fatalf("privacy rules = %v", req.PrivacyRules)
	}
	if _, all := req.PrivacyRules[0].(*tg.InputPrivacyValueAllowAll); !all {
		t.Errorf("privacy rule = %T, want allow all", req.PrivacyRules[0])
	}
	if _, set := req.GetPeriod(); set {
		t.Error("period is set, want it omitted when --period is not given")
	}
	if req.RandomID != 99 {
		t.Errorf("random id = %d", req.RandomID)
	}
	if _, isSelfPeer := req.Peer.(*tg.InputPeerSelf); !isSelfPeer {
		t.Errorf("peer = %T", req.Peer)
	}

	doc, ok := req.Media.(*tg.InputMediaUploadedDocument)
	if !ok {
		t.Fatalf("media = %T, want an uploaded document", req.Media)
	}
	if doc.MimeType != storyVideoMIME {
		t.Errorf("mime = %q", doc.MimeType)
	}
	var video *tg.DocumentAttributeVideo
	for _, a := range doc.Attributes {
		if v, ok := a.(*tg.DocumentAttributeVideo); ok {
			video = v
		}
	}
	if video == nil || !video.SupportsStreaming || video.Duration != 12.5 || video.W != 1080 || video.H != 1920 {
		t.Errorf("video attribute = %#v", video)
	}

	// The request encodes: flags and all, as it will go on the wire.
	var buf bin.Buffer
	if err := req.Encode(&buf); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var decoded tg.StoriesSendStoryRequest
	if err := decoded.Decode(&buf); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !decoded.Pinned || decoded.Caption != "Hi there" || len(decoded.Entities) != 1 || len(decoded.PrivacyRules) != 1 {
		t.Errorf("round trip lost fields: %#v", decoded)
	}
	if _, ok := decoded.GetPeriod(); ok {
		t.Error("period survived the round trip unset")
	}
}

func TestStoryRequestBuildOptions(t *testing.T) {
	req := buildTestStoryRequest(t, "selected:@a,@b", false, true, 12*time.Hour, "")
	if req.Pinned || !req.Noforwards {
		t.Errorf("pinned = %t, noforwards = %t; want false, true", req.Pinned, req.Noforwards)
	}
	if _, ok := req.GetCaption(); ok {
		t.Error("an empty caption is set")
	}
	if _, ok := req.GetEntities(); ok {
		t.Error("entities set without a caption")
	}
	if p, ok := req.GetPeriod(); !ok || p != 43200 {
		t.Errorf("period = %d, %t; want 43200", p, ok)
	}
	rule, ok := req.PrivacyRules[0].(*tg.InputPrivacyValueAllowUsers)
	if !ok || len(rule.Users) != 2 {
		t.Errorf("privacy = %#v", req.PrivacyRules)
	}

	photo := storyMedia(fileKindPhoto, &tg.InputFile{ID: 2}, "p.jpg", imageJPEG, videoMeta{})
	if _, ok := photo.(*tg.InputMediaUploadedPhoto); !ok {
		t.Errorf("photo media = %T", photo)
	}
}

func TestStoryKind(t *testing.T) {
	for _, tc := range []struct{ forced, mime, want string }{
		{"", storyVideoMIME, fileKindVideo},
		{"", imageJPEG, fileKindPhoto},
		{fileKindVideo, "application/octet-stream", fileKindVideo},
		{fileKindPhoto, storyVideoMIME, fileKindPhoto},
	} {
		got, err := storyKind(tc.forced, tc.mime)
		if err != nil || got != tc.want {
			t.Errorf("storyKind(%q, %q) = %q, %v; want %q", tc.forced, tc.mime, got, err, tc.want)
		}
	}
	var usage usageError
	if _, err := storyKind("", "application/pdf"); !errors.As(err, &usage) {
		t.Errorf("pdf: error = %v, want a usage error", err)
	}
}

func TestParseFFprobe(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want videoMeta
	}{
		"plain": {`{"streams":[{"width":1080,"height":1920,"duration":"15.000000"}],"format":{"duration":"15.02"}}`,
			videoMeta{Duration: 15, Width: 1080, Height: 1920}},
		"format duration": {`{"streams":[{"width":720,"height":1280}],"format":{"duration":"9.5"}}`,
			videoMeta{Duration: 9.5, Width: 720, Height: 1280}},
		"side data rotation": {`{"streams":[{"width":1920,"height":1080,"duration":"3","side_data_list":[{"rotation":-90}]}]}`,
			videoMeta{Duration: 3, Width: 1080, Height: 1920}},
		"rotate tag": {`{"streams":[{"width":1920,"height":1080,"duration":"3","tags":{"rotate":"270"}}]}`,
			videoMeta{Duration: 3, Width: 1080, Height: 1920}},
		"upside down": {`{"streams":[{"width":1080,"height":1920,"duration":"3","side_data_list":[{"rotation":180}]}]}`,
			videoMeta{Duration: 3, Width: 1080, Height: 1920}},
	} {
		got, err := parseFFprobe([]byte(tc.json))
		if err != nil || got != tc.want {
			t.Errorf("%s: parseFFprobe = %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
	if _, err := parseFFprobe([]byte(`{"streams":[]}`)); err == nil {
		t.Error("no stream: want an error")
	}
}

func TestStoryIDFromUpdates(t *testing.T) {
	upd := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateStoryID{ID: 5, RandomID: 1},
		&tg.UpdateStoryID{ID: 7, RandomID: 42},
		&tg.UpdateStory{Peer: &tg.PeerUser{UserID: 1}, Story: &tg.StoryItem{ID: 9}},
	}}
	if id, err := storyIDFromUpdates(upd, 42); err != nil || id != 7 {
		t.Errorf("matching random id: %d, %v; want 7", id, err)
	}
	only := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateStory{Peer: &tg.PeerUser{UserID: 1}, Story: &tg.StoryItem{ID: 9}},
	}}
	if id, err := storyIDFromUpdates(only, 42); err != nil || id != 9 {
		t.Errorf("updateStory fallback: %d, %v; want 9", id, err)
	}
	if _, err := storyIDFromUpdates(&tg.Updates{}, 42); err == nil {
		t.Error("no story update: want an error")
	}
}

func TestNewStoryCanSendResult(t *testing.T) {
	res, err := newStoryCanSendResult("me", &tg.StoriesCanSendStoryCount{CountRemains: 3}, nil)
	if err != nil || !res.CanSend || res.CountRemains == nil || *res.CountRemains != 3 {
		t.Errorf("ok: %+v, %v", res, err)
	}
	res, err = newStoryCanSendResult("me", nil, errors.Wrap(tgerr.New(400, "STORIES_TOO_MUCH"), "rpc"))
	if err != nil || res.CanSend || res.Reason != "STORIES_TOO_MUCH" || res.CountRemains != nil {
		t.Errorf("too much: %+v, %v", res, err)
	}
	res, err = newStoryCanSendResult("me", nil, tgerr.New(400, "STORY_SEND_FLOOD_WEEKLY_3600"))
	if err != nil || res.CanSend || res.Reason != "STORY_SEND_FLOOD_WEEKLY" || res.RetryAfter != 3600 {
		t.Errorf("weekly flood: %+v, %v", res, err)
	}
	if _, err := newStoryCanSendResult("me", nil, tgerr.New(400, "PEER_ID_INVALID")); err == nil {
		t.Error("PEER_ID_INVALID: want an error, not a refusal")
	}
	if _, err := newStoryCanSendResult("me", nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: %v", err)
	}
}

// testAppConfig is a help.getAppConfig answer with the story keys Telegram
// documents and an unrelated key.
func testAppConfig() *tg.HelpAppConfig {
	num := func(v float64) tg.JSONValueClass { return &tg.JSONNumber{Value: v} }
	str := func(v string) tg.JSONValueClass { return &tg.JSONString{Value: v} }
	return &tg.HelpAppConfig{Config: &tg.JSONObject{Value: []tg.JSONObjectValue{
		{Key: "stories_posting", Value: str("enabled")},
		{Key: "stories_entities", Value: str("premium")},
		{Key: "story_caption_length_limit_default", Value: num(200)},
		{Key: "story_caption_length_limit_premium", Value: num(2048)},
		{Key: "story_expiring_limit_default", Value: num(3)},
		{Key: "story_expiring_limit_premium", Value: num(100)},
		{Key: "stories_sent_weekly_limit_default", Value: num(7)},
		{Key: "stories_sent_weekly_limit_premium", Value: num(700)},
		{Key: "stories_area_url_max", Value: num(3)},
		{Key: "stories_stealth_past_period", Value: num(300)},
		{Key: "test", Value: &tg.JSONBool{Value: true}},
		{Key: "emojies_send_dice", Value: &tg.JSONArray{Value: []tg.JSONValueClass{str("🎲")}}},
	}}}
}

func TestNewStoryLimits(t *testing.T) {
	cfg, ok := jsonValue(testAppConfig().Config).(map[string]any)
	if !ok {
		t.Fatal("config is not an object")
	}
	if _, ok := cfg["emojies_send_dice"].([]any); !ok {
		t.Errorf("array value = %#v", cfg["emojies_send_dice"])
	}

	free := newStoryLimits(cfg, false)
	if n, ok := free.limit("story_caption_length_limit"); !ok || n != 200 {
		t.Errorf("free caption limit = %d, %t", n, ok)
	}
	if n, _ := free.limit("story_expiring_limit"); n != 3 {
		t.Errorf("free active limit = %d", n)
	}
	if free.EntitiesAllowed == nil || *free.EntitiesAllowed || free.PostingAllowed == nil || !*free.PostingAllowed {
		t.Errorf("free switches: entities %v posting %v", free.EntitiesAllowed, free.PostingAllowed)
	}
	if _, ok := free.Config["test"]; ok {
		t.Error("an unrelated key leaked into the story config")
	}
	if _, ok := free.Config["stories_area_url_max"]; !ok {
		t.Error("a story key without a pair is missing from config")
	}
	if _, ok := free.Limits["stories_area_url_max"]; ok {
		t.Error("an unpaired key is reported as a resolved limit")
	}
	if free.limitKey("story_caption_length_limit") != "story_caption_length_limit_default" {
		t.Errorf("limit key = %s", free.limitKey("story_caption_length_limit"))
	}

	premium := newStoryLimits(cfg, true)
	if n, _ := premium.limit("story_caption_length_limit"); n != 2048 {
		t.Errorf("premium caption limit = %d", n)
	}
	if premium.EntitiesAllowed == nil || !*premium.EntitiesAllowed {
		t.Errorf("premium entities = %v", premium.EntitiesAllowed)
	}
}

func TestCheckStoryCaption(t *testing.T) {
	cfg, _ := jsonValue(testAppConfig().Config).(map[string]any)
	free := newStoryLimits(cfg, false)
	var usage usageError

	if err := checkStoryCaption(strings.Repeat("a", 200), nil, free); err != nil {
		t.Errorf("200 characters: %v", err)
	}
	err := checkStoryCaption(strings.Repeat("a", 201), nil, free)
	if !errors.As(err, &usage) || !strings.Contains(err.Error(), "limit is 200") {
		t.Errorf("201 characters: %v, want a usage error naming the limit", err)
	}
	// An emoji outside the BMP counts as two, as in Telegram's apps.
	if err := checkStoryCaption(strings.Repeat("😀", 101), nil, free); !errors.As(err, &usage) {
		t.Errorf("101 emoji: %v, want a usage error", err)
	}
	_, ents, _ := storyCaption(`<a href="https://example.com">link</a>`, true)
	if err := checkStoryCaption("link", ents, free); !errors.As(err, &usage) || !strings.Contains(err.Error(), "stories_entities=premium") {
		t.Errorf("entities on a free account: %v", err)
	}
	if err := checkStoryCaption("link", ents, newStoryLimits(cfg, true)); err != nil {
		t.Errorf("entities on a premium account: %v", err)
	}
	if err := checkStoryCaption(strings.Repeat("a", 5000), nil, newStoryLimits(map[string]any{}, false)); err != nil {
		t.Errorf("no known limit: %v, want the server to decide", err)
	}
}

func TestFetchStoryLimits(t *testing.T) {
	api := newFuncAPI(t, func(req bin.Encoder) (bin.Encoder, error) {
		switch req.(type) {
		case *tg.HelpGetAppConfigRequest:
			return testAppConfig(), nil
		case *tg.UsersGetUsersRequest:
			return &tg.UserClassVector{Elems: []tg.UserClass{&tg.User{ID: 1, Self: true, Premium: true}}}, nil
		default:
			return nil, errors.Errorf("unexpected request %T", req)
		}
	})
	lim, err := fetchStoryLimits(context.Background(), api)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := output.New(output.JSON, &buf).Emit(lim); err != nil {
		t.Fatal(err)
	}
	var env struct {
		Schema int `json:"schema"`
		Data   struct {
			Premium bool           `json:"premium"`
			Limits  map[string]any `json:"limits"`
			Config  map[string]any `json:"config"`
		} `json:"data"`
	}
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("%v: %s", err, buf.String())
	}
	if env.Schema != 1 || !env.Data.Premium || env.Data.Limits["story_caption_length_limit"] != float64(2048) {
		t.Errorf("unexpected JSON: %s", buf.String())
	}

	buf.Reset()
	if err := output.New(output.Text, &buf).Emit(lim); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"premium: true", "story_caption_length_limit: 2048", "  stories_entities = premium"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("text output missing %q:\n%s", want, buf.String())
		}
	}
}

func TestStoryPostUsageErrors(t *testing.T) {
	dir := t.TempDir()
	pdf := filepath.Join(dir, "doc.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, "p.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no file":        {cmdStory, "post"},
		"missing file":   {cmdStory, "post", filepath.Join(dir, "nope.mp4")},
		"directory":      {cmdStory, "post", dir},
		"bad privacy":    {cmdStory, "post", "--privacy", "friends", png},
		"empty selected": {cmdStory, "post", "--privacy", "selected:", png},
		"bad period":     {cmdStory, "post", "--period", "36h", png},
		"bad type":       {cmdStory, "post", "--type", "audio", png},
		"not media":      {cmdStory, "post", pdf},
		"bad width":      {cmdStory, "post", "--type", "video", "--duration", "3", "--width", "0", "--height", "1920", png},
		"can-send args":  {cmdStory, "can-send", "extra"},
		"limits args":    {cmdStory, "limits", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runCLI(t, args...)
			if code != exitUsage {
				t.Errorf("exit = %d, want %d (stderr: %s)", code, exitUsage, stderr)
			}
		})
	}
}

func TestStoryPostReachesLogin(t *testing.T) {
	// Valid flags and a photo get past validation to the session check: the
	// test config has no login, so the command fails with an auth error
	// before anything is uploaded.
	png := filepath.Join(t.TempDir(), "p.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t, cmdStory, "post", "--keep-on-profile", "--privacy", "selected:@a,@b",
		"--period", "24h", "--noforwards", "--html", "-m", "<b>hi</b>", png)
	if code == exitUsage {
		t.Errorf("valid flags rejected as usage: %s", stderr)
	}
}

func TestProbeVideoWithFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	clip := filepath.Join(t.TempDir(), "-clip.mp4") // a leading "-" must not read as an option
	gen := exec.CommandContext(context.Background(), ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=180x320:rate=10", "-t", "1", "-pix_fmt", "yuv420p", clip)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot make a test clip: %v: %s", err, out)
	}
	meta, err := probeVideo(context.Background(), clip)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Width != 180 || meta.Height != 320 || meta.Duration < 0.9 || meta.Duration > 1.1 {
		t.Errorf("probeVideo = %+v, want 180x320 about 1s", meta)
	}
}

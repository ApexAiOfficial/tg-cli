package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/go-faster/errors"
	"github.com/schollz/progressbar/v3"
	"github.com/spf13/cobra"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/html"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/cli/internal/output"
)

// Story privacy presets accepted by --privacy. "selected:@a,@b" names the
// users who may view the story.
const (
	storyPrivacyEveryone     = "everyone"
	storyPrivacyContacts     = "contacts"
	storyPrivacyCloseFriends = "close-friends"
	storyPrivacySelected     = "selected"
)

// cmdStory is the story command's name.
const cmdStory = "story"

// storyVideoMIME is the MIME type of a video whose type was forced with --type.
const storyVideoMIME = "video/mp4"

// storyPeriods are the story lifetimes Telegram accepts (stories.sendStory
// period). Accounts without Premium may only use 24h, the default.
func storyPeriods() []time.Duration {
	return []time.Duration{6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour}
}

// storyDefaultPeriod is the lifetime of a story sent without a period.
const storyDefaultPeriod = 24 * time.Hour

// storyPrivacy is a parsed --privacy value.
type storyPrivacy struct {
	kind  string   // one of the storyPrivacy* presets
	users []string // with storyPrivacySelected: the peers allowed to view
}

// String renders the privacy as --privacy accepts it.
func (p storyPrivacy) String() string {
	if p.kind == storyPrivacySelected {
		return p.kind + ":" + strings.Join(p.users, ",")
	}
	return p.kind
}

// parseStoryPrivacy parses a --privacy value: everyone, contacts,
// close-friends, or selected:<peer>[,<peer>...].
func parseStoryPrivacy(s string) (storyPrivacy, error) {
	v := strings.TrimSpace(s)
	switch strings.ToLower(v) {
	case storyPrivacyEveryone, "public":
		return storyPrivacy{kind: storyPrivacyEveryone}, nil
	case storyPrivacyContacts:
		return storyPrivacy{kind: storyPrivacyContacts}, nil
	case storyPrivacyCloseFriends, "close_friends", "closefriends":
		return storyPrivacy{kind: storyPrivacyCloseFriends}, nil
	}
	prefix, list, ok := strings.Cut(v, ":")
	if !ok || !strings.EqualFold(prefix, storyPrivacySelected) {
		return storyPrivacy{}, usageError{errors.Errorf(
			"--privacy must be everyone, contacts, close-friends or selected:@a,@b; got %q", s)}
	}
	var users []string
	for _, u := range strings.Split(list, ",") {
		if u = strings.TrimSpace(u); u != "" {
			users = append(users, u)
		}
	}
	if len(users) == 0 {
		return storyPrivacy{}, usageError{errors.New("--privacy selected: needs at least one user, e.g. selected:@alice,@bob")}
	}
	return storyPrivacy{kind: storyPrivacySelected, users: users}, nil
}

// rules builds the story's privacy rules. users are the resolved
// storyPrivacySelected peers, in order.
func (p storyPrivacy) rules(users []tg.InputUserClass) []tg.InputPrivacyRuleClass {
	switch p.kind {
	case storyPrivacyContacts:
		return []tg.InputPrivacyRuleClass{&tg.InputPrivacyValueAllowContacts{}}
	case storyPrivacyCloseFriends:
		return []tg.InputPrivacyRuleClass{&tg.InputPrivacyValueAllowCloseFriends{}}
	case storyPrivacySelected:
		return []tg.InputPrivacyRuleClass{&tg.InputPrivacyValueAllowUsers{Users: users}}
	default:
		return []tg.InputPrivacyRuleClass{&tg.InputPrivacyValueAllowAll{}}
	}
}

// parseStoryPeriod validates a --period value. Zero means "not set": the
// request then carries no period and Telegram applies 24h.
func parseStoryPeriod(d time.Duration) (int, error) {
	if d == 0 {
		return 0, nil
	}
	allowed := make([]string, 0, len(storyPeriods()))
	for _, p := range storyPeriods() {
		if d == p {
			return int(d / time.Second), nil
		}
		allowed = append(allowed, periodLabel(p))
	}
	return 0, usageError{errors.Errorf("--period must be one of %s; got %s", strings.Join(allowed, ", "), periodLabel(d))}
}

// periodLabel renders a story period as "12h" rather than "12h0m0s".
func periodLabel(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int64(d/time.Hour))
	}
	return d.String()
}

// storyCaption parses the caption into text and entities, as `tg send` does.
func storyCaption(text string, useHTML bool) (string, []tg.MessageEntityClass, error) {
	if text == "" {
		return "", nil, nil
	}
	opt := styling.Plain(text)
	if useHTML {
		opt = html.String(nil, text)
	}
	var b entity.Builder
	if err := styling.Perform(&b, opt); err != nil {
		return "", nil, errors.Wrap(err, "parse caption")
	}
	caption, ents := b.Complete()
	return caption, ents, nil
}

// captionLength counts a caption as Telegram's apps do: in UTF-16 code units.
func captionLength(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// checkStoryCaption rejects a caption the account may not post: longer than its
// story caption limit, or formatted when stories_entities forbids it. A limit
// the app config does not state is left to the server.
func checkStoryCaption(caption string, ents []tg.MessageEntityClass, lim storyLimitsResult) error {
	if n, ok := lim.limit("story_caption_length_limit"); ok && captionLength(caption) > n {
		return usageError{errors.Errorf(
			"caption is %d characters; this account's story caption limit is %d (%s)",
			captionLength(caption), n, lim.limitKey("story_caption_length_limit"))}
	}
	if len(ents) > 0 && lim.EntitiesAllowed != nil && !*lim.EntitiesAllowed {
		return usageError{errors.Errorf(
			"this account may not use formatting or links in story captions (stories_entities=%s, premium=%t); "+
				"drop the markup or --html", lim.Entities, lim.Premium)}
	}
	return nil
}

// storyRequest is everything stories.sendStory needs besides the uploaded
// media.
type storyRequest struct {
	peer       tg.InputPeerClass
	caption    string
	entities   []tg.MessageEntityClass
	privacy    []tg.InputPrivacyRuleClass
	pinned     bool
	noforwards bool
	period     int // seconds; 0 leaves it unset (24h)
	randomID   int64
}

// build returns the stories.sendStory request for media.
func (r storyRequest) build(media tg.InputMediaClass) *tg.StoriesSendStoryRequest {
	req := &tg.StoriesSendStoryRequest{
		Pinned:       r.pinned,
		Noforwards:   r.noforwards,
		Peer:         r.peer,
		Media:        media,
		PrivacyRules: r.privacy,
		RandomID:     r.randomID,
	}
	if r.caption != "" {
		req.SetCaption(r.caption)
	}
	if len(r.entities) > 0 {
		req.SetEntities(r.entities)
	}
	if r.period > 0 {
		req.SetPeriod(r.period)
	}
	return req
}

// videoMeta is what DocumentAttributeVideo needs about a video.
type videoMeta struct {
	Duration float64 `json:"duration"` // seconds
	Width    int     `json:"width"`
	Height   int     `json:"height"`
}

// storyMedia builds the story's media: a compressed photo, or a streamable
// video document.
func storyMedia(kind string, file tg.InputFileClass, name, mime string, meta videoMeta) tg.InputMediaClass {
	if kind == fileKindPhoto {
		return &tg.InputMediaUploadedPhoto{File: file}
	}
	return &tg.InputMediaUploadedDocument{
		File:     file,
		MimeType: mime,
		Attributes: []tg.DocumentAttributeClass{
			&tg.DocumentAttributeVideo{
				SupportsStreaming: true,
				Duration:          meta.Duration,
				W:                 meta.Width,
				H:                 meta.Height,
			},
			&tg.DocumentAttributeFilename{FileName: name},
		},
	}
}

// storyKind picks photo or video from --type, else from the file's MIME type.
func storyKind(forced, mime string) (string, error) {
	if forced != "" {
		return forced, nil
	}
	switch {
	case strings.HasPrefix(mime, "video/"):
		return fileKindVideo, nil
	case strings.HasPrefix(mime, "image/"):
		return fileKindPhoto, nil
	default:
		return "", usageError{errors.Errorf("a story must be a photo or a video, got %s (force one with --type)", mime)}
	}
}

// storyIDFromUpdates returns the id of the story stories.sendStory created:
// the updateStoryID carrying our random id, else the story of an updateStory.
func storyIDFromUpdates(upd tg.UpdatesClass, randomID int64) (int, error) {
	var updates []tg.UpdateClass
	switch u := upd.(type) {
	case *tg.Updates:
		updates = u.Updates
	case *tg.UpdatesCombined:
		updates = u.Updates
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{u.Update}
	}
	for _, x := range updates {
		if v, ok := x.(*tg.UpdateStoryID); ok && v.RandomID == randomID {
			return v.ID, nil
		}
	}
	for _, x := range updates {
		if v, ok := x.(*tg.UpdateStory); ok {
			return v.Story.GetID(), nil
		}
	}
	return 0, errors.Errorf("stories.sendStory: no story id in the response (%T)", upd)
}

// storyPostFlags are the parsed flag values of `tg story post`.
type storyPostFlags struct {
	peer       string
	caption    string
	html       bool
	keep       bool
	privacy    string
	period     time.Duration
	noforwards bool
	kind       *enumValue
	duration   float64
	width      int
	height     int
	threads    int
}

// storyPostResult is the result of `tg story post`.
type storyPostResult struct {
	Peer    string     `json:"peer"`
	StoryID int        `json:"story_id"`
	Kind    string     `json:"kind"`
	Pinned  bool       `json:"pinned"`
	Privacy string     `json:"privacy"`
	Period  int        `json:"period,omitempty"` // seconds, when --period was set
	Video   *videoMeta `json:"video,omitempty"`
}

// MarshalText renders a one-line acknowledgement.
func (r storyPostResult) MarshalText(w io.Writer) error {
	where := "for 24h"
	if r.Period > 0 {
		where = "for " + periodLabel(time.Duration(r.Period)*time.Second)
	}
	if r.Pinned {
		where += ", then kept on the profile"
	}
	media := r.Kind
	if r.Video != nil {
		media = fmt.Sprintf("%s %dx%d %.1fs", r.Kind, r.Video.Width, r.Video.Height, r.Video.Duration)
	}
	_, err := fmt.Fprintf(w, "posted story #%d to %s (%s), visible to %s %s\n", r.StoryID, r.Peer, media, r.Privacy, where)
	return err
}

// storyTarget resolves the story's peer: the account itself, or a channel it
// may post to. Channel stories are public, so other privacy is refused.
func storyTarget(ctx context.Context, m *peerManager, arg string, privacy storyPrivacy) (tg.InputPeerClass, bool, error) {
	if isSelf(arg) {
		return &tg.InputPeerSelf{}, true, nil
	}
	p, err := resolveManagedPeer(ctx, m, arg)
	if err != nil {
		return nil, false, errors.Wrapf(err, "resolve peer %q", arg)
	}
	switch v := p.(type) {
	case peers.User:
		if v.Raw().Self {
			return &tg.InputPeerSelf{}, true, nil
		}
	case peers.Channel:
		if privacy.kind != storyPrivacyEveryone {
			return nil, false, usageError{errors.New("channel stories are public: --privacy must be everyone")}
		}
		return p.InputPeer(), false, nil
	}
	return nil, false, usageError{errors.Errorf("stories go to your own profile (me) or a channel; %q is neither", arg)}
}

// resolveStoryViewers resolves the users of a selected:... privacy.
func resolveStoryViewers(ctx context.Context, m *peerManager, privacy storyPrivacy) ([]tg.InputUserClass, error) {
	users := make([]tg.InputUserClass, 0, len(privacy.users))
	for _, arg := range privacy.users {
		p, err := resolveManagedPeer(ctx, m, arg)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve viewer %q", arg)
		}
		u, ok := p.(peers.User)
		if !ok {
			return nil, usageError{errors.Errorf("--privacy selected: %q is not a user", arg)}
		}
		users = append(users, u.InputUser())
	}
	return users, nil
}

// storyFile is a local file checked before connecting.
type storyFile struct {
	path string
	name string
	size int64
	mime string
	kind string
	meta videoMeta
}

// openStoryFile checks the file and reads what the story needs about it, so a
// bad file fails before connecting.
func openStoryFile(ctx context.Context, path string, sf *storyPostFlags, flags interface{ Changed(string) bool }) (storyFile, error) {
	f, err := os.Open(filepath.Clean(path)) // #nosec G304 // the user names the file to post
	if err != nil {
		return storyFile{}, usageError{errors.Wrap(err, cmdStory)}
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return storyFile{}, errors.Wrap(err, "stat")
	}
	if info.IsDir() {
		return storyFile{}, usageError{errors.Errorf("%s is a directory: a story is one photo or video", path)}
	}
	m, err := detectMIME(f)
	if err != nil {
		return storyFile{}, err
	}
	kind, err := storyKind(sf.kind.value, m.String())
	if err != nil {
		return storyFile{}, err
	}
	out := storyFile{path: path, name: filepath.Base(path), size: info.Size(), mime: m.String(), kind: kind}
	if kind == fileKindVideo {
		if !strings.HasPrefix(out.mime, "video/") {
			out.mime = storyVideoMIME
		}
		if out.meta, err = videoMetaFor(ctx, path, sf, flags); err != nil {
			return storyFile{}, err
		}
	}
	return out, nil
}

// videoMetaFor reads a video's duration and size with ffprobe; --duration,
// --width and --height override what it finds, and with all three ffprobe is
// not needed.
func videoMetaFor(ctx context.Context, path string, sf *storyPostFlags, flags interface{ Changed(string) bool }) (videoMeta, error) {
	var meta videoMeta
	all := flags.Changed("duration") && flags.Changed("width") && flags.Changed("height")
	if !all {
		probed, err := probeVideo(ctx, path)
		if err != nil {
			return videoMeta{}, err
		}
		meta = probed
	}
	if flags.Changed("duration") {
		meta.Duration = sf.duration
	}
	if flags.Changed("width") {
		meta.Width = sf.width
	}
	if flags.Changed("height") {
		meta.Height = sf.height
	}
	if meta.Duration <= 0 || meta.Width <= 0 || meta.Height <= 0 {
		return videoMeta{}, usageError{errors.Errorf(
			"video duration and size must be positive (got %.2fs %dx%d); set --duration, --width and --height",
			meta.Duration, meta.Width, meta.Height)}
	}
	return meta, nil
}

// postStory uploads the file and sends it as a story, after checking that the
// account may post one and that the caption fits.
func (a *app) postStory(ctx context.Context, api *tg.Client, sf *storyPostFlags, privacy storyPrivacy, file storyFile) error {
	m, err := a.manager(api)
	if err != nil {
		return err
	}
	peer, self, err := storyTarget(ctx, m, sf.peer, privacy)
	if err != nil {
		return err
	}
	var viewers []tg.InputUserClass
	if privacy.kind == storyPrivacySelected {
		if viewers, err = resolveStoryViewers(ctx, m, privacy); err != nil {
			return err
		}
	}
	if _, err := api.StoriesCanSendStory(ctx, peer); err != nil {
		return errors.Wrap(err, "stories.canSendStory")
	}
	period, _ := parseStoryPeriod(sf.period)
	caption, ents, err := storyCaption(sf.caption, sf.html)
	if err != nil {
		return usageError{err}
	}
	if self && (caption != "" || period > 0) {
		lim, err := fetchStoryLimits(ctx, api)
		if err != nil {
			return err
		}
		if err := checkStoryCaption(caption, ents, lim); err != nil {
			return err
		}
		if period > 0 && period != int(storyDefaultPeriod/time.Second) && !lim.Premium {
			return usageError{errors.Errorf("--period %s needs Telegram Premium; this account may only post 24h stories",
				periodLabel(sf.period))}
		}
	}

	input, err := a.uploadStoryFile(ctx, api, sf.threads, file)
	if err != nil {
		return err
	}
	randomID, err := crypto.RandInt64(rand.Reader)
	if err != nil {
		return errors.Wrap(err, "random id")
	}
	r := storyRequest{
		peer: peer, caption: caption, entities: ents, privacy: privacy.rules(viewers),
		pinned: sf.keep, noforwards: sf.noforwards, period: period, randomID: randomID,
	}
	upd, err := api.StoriesSendStory(ctx, r.build(storyMedia(file.kind, input, file.name, file.mime, file.meta)))
	if err != nil {
		if tgerr.Is(err, "MEDIA_CAPTION_TOO_LONG") {
			return errors.Wrap(err, "stories.sendStory: the caption is longer than this account may post (see `tg story limits`)")
		}
		return errors.Wrap(err, "stories.sendStory")
	}
	id, err := storyIDFromUpdates(upd, randomID)
	if err != nil {
		return err
	}
	res := storyPostResult{
		Peer: sf.peer, StoryID: id, Kind: file.kind, Pinned: sf.keep, Privacy: privacy.String(), Period: period,
	}
	if file.kind == fileKindVideo {
		meta := file.meta
		res.Video = &meta
	}
	return a.printer.Emit(res)
}

// uploadStoryFile uploads the story's file, drawing a progress bar on stderr in
// text mode.
func (a *app) uploadStoryFile(ctx context.Context, api *tg.Client, threads int, file storyFile) (tg.InputFileClass, error) {
	f, err := os.Open(filepath.Clean(file.path)) // #nosec G304 // the user names the file to post
	if err != nil {
		return nil, errors.Wrapf(err, "open %q", file.path)
	}
	defer func() { _ = f.Close() }()
	var reader io.Reader = f
	if a.printer.Format() != output.JSON {
		reader = io.TeeReader(f, progressbar.DefaultBytes(file.size, "upload "+file.name))
	}
	upld := uploader.NewUploader(api).WithThreads(threads).WithPartSize(uploader.MaximumPartSize)
	input, err := upld.Upload(ctx, uploader.NewUpload(file.name, reader, file.size))
	if err != nil {
		return nil, errors.Wrapf(err, "upload %q", file.path)
	}
	return input, nil
}

// storyPeerCompletion completes a story --peer flag with the self aliases,
// whatever positional arguments are already given.
func storyPeerCompletion(cmd *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return peerArgCompletion(cmd, nil, toComplete)
}

func (a *app) newStoryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     cmdStory,
		Aliases: []string{"stories"},
		Short:   "Post and delete stories, and check story limits",
		GroupID: groupProfile,
		Long: `Post a photo or video as a story on your profile (or a channel you
administer), check whether the account may post one now, and read the
story limits Telegram sets for it.`,
	}
	cmd.AddCommand(a.newStoryPostCmd(), a.newStoryCanSendCmd(), a.newStoryLimitsCmd(), a.newStoryDeleteCmd())
	return cmd
}

func (a *app) newStoryPostCmd() *cobra.Command {
	sf := &storyPostFlags{kind: newEnumValue("", fileKindPhoto, fileKindVideo)}

	cmd := &cobra.Command{
		Use:   "post [flags] <file>",
		Short: "Post a photo or video as a story",
		Long: `Upload a photo or video and post it as a story. With no --peer it goes to
your own profile; --peer can also name a channel you may post stories to.

A video is sent as a streamable video document; its duration, width and height
are read with ffprobe unless --duration, --width and --height are all given
(each one overrides what ffprobe found). Stories are vertical: 9:16, for
example 1080x1920. A photo is sent compressed, as Telegram's apps do.

The story is visible to --privacy for 24 hours (--period changes that, on
Premium accounts only), then moves to the archive, or with --keep-on-profile
stays on the profile. Before uploading, tg checks with Telegram that the account
may post a story now and, for your own profile, that the caption fits the
account's limit and formatting is allowed (see ` + "`tg story limits`" + `).`,
		Example: `  # A 9:16 video on your profile, visible to everyone, kept on the profile
  tg story post ./reel.mp4 --keep-on-profile --privacy everyone --caption "New this week"

  # Only for contacts, no forwards or screenshots
  tg story post ./photo.jpg --privacy contacts --noforwards

  # Only for two people, with a formatted caption
  tg story post ./clip.mp4 --privacy selected:@alice,@bob --html -m '<b>Hi</b> both'

  # To a channel you administer
  tg story post ./clip.mp4 --peer @mychannel -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			privacy, err := parseStoryPrivacy(sf.privacy)
			if err != nil {
				return err
			}
			if _, err := parseStoryPeriod(sf.period); err != nil {
				return err
			}
			if _, _, err := storyCaption(sf.caption, sf.html); err != nil {
				return usageError{err}
			}
			file, err := openStoryFile(cmd.Context(), args[0], sf, cmd.Flags())
			if err != nil {
				return err
			}
			return a.run(cmd.Context(), runParams{auth: authUser}, func(ctx context.Context, api *tg.Client) error {
				return a.postStory(ctx, api, sf, privacy, file)
			})
		},
	}

	fs := cmd.Flags()
	fs.StringVarP(&sf.peer, "peer", "p", peerMe, "where to post: me (your profile) or a channel you administer")
	fs.StringVarP(&sf.caption, "caption", "m", "", "story caption")
	fs.BoolVar(&sf.html, "html", false, "parse the caption as HTML (links, bold, ...), as send --html does")
	fs.BoolVar(&sf.keep, "keep-on-profile", false, "keep the story on the profile after it expires (otherwise only the archive)")
	fs.StringVar(&sf.privacy, "privacy", storyPrivacyEveryone, "who can view: everyone, contacts, close-friends or selected:@a,@b")
	fs.DurationVar(&sf.period, "period", 0, "how long the story is active: 6h, 12h, 24h or 48h (other than 24h needs Premium; default 24h)")
	fs.BoolVar(&sf.noforwards, "noforwards", false, "forbid forwarding, screenshots and downloads of the story")
	fs.Var(sf.kind, "type", "photo or video (default: detect from the file's MIME type)")
	fs.Float64Var(&sf.duration, "duration", 0, "video duration in seconds (default: from ffprobe)")
	fs.IntVar(&sf.width, "width", 0, "video width in pixels (default: from ffprobe)")
	fs.IntVar(&sf.height, "height", 0, "video height in pixels (default: from ffprobe)")
	fs.IntVarP(&sf.threads, "threads", "j", 1, "upload concurrency")

	_ = cmd.RegisterFlagCompletionFunc("peer", storyPeerCompletion)
	registerEnumCompletion(cmd, "type", []string{fileKindPhoto, fileKindVideo})
	_ = cmd.RegisterFlagCompletionFunc("privacy", cobra.FixedCompletions(
		[]string{storyPrivacyEveryone, storyPrivacyContacts, storyPrivacyCloseFriends, storyPrivacySelected + ":"},
		cobra.ShellCompDirectiveNoFileComp|cobra.ShellCompDirectiveNoSpace))
	_ = cmd.RegisterFlagCompletionFunc("period", cobra.FixedCompletions(
		[]string{"6h", "12h", "24h", "48h"}, cobra.ShellCompDirectiveNoFileComp))

	return cmd
}

// storyCanSendResult is the result of `tg story can-send`.
type storyCanSendResult struct {
	Peer    string `json:"peer"`
	CanSend bool   `json:"can_send"`
	// CountRemains is how many more stories may be active at once (the
	// remaining story_expiring_limit slots), when Telegram reports it.
	CountRemains *int `json:"count_remains,omitempty"`
	// Reason is Telegram's error type when posting is not allowed, e.g.
	// STORIES_TOO_MUCH or STORY_SEND_FLOOD_WEEKLY.
	Reason string `json:"reason,omitempty"`
	// RetryAfter is the wait in seconds a STORY_SEND_FLOOD_* reason carries.
	RetryAfter int `json:"retry_after,omitempty"`
}

// MarshalText renders the answer on one line.
func (r storyCanSendResult) MarshalText(w io.Writer) error {
	var err error
	switch {
	case r.CanSend && r.CountRemains != nil:
		_, err = fmt.Fprintf(w, "can post a story to %s (%d active story slots left)\n", r.Peer, *r.CountRemains)
	case r.CanSend:
		_, err = fmt.Fprintf(w, "can post a story to %s\n", r.Peer)
	case r.RetryAfter > 0:
		_, err = fmt.Fprintf(w, "cannot post a story to %s: %s (retry in %s)\n",
			r.Peer, r.Reason, time.Duration(r.RetryAfter)*time.Second)
	default:
		_, err = fmt.Fprintf(w, "cannot post a story to %s: %s\n", r.Peer, r.Reason)
	}
	return err
}

// storyRefusals are the stories.canSendStory errors that answer "no" rather
// than signal a failure.
func storyRefusals() []string {
	return []string{
		"STORIES_TOO_MUCH", "PREMIUM_ACCOUNT_REQUIRED", "BOOSTS_REQUIRED", "CHAT_ADMIN_REQUIRED",
		"STORY_SEND_FLOOD_WEEKLY", "STORY_SEND_FLOOD_MONTHLY",
	}
}

// newStoryCanSendResult turns stories.canSendStory's answer into a result. An
// error that is a refusal becomes can_send=false; any other error is returned.
func newStoryCanSendResult(peer string, count *tg.StoriesCanSendStoryCount, err error) (storyCanSendResult, error) {
	res := storyCanSendResult{Peer: peer}
	if err != nil {
		rpcErr, ok := tgerr.As(err)
		if !ok || !tgerr.Is(err, storyRefusals()...) {
			return storyCanSendResult{}, errors.Wrap(err, "stories.canSendStory")
		}
		res.Reason = rpcErr.Type
		if strings.HasPrefix(rpcErr.Type, "STORY_SEND_FLOOD_") {
			res.RetryAfter = rpcErr.Argument
		}
		return res, nil
	}
	res.CanSend = true
	if count != nil {
		n := count.CountRemains
		res.CountRemains = &n
	}
	return res, nil
}

func (a *app) newStoryCanSendCmd() *cobra.Command {
	var peer string

	cmd := &cobra.Command{
		Use:   "can-send",
		Short: "Check whether the account may post a story now",
		Long: `Ask Telegram whether a story can be posted to --peer now (stories.canSendStory).
Nothing is posted. A refusal (too many active stories, a weekly or monthly
limit, Premium or boosts required) is reported as can_send=false with the
reason, and exits 0; other errors fail as usual.`,
		Example: `  tg story can-send
  tg story can-send --peer @mychannel -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.run(cmd.Context(), runParams{auth: authUser}, func(ctx context.Context, api *tg.Client) error {
				m, err := a.manager(api)
				if err != nil {
					return err
				}
				input, err := resolvePeer(ctx, m, peer)
				if err != nil {
					return err
				}
				count, err := api.StoriesCanSendStory(ctx, input)
				res, err := newStoryCanSendResult(peer, count, err)
				if err != nil {
					return err
				}
				return a.printer.Emit(res)
			})
		},
	}

	cmd.Flags().StringVarP(&peer, "peer", "p", peerMe, "me (your profile) or a channel")
	_ = cmd.RegisterFlagCompletionFunc("peer", storyPeerCompletion)
	return cmd
}

// storyLimitsResult is the result of `tg story limits`: the story keys of the
// app config, and the values that apply to this account.
type storyLimitsResult struct {
	Premium bool `json:"premium"`
	// Posting is stories_posting: enabled, premium or disabled.
	Posting        string `json:"posting,omitempty"`
	PostingAllowed *bool  `json:"posting_allowed,omitempty"`
	// Entities is stories_entities: whether captions may carry formatting and
	// links (enabled, premium or disabled).
	Entities        string `json:"entities,omitempty"`
	EntitiesAllowed *bool  `json:"entities_allowed,omitempty"`
	// Limits holds, for each <key>_default / <key>_premium pair, the value for
	// this account under <key>, e.g. "story_caption_length_limit".
	Limits map[string]any `json:"limits"`
	// Config is every app config key about stories, as Telegram sent it.
	Config map[string]any `json:"config"`
}

// limit returns an integer limit that applies to this account.
func (r storyLimitsResult) limit(key string) (int, bool) {
	v, ok := r.Limits[key].(float64)
	if !ok || v <= 0 {
		return 0, false
	}
	return int(v), true
}

// limitKey names the app config key a limit came from.
func (r storyLimitsResult) limitKey(key string) string {
	if r.Premium {
		if _, ok := r.Config[key+"_premium"]; ok {
			return key + "_premium"
		}
	}
	return key + "_default"
}

// MarshalText renders the account's values, then the raw config keys.
func (r storyLimitsResult) MarshalText(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "premium: %t\n", r.Premium)
	if r.Posting != "" {
		fmt.Fprintf(&b, "posting: %s%s\n", r.Posting, allowedSuffix(r.PostingAllowed))
	}
	if r.Entities != "" {
		fmt.Fprintf(&b, "caption formatting and links: %s%s\n", r.Entities, allowedSuffix(r.EntitiesAllowed))
	}
	for _, k := range sortedKeys(r.Limits) {
		fmt.Fprintf(&b, "%s: %v\n", k, r.Limits[k])
	}
	b.WriteString("config:\n")
	for _, k := range sortedKeys(r.Config) {
		fmt.Fprintf(&b, "  %s = %v\n", k, r.Config[k])
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func allowedSuffix(allowed *bool) string {
	switch {
	case allowed == nil:
		return ""
	case *allowed:
		return " (allowed for this account)"
	default:
		return " (not allowed for this account)"
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// featureAllowed reads an enabled/premium/disabled app config switch for an
// account; nil when the value is unknown.
func featureAllowed(v string, premium bool) *bool {
	var allowed bool
	switch v {
	case "enabled":
		allowed = true
	case "premium":
		allowed = premium
	case "disabled":
		allowed = false
	default:
		return nil
	}
	return &allowed
}

// isStoryConfigKey reports whether an app config key is about stories.
func isStoryConfigKey(k string) bool {
	return strings.HasPrefix(k, "story_") || strings.HasPrefix(k, "stories_")
}

// newStoryLimits picks the story keys out of the app config and resolves each
// _default/_premium pair for the account.
func newStoryLimits(cfg map[string]any, premium bool) storyLimitsResult {
	res := storyLimitsResult{Premium: premium, Limits: map[string]any{}, Config: map[string]any{}}
	for k, v := range cfg {
		if isStoryConfigKey(k) {
			res.Config[k] = v
		}
	}
	for k, v := range res.Config {
		base, ok := strings.CutSuffix(k, "_default")
		if !ok {
			continue
		}
		res.Limits[base] = v
		if pv, ok := res.Config[base+"_premium"]; ok && premium {
			res.Limits[base] = pv
		}
	}
	if s, ok := res.Config["stories_posting"].(string); ok {
		res.Posting, res.PostingAllowed = s, featureAllowed(s, premium)
	}
	if s, ok := res.Config["stories_entities"].(string); ok {
		res.Entities, res.EntitiesAllowed = s, featureAllowed(s, premium)
	}
	return res
}

// jsonValue converts a TL JSON value into the equivalent Go value (as
// encoding/json would decode it).
func jsonValue(v tg.JSONValueClass) any {
	switch x := v.(type) {
	case *tg.JSONBool:
		return x.Value
	case *tg.JSONNumber:
		return x.Value
	case *tg.JSONString:
		return x.Value
	case *tg.JSONArray:
		out := make([]any, 0, len(x.Value))
		for _, e := range x.Value {
			out = append(out, jsonValue(e))
		}
		return out
	case *tg.JSONObject:
		out := make(map[string]any, len(x.Value))
		for _, kv := range x.Value {
			out[kv.Key] = jsonValue(kv.Value)
		}
		return out
	default: // *tg.JSONNull
		return nil
	}
}

// fetchAppConfig returns the client configuration (help.getAppConfig).
func fetchAppConfig(ctx context.Context, api *tg.Client) (map[string]any, error) {
	res, err := api.HelpGetAppConfig(ctx, 0)
	if err != nil {
		return nil, errors.Wrap(err, "help.getAppConfig")
	}
	cfg, ok := res.(*tg.HelpAppConfig)
	if !ok {
		return nil, errors.Errorf("help.getAppConfig: unexpected %T", res)
	}
	m, ok := jsonValue(cfg.Config).(map[string]any)
	if !ok {
		return nil, errors.Errorf("help.getAppConfig: config is %T, not an object", cfg.Config)
	}
	return m, nil
}

// fetchStoryLimits reads the app config and whether the account is Premium.
func fetchStoryLimits(ctx context.Context, api *tg.Client) (storyLimitsResult, error) {
	cfg, err := fetchAppConfig(ctx, api)
	if err != nil {
		return storyLimitsResult{}, err
	}
	self, err := fetchSelf(ctx, api)
	if err != nil {
		return storyLimitsResult{}, err
	}
	return newStoryLimits(cfg, self.Premium), nil
}

func (a *app) newStoryLimitsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "limits",
		Short: "Show the story limits that apply to this account",
		Long: `Read Telegram's client configuration (help.getAppConfig) and show its story
keys: who may post stories (stories_posting), whether captions may carry
formatting and links (stories_entities), and each limit's default and Premium
value, resolved for this account (Premium or not) under "limits": the caption
length, active stories (story_expiring_limit), and stories sent per week and
month. Read-only.`,
		Example: `  tg story limits
  tg story limits -o json | jq .data.limits`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.run(cmd.Context(), runParams{auth: authUser}, func(ctx context.Context, api *tg.Client) error {
				lim, err := fetchStoryLimits(ctx, api)
				if err != nil {
					return err
				}
				return a.printer.Emit(lim)
			})
		},
	}
	return cmd
}

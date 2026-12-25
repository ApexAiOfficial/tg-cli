---
name: tg
description: Drive a Telegram account from the shell with the `tg` CLI — send/read/search messages, manage chats, contacts, groups and channels, upload/download media, post stories, stream messages in real time, and test Telegram bots end to end (commands, inline buttons, deep links, multi-step conversations, media). Use whenever the user asks to do something on Telegram (message someone, check chats, download a file, watch for messages) or to test, exercise or verify a Telegram bot from this machine.
---

# tg — Telegram from the command line

`tg` is a single static Go binary (this repo: `gotd/cli`, built on `gotd/td`) for
driving a Telegram **personal account** or a **bot** non-interactively. It is
designed for agents: structured JSON output, stable peer syntax, explicit safety
gates.

## Before anything: check it's set up

`tg` needs a one-time config + login. Verify first, and stop to ask the user if
not authenticated — login is interactive and must be done by a human.

If the user's instructions (CLAUDE.md, memory) name a config path or account
label, pass them on **every** call (`-c <path> -a <label>`) and never run
`tg init` or `tg login` yourself in that setup: a missing `-c` only means the
default config is absent, not that tg is unconfigured.

```bash
tg whoami -o json   # authenticated → {"schema":1,"data":{...}}; else errors
tg doctor -o json   # when anything fails: checks config, credentials, session,
                    # peer cache, connection and login, each with a fix hint
```

If it errors with "no config … run `tg init` first" or a not-authorized error:

```bash
tg init             # writes ~/.config/gotd/gotd.cli.yaml (release binaries embed app creds)
tg login            # QR by default: the USER scans from Settings → Devices
```

Release binaries embed app credentials; source builds need them supplied
(`tg init --app-id … --app-hash …`, from https://my.telegram.org). If `tg init`
errors with "no app credentials", that's the cause — ask the user.

Do not run `tg login` autonomously expecting it to succeed headless — QR/phone
login needs the user. `tg init` is safe to run yourself.

## Golden rules for agent use

- **Always pass `-o json`** (`--output json`) for anything you need to parse. It
  emits `{"schema":1,"data":…}` on **stdout**; logs/prompts/progress go to
  **stderr**. Pipe stdout to `jq`.
- **Peers** (`--peer`/`<peer>`) accept: `me` or `self` (Saved Messages),
  `@username`, a phone number, or a `t.me/…` link. Resolved access-hashes are
  cached locally, so reuse the same form.
- **Destructive commands require `--yes`**: `delete`, `delete-history`,
  `unpin-all`, and similar. Never add `--yes` without the user asking for the
  destructive action — confirm intent first.
- **Read before write.** Prefer `history`/`search`/`chats list` to understand
  state before sending, deleting, or editing.
- **Bound every call** with `--timeout 60s` (exit code 6 when it fires) so a
  network stall never hangs the session.
- **Branch on exit codes**, not error text: 0 ok, 2 usage, 3 auth (the user must
  `tg login`), 4 not found (peer/message/button), 5 flood wait, 6 timeout,
  7 other Telegram error, 130/143 interrupted (SIGINT/SIGTERM). With `-o json` a failure also prints
  `{"schema":1,"error":{"code":…,"exit":…,"message":…,"retry_after":…}}` on stdout.

## Common recipes

Note the shapes: `send`/`upload` take the peer via the `--peer` flag (default
self); most others take `<peer>` (and a `<message-id>`) as **positional** args.

```bash
# Message yourself (Saved Messages) and a peer
tg send "note to self"
tg send --peer @durov "hello"

# List chats, extract usernames
tg chats list -o json | jq -r '.data.chats[].peer.username // empty'

# Read recent history / search (peer is positional)
tg history @gotd_test --limit 20 -o json
tg search @gotd_test "invoice" -o json     # within a chat
tg search --global "invoice" -o json       # across all chats

# Reply / edit / react: <peer> <message-id> [text|emoji], ids come from history
tg reply @x 12345 "on it"
tg edit  @x 12345 "fixed typo"
tg react @x 12345 👍

# Media (upload uses --peer; download is positional + --out)
tg upload --peer me ./report.pdf
tg upload --peer me ./clip.mp4 --type video
tg download @x 12345 --out ./downloads/

# Formatting and link previews: a hidden link (the visible text differs from
# its target) and a large preview of a page chosen with --preview-url, shown
# above the text; the preview falls back to none if Telegram cannot build it
tg send --peer @x --html --preview-url https://example.com --large-preview --preview-above \
  '<b>New</b>: try <a href="https://t.me/mybot?start=src1">@mybot</a>'
tg send --peer @x --html --nowebpage --schedule 3h --stdin < post.html   # scheduled, no preview
# editing such a post: repeat the preview flags, or a plain edit moves or replaces its card
tg edit @x 12345 --html --stdin --preview-url https://example.com --large-preview --preview-above < post.html

# Realtime
tg watch @x -o json                 # stream new messages as JSON lines (long-running)
tg wait  @x --timeout 30s -o json   # block for the next message, then exit

# Triage
tg read @x                          # mark read
tg mute @x
tg archive @x
```

Destructive (only when the user explicitly asks):

```bash
tg delete @x 12345 --yes            # <peer> <message-id>...
tg delete-history @x --yes
```

## Testing bots

`tg` acts as a real user, so it drives any bot end to end. The loop is: act,
collect the response, assert, repeat.

```bash
# 1. Discover what the bot offers: descriptions, command menu, menu button
tg bot-info @mybot -o json

# 2. Act and collect the response in one call. tg listens before sending, so a
#    fast reply is never missed. It stops when the bot has been quiet for
#    --settle (default 2s; longer while it shows "typing…"), after --replies N
#    messages, or when --wait runs out.
tg send --peer @mybot /start --wait 30s -o json
tg start-bot @mybot ref_42 --wait 20s -o json      # deep link t.me/mybot?start=ref_42

# 3. Inspect the keyboard of the last reply
tg send --peer @mybot /menu --wait 20s -o json | jq '.data.replies[-1].reply_markup'

# 4. Press buttons (the newest message with buttons unless a message id is given)
tg click @mybot --text "Settings" --wait 15s -o json   # callback: .data.answer + edits
tg click @mybot 4242 --data "page:2" --wait 15s -o json
tg click @mybot --row 2 --col 1 --wait 15s             # reply keyboard: sends its label

# 4b. A "create a bot" button (Bot API request_managed_bot) creates the bot,
#     managed by the asking bot, and shares it; the token is never printed
tg click @managerbot --text "Create my store bot" --bot-username MyShop_bot --wait 20s -o json

# 5. Multi-step flows: chain calls; answer a prompt by replying to it if needed
tg reply @mybot 4250 "Berlin" --wait 20s -o json

# 6. Media handling
tg upload --peer @mybot ./sample.pdf --wait 30s -o json
tg download @mybot 4260 --out ./evidence/

# Secrets (codes, keys) go through stdin, never argv
printf '%s' "$CODE" | tg send --peer @mybot --stdin --wait 20s -o json

# Replies to a message sent earlier, without waiting again
tg history @mybot --after 4242 -o json
tg webapp @mybot --out session.json -o json            # open its Mini App as this account: Telegram signs real launch data
tg webapp @mybot --text "Open store" --out session.json  # or a web app button; --url, --main and --start-param too
tg invoice 'https://t.me/$AbCdEf123' -o json          # an invoice link's payment form (title, bot, prices); pays nothing
tg invoice @mybot 4270 -o json                          # or an invoice message: the chat and the message id
```

Result shapes (`.data`):

- `send`/`reply`/`start-bot`: `message_id`; `upload`: `files[]`. With `--wait`
  also `replies` (bot messages ordered after your action, in their latest
  version), `edits` (other messages the bot edited, e.g. the one whose button
  you pressed), `linked` (ids Telegram ties to your action: a `reply_to` your
  message or an edit of the pressed message), `earlier` (bot messages sent
  before your action, e.g. a late answer to the previous step: not responses)
  and `timed_out` (true when `--wait` ran out before the bot settled).
  `replies` is always a list; `edits`, `linked`, `earlier` and `timed_out`
  are omitted when empty or false, so read them with a default
  (`jq '.data.linked // []'`, Python `.get("linked") or []`).
- `webapp`: launch data is a credential for that Mini App, so keep it in the owner-only `--out` file. Use `init_data` as `Authorization: tma <init_data>` for the app's API, or load `url` from the file in a browser. Fields: `url` (the page), `source`, `signed`, `user_id`, `auth_date`, `query_id`, `out_file`. `signed_url` and `init_data` appear only with `--reveal`.
- `invoice`: `kind` (`stars`, `payment` or `star_gift`), `form_id`, `bot`, `title`, `description`, `currency`, `prices[]` (`label`, `amount`), `total`; plus `slug`, or `peer` and `message_id`. Amounts are in the currency's smallest unit (whole Stars for XTR). It only reads the form: `tg` has no command that pays.
- `click`: `button` (`type`, `text`, `data`, `url`), `row`, `col`, `answer`
  (`answered`, `message`, `alert`, `url`: the toast/alert; `answered: false`
  means the bot did not answer the callback in time), plus `replies`/`edits`.
- Every message: `id`, `out`, `text`, `entities[]` (`type`, `text`, `url`),
  `reply_markup` (`type`: inline/keyboard/remove/force_reply, `rows[][]`),
  `file` (`kind`: photo/video/voice/audio/sticker/animation/file, `name`,
  `mime`, `size`), `edit_date`, `reply_to`.

What to assert: reply text and formatting, the buttons offered, callback
answers, which message was edited, media kind/size — and that nothing arrives
when nothing should (`timed_out: true` with empty `replies`). Treat `linked` as
proof a message answers your action; anything else in `replies` is what the bot
did right after it, which is the response unless the bot also sends unprompted
messages. Drive one conversation per bot at a time: two parallel flows with the
same bot from one account cannot be told apart. A non-empty `earlier` means the
bot is still answering a previous step: slow it down. Set `--wait` a
little above the bot's worst-case latency; use `--replies N` when the count is
known. Bots and Telegram rate-limit: pace bursts, don't loop the same command,
and prefer one `--wait` call over polling `history`. On exit code 5, wait
`.error.retry_after` seconds before retrying.

## Administering channels and forum groups

Read the current state first; `chat full` reports the settings below.

```bash
tg chat full @mygroup -o json        # forum, linked_chat_id, default_banned_rights,
                                     # available_reactions, join_to_send, pinned_msg_id…
tg topics list @mygroup -o json      # id, title, icon_emoji_id, closed, hidden, pinned

# Topics: pick an icon, create (prints the id), post into it, pin it
tg topics icons -o json              # .data.icons[] = {"emoji":"💡","document_id":"…"}
tg topics create @mygroup "Ideas" --icon-emoji-id <document_id> -o json   # .data.id = N
tg send --peer @mygroup --topic N --html "<b>What goes here</b>…" -o json
tg pin @mygroup <message-id> --silent
tg topics pin @mygroup N
tg topics reorder @mygroup N1 N2 N3 --force     # pinned order, top first

# Edit, close, hide General, delete (destructive: --yes)
tg topics edit @mygroup N --title "Help" --closed=false
tg topics edit @mygroup 1 --hidden=true
tg topics delete @mygroup N --yes
tg topics disable @mygroup           # back to one flat chat (topics are kept)

# Channel ↔ discussion group, member rights, reactions, toggles
tg link-discussion @mychannel @mygroup         # new posts get comment threads
tg set-permissions @mygroup --deny manage_topics,pin_messages,change_info
tg set-reactions @mychannel --emoji 👍,🔥,❤,🎉
tg chat-toggle @mygroup join-to-send on
```

The General topic is always #1: it cannot be deleted, only hidden, and plain
messages (no `--topic`) land there. Channel posts made before `link-discussion`
get no comment thread.

## Researching groups and channels

Read-only commands for judging a community before joining or posting. None
of them joins, posts or marks anything read.

```bash
tg search-public "digital products" -o json   # .data.peers[]: kind, members
tg similar @somechannel -o json                # channels Telegram calls similar
tg inspect @somegroup https://t.me/+AbCdEf123 --interval 5s -o json
tg activity @somegroup --limit 400 --days 21 -o json
tg pinned @somegroup --limit 10 -o json        # older pins often hold the rules
```

- `inspect` (`.data.results[]`): `kind` (broadcast, supergroup, forum,
  gigagroup, group, user, bot), `members`, `online`, `about`, `member`,
  `join_request`, `slowmode_seconds`, `paid_message_stars` (each message costs
  Stars), `members_cannot` (e.g. `send_messages`, `embed_links`), `i_cannot`,
  `linked_chat`, `bots`, `pinned` (`id`, `date`, `text`). An invite link is
  previewed (`preview: true`) unless the account may already read the chat;
  `limited: true` means Telegram refused the full information (a private
  channel). A per-peer failure is that result's `error` (with `retry_after`
  on a flood wait); a flood wait stops the run and marks the rest `skipped`,
  and the exit code is the first failure's.
- `activity`: `per_day` (over the sampled span when `truncated`, else over
  the `--days` window or the chat's history), `active_days`, `last_age_hours`, `senders`,
  `top5_sender_share`, `link_share`, `bot_link_share`, `mention_share`,
  `duplicate_share` (copy-paste spam), `reply_share` (conversation),
  `by_hour_utc`, `by_weekday_utc`, `peak_hours_utc`, `top_domains`, and
  `promoters` (`median_gap_hours` between one sender's link posts: what the
  chat tolerates in practice).
- Resolving usernames is rate-limited: inspect a batch with `--interval`, and
  stop on exit code 5. A description that invites promotion is not
  permission: read `members_cannot`, the pins and the bots before posting.

## Stories

A story is public content on the account's profile: post one only when the
user asks for it. Check first, then post:

```bash
tg story can-send -o json   # .data.can_send, .data.count_remains (active slots left)
tg story limits -o json     # .data.premium, .data.limits, .data.entities_allowed
tg story post ./reel.mp4 --keep-on-profile --privacy everyone --caption "New this week" -o json
tg story post ./photo.jpg --privacy contacts --noforwards
tg story post ./clip.mp4 --privacy selected:@alice,@bob --html -m '<b>Hi</b> both'
tg story post ./clip.mp4 --peer @mychannel      # a channel you administer (always public)
```

- `post`: a photo (sent compressed) or a video (a streamable video document;
  duration, width and height come from ffprobe unless `--duration`, `--width`
  and `--height` are all given). Stories are vertical: 9:16, e.g. 1080x1920.
  `--keep-on-profile` keeps it on the profile after it expires (otherwise it
  goes only to the archive). `--period` (6h, 12h, 24h, 48h) other than 24h
  needs Premium; leave it out for the default 24h. Before uploading, `tg`
  asks Telegram whether a story may be posted and, on your own profile,
  refuses (exit 2) a caption over the account's limit or formatting the
  account may not use. Result: `story_id`, `peer`, `kind`, `pinned`,
  `privacy`, `period`, `video` (`duration`, `width`, `height`).
- `can-send`: `can_send`, `count_remains`; a refusal is `can_send: false`
  with `reason` (`STORIES_TOO_MUCH`, `STORY_SEND_FLOOD_WEEKLY`/`_MONTHLY`
  with `retry_after` seconds, `PREMIUM_ACCOUNT_REQUIRED`, ...), exit 0.
- `limits`: `premium`; `posting`/`posting_allowed` (stories_posting);
  `entities`/`entities_allowed` (stories_entities: may captions carry
  formatting and links such as `<a href>`); `limits` (each
  `_default`/`_premium` pair resolved for this account:
  `story_caption_length_limit`, `story_expiring_limit` = active stories,
  `stories_sent_weekly_limit`, `stories_sent_monthly_limit`, ...); `config`
  (every story key Telegram sent). Telegram sets weekly and monthly sending
  limits, not daily ones.

## Multiple accounts

```bash
tg accounts                          # list configured accounts + auth status
tg accounts add work --app-id … --app-hash …
tg login --account work              # or: tg login --account <new-label> (auto-created)
tg chats list --account work -o json
tg watch --account all -o json       # fan out across all accounts, labeled
```

`tg login --account <label>` creates the account entry on the fly (reusing the
build-time app credentials), so `tg accounts add` is only needed for custom app
credentials, a bot token, or a per-account proxy.

## Bots

Bots this account owns, and managed bots (Bot API 10.0):

```bash
tg create-bot "https://t.me/newbot/MyManagerBot/MyShop_bot?name=My+Shop"  # as the link does; .data.bot
tg create-bot --name "My Shop" --username MyShop_bot --manager @MyManagerBot
tg create-bot --username MyShop_bot --check        # is the username free?
# As the manager bot (an account whose bot_token is the manager's; users get USER_BOT_REQUIRED):
tg bot-token @MyShop_bot --out ./shop.token         # owner-only file; never printed
tg bot-token @MyShop_bot --out ./new.token --revoke --yes   # rotate: the old token stops working
tg bot-access @MyShop_bot                           # who may use it (--restrict --user @a / --open)
tg bot-info @MyManagerBot -o json | jq .data.can_manage_bots   # Bot Management Mode on?
```

`can_manage_bots` is switched on only in @BotFather's Mini App (bot settings,
"Bot Management Mode"); the chat commands cannot do it.

Acting as a bot:

```bash
tg init --token <bot-token>
tg whoami --bot
# pass --bot to commands that support a bot session
```

## Global flags

| Flag | Meaning |
| --- | --- |
| `-o, --output text\|json` | output format (use `json` for parsing) |
| `-a, --account <label>` | pick an account, or `all` to fan out |
| `-c, --config <path>` | config file to use (env `TG_CONFIG`) |
| `--proxy <url>` | `socks5://…` or `tg://proxy?…` (MTProxy) |
| `--timeout <dur>` | abort after this long, exit code 6 (env `TG_TIMEOUT`) |

## Discovery

The command surface is large and self-documenting. When unsure, ask `tg` rather
than guessing flags:

```bash
tg --help              # grouped command list
tg <command> --help    # flags + examples for one command
```

Notes:
- `--test` is set at config time (`tg init --test`), not per command.
- Errors print to stderr prefixed with `tg:`; a non-zero exit means failure
  (see the exit codes above).
- `tg version -o json` shows which build is running.

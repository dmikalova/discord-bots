# discord-bots

Conventions for this repository. The open work is in Notion, on the
"Projects / KeyForge / Rulings manager and Discord bots" page. Record new open
work there, not in a file in this repository.

## Validation

Run `mage ci:fix && mage ci:check` before calling work done. It must print
`ALL GREEN`.

## Package layout

| Package                 | Role                                                    |
| ----------------------- | ------------------------------------------------------- |
| `cmd/discord-bots`      | The entrypoint: the service, or the Gateway with MODE   |
| `internal/config`       | Reading `/secrets/config.json` and validating it        |
| `internal/bots`         | The list of bots and what each one serves               |
| `internal/cards`        | The card dataset, the name search and the card embeds   |
| `internal/decks`        | The decks API client, deck embeds and query suggestions |
| `internal/gallery`      | The gallery API client for the `/card` queries          |
| `internal/commands`     | The slash command definitions and their registration    |
| `internal/interactions` | The interactions endpoint: signature check and commands |
| `internal/gateway`      | The Gateway connection and the bracket answers          |
| `internal/store`        | The settings of each Discord server in Postgres         |
| `internal/assessments`  | The rulings that wait for review, as forum posts        |
| `internal/server`       | The routes, the health check and the rate limit         |
| `db/schema.hcl`         | The Atlas schema that CI applies to Supabase            |

## Runtime

- **One image, two workloads.** The Cloud Run service at bots.keyforge.cards
  has no MODE. It answers the slash commands. The Cloud Run instance
  `discord-bots-gateway` has `MODE=gateway`. It holds the Gateway websocket
  and answers `[card name]` and `d[deck name]`. The infrastructure is in
  `infrastructure/gcp/apps/discord-bots` (ADR 0014 there).
- **One process, many bots.** `internal/bots` lists the bots. Each bot is
  one Discord application with one bot user. The service and the Gateway
  instance serve every bot that has a token, so a new bot needs no new
  deployment.
  - `keyforge`: the public bot for anything KeyForge, including the rulings
    threads. Its application is also the keyforge.cards Discord sign-in, so
    rename the bot user, not the application.
  - `mklv` (planned): the private bot for the mklv.tech internal tools, such
    as posting site feedback. Do not put its features in the public bot.
- **Add a bot.** Make the Discord application. Add `<NAME>_BOT_TOKEN` to the
  app secrets in `infrastructure/gcp/apps/discord-bots`. Add the bot to
  `bots.All`. Set its Interactions Endpoint URL to
  `https://bots.keyforge.cards/interactions/<name>`.
- **The token is the only Discord secret of a bot.** At boot the service
  reads the application ID and the public key from `GET /applications/@me`.
- **Postgres tables belong to one bot.** `guild_settings` holds the settings
  of the `keyforge` bot. Give another bot its own tables.
- **Only the bracket lookup uses the Gateway.** Discord sends message content
  only through the Gateway. Put every other feature on the interactions
  endpoint or the REST API, so that it works when the Gateway is down.
- **The service registers the commands at boot.** It sends them only when they
  differ from what Discord has, because Discord limits command updates.
- **The invite link is `https://bots.keyforge.cards/invite/<bot>`.** The route
  redirects (302) to the Discord authorize page with the application ID read at
  boot, `scope=bot+applications.commands` and the permissions of the bot
  (`Bot.Permissions`, built from named discordgo constants). It answers 404 for
  a bot with no token. It has no auth, and the per-IP limit covers it. The
  `keyforge` invite has 277025508352: View Channels, Send Messages, Send
  Messages in Threads, Embed Links, Attach Files, Read Message History and Use
  Application Commands. Manage Channels and Manage Threads (Manage Posts) are
  **not** in it, because server-wide they let the bot edit every channel: an
  admin gives the bot Manage Posts and Manage Channels (for the tags), View
  Channel, Create Posts, Send Messages in Posts and Attach Files on the Codex
  Manager forum only. Setup of a server: add the bot with the invite link, make
  a forum named `Codex Manager` with those permissions, then turn the server on
  in Codex Settings.

## Rules

- **A token is a credential.** Never log a bot token or put it in an error.
- **Check the signature first.** The interactions endpoint answers 401 to a
  request without a valid Ed25519 signature. Discord tests this, and it turns
  off an endpoint that accepts a bad signature.
- **Answer in 3 seconds.** Discord drops a slow interaction. Do not call a
  slow service before the answer. Send a deferred answer for slow work.
- **Assessments only in servers that an admin turns on.** Codex
  keeps the switch of each server (`/rulings/servers`). Once a minute the
  Gateway instance posts the servers, the posts (`posts`), the rulings of the
  open posts (`open`) and the closed posts to rewrite (`legacy`, at most 25)
  to `POST /api/bot/assessments` of Codex with `CODEX_BOT_SECRET`. It gets
  back the servers that are on, the waiting rulings (`items`, which include
  the rulings with `step: changes`), the rulings that ended (`ended`, with
  their `outcome`) and the followers. It sends the ETag of the last answer,
  and on a 304 it keeps that answer. Each server has at most 5 open posts in
  the forum named `codex-manager` (`MaxOpen`; case, spaces and dashes do not matter, so "Codex Manager" matches; the old name `assessments` is not looked for). The bot logs the forum (name and ID) at info once for each server, and warns once when an enabled server has no such forum, not every minute. A post whose thread the active list shows under another forum gets no tags, since a tag ID of another forum is a 400. A post that is open above 5
  stays until it closes, and no new post starts until fewer than 5 are open.
  Without the secret the posts are off.
- **A post mirrors the Codex review page.** The first message is plain
  markdown (status line, then the label line right below it, a blank line,
  title, text, and `**Source:** _[text](url)_` with one masked link for each of
  `sources` (`[{text, url}]`, joined with `•`; a source without a URL is
  plain italic text; a source whose text is an address, or looks like one such as a domain, is the bare address in angle brackets, because Discord shows a masked link with an address as its text as plain text). The source line has a budget of a quarter of the limit: whole items only, ending with `…` when some were left out, so a link is never cut and the ruling text keeps its room. Without `sources` it uses `source` and `source_url`;
  Codex may put the address or a markdown link in `source`, and the bot strips
  it so the link shows once) with the link button `Open in the
  Codex Manager`(a short label, because a long one is cut off on mobile; no emoji, because Discord draws its own link icon), no embed. The bot does not pin the first message (the`pinned`column of`assessment_posts` is unused, and existing pins stay). A second message holds the
  word diff of an edit. The title is `<emoji> <Kind>: <title>` while the ruling
  waits and `<emoji> <Outcome>: <title>` once it ended, at most 100
  characters. The forum tags (New, Edit, Delete, Withdraw, Merge, 1 approval,
  Changes asked, Published, Cancelled) show the kind and the state. The bot
  creates the missing tags, which needs Manage Channels. Without it the bot
  logs once, posts without tags and tries again in an hour.
- **A post closes without a lock and never opens again.** When a ruling
  leaves `items`, the bot renames the post to its outcome, sets the tags
  and archives it with `Archived: true`, never `Locked: true`, so
  that people can still reply. It sends no close note, because Discord already
  shows the rename. The NoteID `closed:` marks a post that the bot closed, so
  that it never opens in place (only a post of the old bot does, which has no
  mark); a mark of an older bot has the ID of its note after the colon, and
  still counts. A ruling that waits again gets a new thread,
  and the store row (one for each server and ruling) holds the newest thread.
  A `step: changes` ruling stays open.
- **A new revision gets one note.** `[Revision N by <author> is up.]` links to
  the first message. The bot deletes the note of the revision before it, and
  edits, deletes or sends the diff message with the revision.
- **There are no emoji votes.** The verdicts are given on the Codex site only.
  The bot adds no reaction and reads none (no Gateway reaction intent).
- **Old posts get rewritten.** `assessment_posts.format` is the layout
  version (`FormatVersion`, 2). Each run rewrites at most 3 older posts in a
  server, open ones first: title, first message with the button, diff
  message, tags, and it removes every ✅ 🏁 ❌ reaction, also the votes of people (the
  bot needs Manage Messages, and logs once if Discord refuses). An old closed
  post of a ruling that waits again (the old bot closed on a changes request)
  opens in place as the open post of that ruling, with no new thread. Only a
  post closed in the new layout gets a new thread.
  A thread that Discord does not know any more (404, code 10003) counts as
  closed. A card image with a 404 or 410 answer is left out for good. Any other failure
  keeps the images that the message has and tries again once an hour.
  An old post, or a post that closes, is set aside (closed, logged) only when the
  refusal (a 403, or the code 50083 with any status) is about that one thread:
  `Channel` must say that it is locked, which the bot cannot change without
  Manage Threads. The post keeps a Format below `FormatVersion` and the NoteID
  `locked:<unix time>`, only if it was old before the refusal. Once a day it is
  asked for again in `legacy`, and a new refusal sets the marker again. A post in
  the new layout that a moderator locked is final and keeps its NoteID. A post with a marker never blocks its ruling:
  a new thread replaces the row, and so it does for a row that only matches the
  title-less heuristic when it cannot open in this run. A gone thread or an unknown ruling gets
  `FormatFinal` (3), which the bot never rewrites. A closed post of
  `FormatVersion` with no title in its digest and no `closed:` NoteID counts as
  old, which gave the posts of the first version one more try. Any other refusal
  pauses the thread for an hour. Only a post that the old bot closed (no `closed:` NoteID) opens
  in place. A closed
  post is opened, edited and archived again in the same run, not locked. The
  ended ruling of a closed post comes from Codex through `legacy`.
- **Never wait for a Discord rate limit.** Discord allows 2 renames of a
  thread in 10 minutes, so a rename that would exceed it waits for a later
  run (the digest stays different). The REST session does not retry a 429
  (`ShouldRetryOnRateLimit` is off, and each call passes `noRetry`), because
  discordgo would sleep for the whole `retry_after`. The poster pauses the
  thread or forum until `retry_after` is over and logs it at warn. Only the
  removal of the emoji votes and the adds of followers pass `retryOn`, because
  Discord limits them per channel and their waits are short. The votes are
  removed last and are best effort. A failed add leaves the followers part of
  the digest for a later run. Without the list of active threads a run edits,
  closes and starts nothing. A 404 with code 10008 on the first message is
  final, and a deleted diff message is sent again.
- **Each open post has the reviewers who opted in as members.** A judge or
  an editor turns it on in the Codex review queue (default off), because
  Discord notifies each add. Codex sends their Discord accounts
  (`followers`). The bot adds them to each new post, and to each open post
  when the list changes. The bot opens again each open post that Discord
  archived (`wake`).
- **The first message attaches the card images.** Codex sends the image
  URLs. The bot uploads at most 10, and an edit replaces them.
  A new post is **Components V2** (flag `1<<15`, empty content, 4000 text
  characters): one container (type 17, with an `accent_color` by state, from the status chips
  of the Codex css: blue waits, teal with an approval, amber changes asked,
  green published or merged, red deleted, grey withdrawn or cancelled) that
  holds the button row on top (above the status line), then a text display, then a media gallery of
  `attachment://<name>` items, so that the button sits above the images. The
  color is part of the body digest, so a change of state edits the post. Classic
  (`k`) posts stay as they are. A
  classic message may not turn into V2 on an edit (the docs say a V2 flag
  never goes back, and nothing says an edit sets it). A `v` at the start of
  the body part of the digest marks V2, and classic posts keep the
  2000-character text with the button below the images. The diff and note messages stay classic. A V2
  edit always sends the files that loaded, because the gallery names them.
  The bot does try the conversion: an OPEN classic post gets one edit that
  sets the flag, empties the content and sends the components and the files,
  and a classic post of a ruling that ended or a migrated one tries it on the
  edit that it needs anyway. A 400 answer makes the same run send the classic
  edit, and a `k` at the start of the body part of the digest stops every
  later try (the marks `v` and `k` are no hex digits, so a hash never starts
  with one). The conversion edit sends `"content": null` (Discord answers 400
  to a V2 message with content), through `RequestWithBucketID` or
  `RequestRaw` with the bucket and options of `ChannelMessageEditComplex`; the
  edit of a post that is V2 leaves the content out. Each send rewinds the
  file readers, so that the fallback uploads the whole images. A V2 edit
  sends the images again, so it waits while a download fails, for the hourly
  retry and one hour at the most, and the post stays unmigrated until it goes
  out. Any other failure is no refusal. An unchanged classic post makes
  no call.
- **Test the store on a local database.** Set `BOTS_TEST_DATABASE_URL` to a
  database with `db/schema.hcl` applied. The test empties the assessments
  tables. Without the variable it skips.
- **Mention nobody.** Every message sets empty allowed mentions.
- **Brackets match from the start of a title.** `[name]` in chat matches an
  exact title or alias, or the start of a title. It never matches the middle
  of a title, because many brackets in chat are not card names.
- **A query goes to its site.** A `/card` query calls `/api/cards` of the
  gallery, and `/deck` calls `/api/search` of the decks site. Both sites
  serve their fields at `/api/complete`. Never evaluate a query in the bot,
  so the bot and the site always give the same results. The `/card` field
  options only build the query text (`cardQuery`), and the grid image comes
  from the gallery `/grid.jpg`.
- **Decks come from the decks API.** `/deck` and `d[deck name]` call
  `/api/search` on decks.keyforge.cards. `/deck` waits at most 2.3 s, then
  sends the search link. `d[]` is at most 3 searches in one message, so chat
  cannot flood the decks site.
- **Answers follow their message.** The Gateway keeps the messages of the
  last hour in memory. An edit sends, edits or deletes the answer, and a
  delete deletes it. A restart forgets the messages, so older edits get no
  answer.
- **A deck miss is short-lived.** Discord has no private reply to a chat
  message. A `d[]` that finds no deck gets a reply that the bot deletes
  after 30 s. A `[card name]` that finds no card gets no reply.

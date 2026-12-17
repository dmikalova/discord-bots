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

## Rules

- **A token is a credential.** Never log a bot token or put it in an error.
- **Check the signature first.** The interactions endpoint answers 401 to a
  request without a valid Ed25519 signature. Discord tests this, and it turns
  off an endpoint that accepts a bad signature.
- **Answer in 3 seconds.** Discord drops a slow interaction. Do not call a
  slow service before the answer. Send a deferred answer for slow work.
- **Assessments only in servers that an admin turns on.** keyforge-learn
  keeps the switch of each server (`/rulings/servers`). Once a minute the
  Gateway instance posts the servers of the bot to `POST
  /api/bot/assessments`of learn with`LEARN_BOT_SECRET`, and gets back the
  servers that are on and the waiting rulings. It sends the ETag of the last
  answer, and on a 304 it keeps that answer. It posts at most 10 waiting
  rulings in the forum named `assessments` of each server that is on, and
  closes a post when its ruling stops waiting. Without the secret the posts
  are off. The `assessment_guilds` table is not used; drop it by hand with
  `mage db:apply`.
- **Verdicts from reactions go to learn.** A reaction to the first message
  of an open post (✅ judge, 🏁 editor, ❌ changes) goes to `POST
  /api/bot/verdict` of learn. Learn finds the login user of the Discord
  account and checks the role. The bot removes a refused reaction. The bot
  needs Pin Messages and Manage Messages in the forum.
- **A reaction stays while its verdict holds.** Learn lists the verdicts
  from reactions on the newest revision of each waiting ruling. After an
  edit or a take-back on the site, the bot removes each reaction without a
  verdict, and the removal takes back nothing (`prune`).
- **Each open post has the reviewers who opted in as members.** A judge or
  an editor turns it on in the learn review queue (default off), because
  Discord notifies each add. Learn sends their Discord accounts
  (`followers`). The bot adds them to each new post, and to each open post
  when the list changes. The bot opens again each open post that Discord
  archived (`wake`).
- **The first message attaches the card images.** Learn sends the image
  URLs. The bot uploads at most 10, and an edit replaces them.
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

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
| `internal/cards`        | The card dataset, the name search and the card embeds   |
| `internal/commands`     | The slash command definitions and their registration    |
| `internal/interactions` | The interactions endpoint: signature check and commands |
| `internal/gateway`      | The Gateway connection and the `[card name]` answers    |
| `internal/store`        | The settings of each Discord server in Postgres         |
| `internal/server`       | The routes, the health check and the rate limit         |
| `db/schema.hcl`         | The Atlas schema that CI applies to Supabase            |

## Runtime

- **One image, two workloads.** The Cloud Run service at bots.keyforge.cards
  has no MODE. It answers the slash commands. The Cloud Run instance
  `discord-bots-gateway` has `MODE=gateway`. It holds the Gateway websocket
  and answers `[card name]`. The infrastructure is in
  `infrastructure/gcp/apps/discord-bots` (ADR 0014 there).
- **One Discord application holds every feature.** Discord gives an
  application one bot user. Add new features, such as the rulings threads,
  to this bot. Do not make a second application.
- **The token is the only Discord secret.** At boot the service reads the
  application ID and the public key from `GET /applications/@me`.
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
- **Mention nobody.** Every message sets empty allowed mentions.
- **Brackets match from the start of a title.** `[name]` in chat matches an
  exact title or alias, or the start of a title. It never matches the middle
  of a title, because many brackets in chat are not card names.

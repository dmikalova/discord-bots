# discord-bots

The Discord bots of keyforge.cards and mklv.tech. One service and one Gateway
instance serve every bot.

- **keyforge:** `/card <name>` and `[card name]` in a message show the card
  image and link to its page on gallery.keyforge.cards. `/card` also takes
  a gallery query, such as `house:mars type:action`, and shows the first 3
  cards. Server admins use
  `/settings` to turn the brackets off or to set the card language.
  `/deck <query>` and `d[deck name]` in a message show decks from
  decks.keyforge.cards. The `/deck` autocomplete suggests the fields of the
  deck query language.

## Development

```sh
mage ci:fix && mage ci:check
```

The service reads its secrets from `/secrets/config.json`. Give another path
with `-secrets`. Set `MODE=gateway` to run the Gateway.

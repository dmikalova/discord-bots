# discord-bots

The Discord bots of keyforge.cards and mklv.tech. One service and one Gateway
instance serve every bot.

- **keyforge:** `/card <name>` and `[card name]` in a message show the card
  image and link to its page on gallery.keyforge.cards. `/card` also has
  options for the gallery fields (house, type, set, rarity, trait, keyword,
  text, power, armor, æmber) and a free query. For several matches it shows
  the card names and the gallery `/grid.jpg` image of the first 18 cards. Server admins use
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

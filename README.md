# discord-bots

The Discord bot of keyforge.cards. One Discord application holds every feature.

- **Cards:** `/card <name>` and `[card name]` in a message show the card
  image and link to its page on gallery.keyforge.cards. Server admins use
  `/settings` to turn the brackets off or to set the card language.

## Development

```sh
mage ci:fix && mage ci:check
```

The service reads its secrets from `/secrets/config.json`. Give another path
with `-secrets`. Set `MODE=gateway` to run the Gateway.

# discord-bots

Part of [keyforge.cards](https://github.com/dmikalova/keyforge.cards).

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

## Invite and setup

Add the keyforge bot to a server with
<https://bots.keyforge.cards/invite/keyforge>. The service redirects to the
Discord authorize page with the application ID that it read at boot and these
permissions (277025508352): View Channels, Send Messages, Send Messages in
Threads, Embed Links, Attach Files, Read Message History and Use Application
Commands.

The invite does not ask for Manage Channels or Manage Threads (Manage Posts):
server-wide they would let the bot edit every channel. For the rulings posts an
admin gives the bot these permissions on the Codex Manager forum only (a channel
permission override): Manage Posts and Manage Channels (for the tags), and View
Channel, Create Posts, Send Messages in Posts and Attach Files.

To turn the rulings posts on in a server:

1. Add the bot with the invite link.
2. Make a forum channel named `Codex Manager` and give the bot the forum
   permissions above.
3. Turn the server on in Codex Settings.

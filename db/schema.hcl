schema "discord_bots" {}

// One row per Discord server that changed a setting with /settings. A server
// without a row uses the defaults: brackets on, English.
table "guild_settings" {
  schema = schema.discord_bots

  // The Discord server (guild) ID.
  column "guild_id" {
    type = text
    null = false
  }

  // Whether the bot answers [card name] in messages.
  column "brackets" {
    type    = boolean
    null    = false
    default = true
  }

  // The Master Vault language code of the card images, for example "de".
  column "language" {
    type    = text
    null    = false
    default = "en"
  }

  column "updated_at" {
    type    = timestamptz
    null    = false
    default = sql("now()")
  }

  primary_key {
    columns = [column.guild_id]
  }
}

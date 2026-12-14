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

// The Discord servers where the keyforge bot posts the rulings that wait
// for a review. Only the bot owner turns a server on, with /assessments.
table "assessment_guilds" {
  schema = schema.discord_bots

  column "guild_id" {
    type = text
    null = false
  }

  // The Discord user ID of the owner who turned the server on.
  column "enabled_by" {
    type = text
    null = false
  }

  column "created_at" {
    type    = timestamptz
    null    = false
    default = sql("now()")
  }

  primary_key {
    columns = [column.guild_id]
  }
}

// One forum post for each ruling in each server. The post stays when the
// ruling stops waiting: the bot closes it, and opens it again if the
// ruling waits again.
table "assessment_posts" {
  schema = schema.discord_bots

  column "guild_id" {
    type = text
    null = false
  }

  // The ruling ID of keyforge-learn.
  column "ruling_id" {
    type = text
    null = false
  }

  // The forum post (thread) ID.
  column "thread_id" {
    type = text
    null = false
  }

  column "open" {
    type    = boolean
    null    = false
    default = true
  }

  column "created_at" {
    type    = timestamptz
    null    = false
    default = sql("now()")
  }

  column "updated_at" {
    type    = timestamptz
    null    = false
    default = sql("now()")
  }

  primary_key {
    columns = [column.guild_id, column.ruling_id]
  }
}

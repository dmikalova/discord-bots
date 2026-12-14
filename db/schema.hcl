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

// Not used: keyforge-learn keeps the servers with the assessments on. CI
// refuses a dropped table, so drop it by hand with mage db:apply.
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

  // The revision of the ruling that the post shows. A new revision gets a
  // note in the post. 0 is a post from before the bot kept it.
  column "revision" {
    type    = integer
    null    = false
    default = 0
  }

  // True once the first message of the post is pinned. The bot tries the
  // pin again on each run until it works.
  column "pinned" {
    type    = boolean
    null    = false
    default = false
  }

  // The review step that the reactions of the bot show: judge or editor.
  // Empty before the bot reacted.
  column "step" {
    type    = text
    null    = false
    default = ""
  }

  // The hash of the title and the first message of the post. A change of
  // either edits the post.
  column "digest" {
    type    = text
    null    = false
    default = ""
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

  // A reaction finds its post by the thread.
  index "assessment_posts_thread" {
    unique  = true
    columns = [column.thread_id]
  }
}

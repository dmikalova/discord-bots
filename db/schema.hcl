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

// One forum post for each ruling in each server: the newest thread. The post
// stays when the ruling stops waiting: the bot closes it. A ruling that waits
// again gets a new thread, which replaces the row.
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

  // The version of the post layout. 0 is a post from before the versions.
  // The bot rewrites each post below the current version.
  column "format" {
    type    = integer
    null    = false
    default = 0
  }

  // The message with the changes from the published text. Empty if none.
  column "diff_id" {
    type    = text
    null    = false
    default = ""
  }

  // The last revision note of the post, which the next note replaces.
  column "note_id" {
    type    = text
    null    = false
    default = ""
  }

  // UNUSED since the emoji votes went away. The bot neither reads nor writes
  // it. Dropping it is a destructive plan that CI refuses: drop it by hand
  // with `mage db:apply`, then delete this column.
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

  // A thread finds its post.
  index "assessment_posts_thread" {
    unique  = true
    columns = [column.thread_id]
  }
}

# Social listening's cases of the Bot eval

[The Bot eval](../../../../../evals/bot/README.md) plays these with its own; `bot.json` holds them and `world.sql` what the owner set in their scene.

| Case | Kind | Expect | Source |
|---|---|---|---|
| `listen-search-tells-the-language` | case | usually | Issue #3058 (the scene lists `listen_search` through a stand-in) |
| `listen-search-in-any-language` | control | usually | Control for issue #3058: posts in any language are asked for |

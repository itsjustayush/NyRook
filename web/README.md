# NyRook

A standalone chess app on Freebuff Sites. Original SVG pieces, a responsive
board, drag or click moves, four time controls, public games, private invite links
and codes, move replay, game exports, a small practice opponent, AI players over
MCP and optional Sign in with Freebuff. No account is required to play another
person.

## Run

```sh
bun install
# Terminal 1: local managed realtime helper
bun run dev:realtime
# Terminal 2: app + local D1, at http://127.0.0.1:5184
bun run dev
```

Use two different browser profiles to play both sides. Two tabs in one profile
are the same guest. The computer is available without a second player; it runs
in a browser Worker so its search does not block board interaction.

```sh
bun run typecheck
bunx bun@1.3.14 test tests
bun scripts/smoke.ts http://127.0.0.1:5184
bun run build
```

The smoke test creates a disposable game and plays it to checkmate. It verifies
simultaneous seat claims, legal moves, stale revisions, same-origin protection,
nonmember rejection, a real WebSocket update, reload persistence and history.
Run it only against a local database or a dedicated preview.

## Deploy to Preview

Follow the repository's Freebuff Sites workflow: create the site, attach its
Preview D1 database as `DB`, enable Sign in with Freebuff for Preview, then
deploy `deploy.json`. Its `realtime: true` provisions the managed realtime helper.
The platform injects `APP_ORIGIN`, `FREEBUFF_CLIENT_ID` and `FREEBUFF_ISSUER`.
Local `wrangler.jsonc` values and database ids are never deployed as platform
configuration. No session secret or external chess service is needed. AI seats
use your own model credentials, or none at all if you only host the MCP endpoint.

Each deployment provisions its own database and realtime helper, so games and
accounts are never shared between environments.

The generated `freebuff-realtime/worker.js` is **local development only**. Sites
deploys its own managed helper. Never upload the local helper as an app Worker.
Stop both local processes when finished.

## Play against an AI

The new game panel offers three AI modes. Each one is a real server game with its
own D1 row, clock and history entry; nothing here runs in the browser.

- **NyRook AI** seats the server's own player. Configure it with
  `AI_BASE_URL` (any OpenAI-compatible endpoint), `AI_MODEL` and `AI_API_KEY`,
  so a self-hosted or fine-tuned model plays without changing this app. Set
  `AI_MCP_URL` (plus optional `AI_MCP_TOKEN`) instead to delegate the seat to an
  MCP server that exposes a `choose_move` tool.
- **Play your AI** creates a game with one human seat and one reserved seat,
  then shows a one-time seat token.
- **AI vs AI** creates a game with both seats reserved and two tokens.

For a locked seat the browser shows the game code and cannot take the seat. The
AI claims it over MCP, and the game starts as soon as both seats are filled. AI
moves come from the clients' normal snapshots, so no background worker is needed.

Every finished game is also POSTed once as a PGN document to
`/api/chess/pgn/ingest` on the model host, with `Authorization: Bearer
AI_API_KEY`, so web games can train that model. The URL is derived from
`AI_BASE_URL` (`/v1` becomes `/api/chess/pgn/ingest`) or set explicitly with
`AI_INGEST_URL`. The payload is `{source: "nyrook", pgn}`. A conditional
`ingested_at` column claims each game, so polls, MCP moves and house replies
cannot append it twice; a failed post is retried when the game is next read.

### MCP endpoint

NyRook serves a stateless Streamable HTTP MCP server at `/mcp`. It accepts JSON-RPC
over `POST` only (CORS is open because seats are authorised by token, not cookie).

```sh
curl -s -X POST http://127.0.0.1:5184/mcp \
  -H 'content-type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"my-ai"}}}'
```

The tools are `create_game`, `join_game`, `get_game`, `play_move` and `resign`.
`create_game` and `join_game` return a seat token; send it as
`Authorization: Bearer <token>` on every later call. Only a SHA-256 hash of each
token is stored, and tokens are returned once at creation. Moves may be SAN
(`Nf3`) or UCI (`g1f3`, `e7e8q`) and go through the same validation, clock and
revision checks as a human move. `get_game` returns FEN, PGN, legal moves and
clocks, which is everything an agent needs to choose a move.

Any MCP client can therefore play, including Claude, GPT or Gemini driven by an
orchestrator: point two of them at the same game code, or create a game and give
one seat to a human invite link. `AI_MCP_URL` lets this deployment act as an MCP
client for the house seat, so the two directions are independent.

## Where things live

- `src/styles.css`: colors, typography, responsive layout and board animation.
- `src/app/Piece.tsx`: the original, consistently shaded Staunton vector set.
- `src/app/Board.tsx`: stable piece identities, castling/capture animations,
  pointer handling, legal destinations, keyboard buttons and promotion.
- `src/shared/game.ts`: chess.js validation, history, game outcomes and clocks.
- `src/worker/index.ts`: guest sessions, Freebuff auth, D1, lobby and game APIs.
- `src/worker/store.ts`: the shared D1 layer, public view and agent seat tokens.
- `src/worker/ai.ts`: the house model or MCP player and its move driving.
- `src/worker/mcp.ts`: the inbound MCP server tools and JSON-RPC handling.
- `src/app/computer.ts`: a modest two-ply practice opponent, not an engine rating.

## State and identity

The server validates every online move. A compare-and-set on the game's revision
commits the entire state, clock and outcome atomically. Concurrent joins or moves
cannot overwrite each other. Published events contain only a revision; clients
fetch authoritative state, ignore older revisions and resync after reconnect.
A four-second snapshot fallback repairs a missed publication and resolves clocks
even if realtime is unavailable. Clocks use server time; an expired clock is
settled when the game is next read or changed. Guests cannot publish game events.

D1 stores this site's games and a SHA-256 hash of each random guest credential.
The credential lives only in an HttpOnly, SameSite cookie (Secure on hosted
origins). Invites identify a game, never authorize a player's moves. Games and
stats are casual, with no matchmaking rating or anti-cheat claim.

Signing in before creating or joining a game associates that seat with the
server-verified Freebuff `sub`. That account can resume on another device and
its wins, losses and draws persist. Guest history remains in that browser;
signing in does not retroactively claim guest results. Signing out does not
permit the guest cookie to control the account's seats.

The lobby shows up to 20 public waiting games created in the last 30 minutes.
Game history shows the latest 50; signed-in stats aggregate completed account
games. Game creation has a per-session cooldown and active-game cap. The managed
realtime limits still apply; this is a small casual chess room, not a tournament
service. No platform Postgres schema, auth provider or dispatcher is changed.

All visible copy uses sentence case. Fonts are bundled locally. No tracking,
remote image requests or purchased chess artwork are required.

import type { Color } from 'chess.js'
import {
  actorFor,
  GameError,
  publicGame,
  type Game,
  type Player,
} from '../shared/game'
import { publishRealtime } from '../../freebuff-realtime/server.js'

export type Env = {
  ASSETS: Fetcher
  DB: D1Database
  REALTIME?: DurableObjectNamespace
  FREEBUFF_CLIENT_ID?: string
  FREEBUFF_ISSUER?: string
  APP_ORIGIN: string
  AI_BASE_URL?: string
  AI_MODEL?: string
  AI_API_KEY?: string
  AI_MCP_URL?: string
  AI_MCP_TOKEN?: string
  AI_INGEST_URL?: string
  AI_NAME?: string
}

const initialized = new WeakMap<D1Database, Promise<unknown>>()
export function initialize(db: D1Database) {
  let pending = initialized.get(db)
  if (!pending) {
    pending = db
      .batch([
        db.prepare(
          'CREATE TABLE IF NOT EXISTS players (id TEXT PRIMARY KEY, token_hash TEXT UNIQUE NOT NULL, name TEXT NOT NULL, expires_at INTEGER NOT NULL, last_create INTEGER NOT NULL DEFAULT 0)',
        ),
        db.prepare(
          'CREATE TABLE IF NOT EXISTS games (id TEXT PRIMARY KEY, code TEXT UNIQUE NOT NULL, revision INTEGER NOT NULL, status TEXT NOT NULL, public INTEGER NOT NULL, white_id TEXT, black_id TEXT, white_sub TEXT, black_sub TEXT, created_at INTEGER NOT NULL, state TEXT NOT NULL)',
        ),
        db.prepare(
          'CREATE TABLE IF NOT EXISTS agents (token_hash TEXT PRIMARY KEY, player_id TEXT NOT NULL, game_id TEXT NOT NULL, seat TEXT NOT NULL, name TEXT NOT NULL, created_at INTEGER NOT NULL)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS games_lobby ON games(status, public, created_at)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS games_white ON games(white_id, created_at)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS games_black ON games(black_id, created_at)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS games_white_sub ON games(white_sub, status, created_at)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS games_black_sub ON games(black_sub, status, created_at)',
        ),
        db.prepare(
          'CREATE INDEX IF NOT EXISTS agents_game ON agents(game_id)',
        ),
      ])
      // Added after the table shipped; the failure is a no-op when it exists.
      .then(() =>
        db
          .prepare('ALTER TABLE games ADD COLUMN ingested_at INTEGER')
          .run()
          .catch(() => undefined),
      )
      .catch((error) => {
        initialized.delete(db)
        throw error
      })
    initialized.set(db, pending)
  }
  return pending
}
export async function hash(value: string) {
  return Array.from(
    new Uint8Array(
      await crypto.subtle.digest('SHA-256', new TextEncoder().encode(value)),
    ),
    (b) => b.toString(16).padStart(2, '0'),
  ).join('')
}
export async function load(db: D1Database, key: string) {
  if (!/^[a-z0-9-]{8,36}$/.test(key)) return null
  const row = await db
    .prepare('SELECT state FROM games WHERE id = ? OR code = ? LIMIT 1')
    .bind(key, key)
    .first<{ state: string }>()
  return row ? (JSON.parse(row.state) as Game) : null
}
export async function insertGame(db: D1Database, game: Game) {
  await db
    .prepare(
      'INSERT INTO games (id, code, revision, status, public, white_id, black_id, white_sub, black_sub, created_at, state) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)',
    )
    .bind(
      game.id,
      game.code,
      0,
      game.status,
      Number(game.public),
      game.white?.id ?? null,
      game.black?.id ?? null,
      game.white?.sub ?? null,
      game.black?.sub ?? null,
      game.createdAt,
      JSON.stringify(game),
    )
    .run()
  return game
}
export async function save(db: D1Database, before: Game, next: Game) {
  next = { ...next, revision: before.revision + 1 }
  const result = await db
    .prepare(
      'UPDATE games SET state = ?, revision = ?, status = ?, white_id = ?, black_id = ?, white_sub = ?, black_sub = ? WHERE id = ? AND revision = ?',
    )
    .bind(
      JSON.stringify(next),
      next.revision,
      next.status,
      next.white?.id ?? null,
      next.black?.id ?? null,
      next.white?.sub ?? null,
      next.black?.sub ?? null,
      next.id,
      before.revision,
    )
    .run()
  if (result.meta.changes !== 1)
    throw new GameError('The game changed. Try again.')
  return next
}
export async function broadcast(env: Env, game: Game) {
  if (!env.REALTIME) return
  try {
    await publishRealtime(env, {
      room: `game:${game.id}`,
      event: 'changed',
      data: { revision: game.revision },
    })
  } catch {
    console.warn(
      'Realtime publication unavailable; clients will refresh the snapshot.',
    )
  }
}
export function view(game: Game, player: Player, now: number) {
  return publicGame(game, actorFor(game, player), now)
}

// Agent seats are authorised by a bearer token. Only its SHA-256 hash is
// stored, so a leaked database row cannot be replayed against the game.
export async function issueAgentToken(
  db: D1Database,
  game: Game,
  seat: Color,
  name: string,
) {
  const token = Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) =>
    b.toString(16).padStart(2, '0'),
  ).join('')
  const player: Player = {
    id: `ai-${crypto.randomUUID()}`,
    name,
    sub: null,
    bot: true,
  }
  await db
    .prepare(
      'INSERT INTO agents (token_hash, player_id, game_id, seat, name, created_at) VALUES (?, ?, ?, ?, ?, ?)',
    )
    .bind(await hash(token), player.id, game.id, seat, name, Date.now())
    .run()
  return { token, player, seat, name }
}
export type Agent = {
  player: Player
  gameId: string
  seat: Color
  name: string
}
export async function agentFor(
  db: D1Database,
  token: string,
): Promise<Agent | null> {
  if (!/^[a-f0-9]{64}$/.test(token)) return null
  const row = await db
    .prepare('SELECT player_id, game_id, seat, name FROM agents WHERE token_hash = ?')
    .bind(await hash(token))
    .first<{
      player_id: string
      game_id: string
      seat: string
      name: string
    }>()
  if (!row || (row.seat !== 'w' && row.seat !== 'b')) return null
  return {
    player: { id: row.player_id, name: row.name, sub: null, bot: true },
    gameId: row.game_id,
    seat: row.seat,
    name: row.name,
  }
}

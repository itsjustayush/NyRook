import type { Game } from '../shared/game'
import type { Env } from './store'

// Finished web games are training data. The NychieChess appliance appends each
// PGN to its pending folder, and the dataset publisher folds it in later.
const INGEST_PATH = '/api/chess/pgn/ingest'
const TIMEOUT_MS = 8000

// An explicit AI_INGEST_URL wins. Otherwise the dataset lives next to the model
// endpoint, so http://host:8080/v1 becomes http://host:8080/api/chess/pgn/ingest.
export function ingestUrl(env: Env) {
  const explicit = env.AI_INGEST_URL?.trim()
  if (explicit) return explicit
  const base = env.AI_BASE_URL?.trim().replace(/\/+$/, '')
  if (!base) return null
  return `${base.replace(/\/v1$/, '')}${INGEST_PATH}`
}

function tag(value: string) {
  return value.replace(/["\r\n]+/g, ' ').replace(/\s+/g, ' ').trim()
}

function pgnDate(ms: number) {
  const date = new Date(ms)
  const month = String(date.getUTCMonth() + 1).padStart(2, '0')
  const day = String(date.getUTCDate()).padStart(2, '0')
  return `${date.getUTCFullYear()}.${month}.${day}`
}

// A history reloaded through chess.js carries its own default tag block and a
// `*` result, so only the move text is kept before the real tags are written.
function moveText(pgn: string) {
  const trimmed = pgn.trim()
  const body = trimmed.indexOf('\n\n')
  return body === -1 ? '' : trimmed.slice(body + 2).trim()
}

// The standard tags and the result token make a complete, importable document.
export function pgnDocument(game: Game, site: string) {
  const result = game.result ?? '*'
  const tags: [string, string][] = [
    ['Event', 'NyRook'],
    ['Site', tag(site) || 'NyRook'],
    ['Date', pgnDate(game.createdAt)],
    ['Round', '-'],
    ['White', tag(game.white?.name ?? '') || '?'],
    ['Black', tag(game.black?.name ?? '') || '?'],
    ['Result', result],
    ['TimeControl', `${game.minutes * 60}+${game.increment}`],
    ['Termination', tag(game.reason ?? '') || 'Normal'],
  ]
  const moves = moveText(game.pgn)
    .replace(/\s+(1-0|0-1|½-½|\*)$/, '')
    .trim()
  const body = moves ? `${moves} ${result}` : result
  return `${tags.map(([name, value]) => `[${name} "${value}"]`).join('\n')}\n\n${body}\n`
}

// One POST per finished game. The claim is a conditional UPDATE, so concurrent
// requests (a poll and a move, say) cannot both append the same game.
export async function recordGame(env: Env, game: Game) {
  if (game.status !== 'finished' || !game.result) return
  const url = ingestUrl(env)
  const key = env.AI_API_KEY?.trim()
  if (!url || !key) return
  // Claim this game for posting. A concurrent caller sees changes === 0 and
  // skips, so a finished game is posted at most once.
  const claim = await env.DB.prepare(
    'UPDATE games SET ingested_at = ? WHERE id = ? AND ingested_at IS NULL',
  )
    .bind(Date.now(), game.id)
    .run()
    .catch(() => null)
  if (!claim || claim.meta.changes !== 1) return
  try {
    const response = await fetch(url, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        authorization: `Bearer ${key}`,
      },
      body: JSON.stringify({
        source: 'nyrook',
        pgn: pgnDocument(game, env.APP_ORIGIN),
      }),
      signal: AbortSignal.timeout(TIMEOUT_MS),
    })
    if (!response.ok)
      throw new Error(`The dataset ingest answered ${response.status}.`)
  } catch (error) {
    // Release the claim so a later read of the game can try again.
    await env.DB.prepare('UPDATE games SET ingested_at = NULL WHERE id = ?')
      .bind(game.id)
      .run()
      .catch(() => {})
    console.warn('Game PGN was not ingested', (error as Error).message)
  }
}

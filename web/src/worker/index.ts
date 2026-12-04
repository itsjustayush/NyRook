import { Hono } from 'hono'
import {
  createFreebuffAuth,
  isSameOriginRequest,
  type FreebuffAuth,
} from '@freebuff/auth'
import { getCookie, setCookie } from 'hono/cookie'
import { bodyLimit } from 'hono/body-limit'
import type { Color } from 'chess.js'
import {
  CONTROLS,
  GameError,
  finish,
  joinGame,
  moveGame,
  newGame,
  seatFor,
  settleClock,
  type Game,
  type Player,
} from '../shared/game'
import { createRealtimeTicket } from '../../freebuff-realtime/server.js'
import {
  broadcast,
  hash,
  initialize,
  insertGame,
  issueAgentToken,
  load,
  save,
  view,
  type Env,
} from './store'
import { driveHouse, houseConfigured, houseName } from './ai'
import { recordGame } from './ingest'
import { handleMcp } from './mcp'
type Context = { Bindings: Env; Variables: { player: Player } }
let cached: { key: string; auth: FreebuffAuth } | undefined
function authFor(env: Env) {
  if (!env.FREEBUFF_CLIENT_ID) return null
  const key = `${env.FREEBUFF_CLIENT_ID}|${env.FREEBUFF_ISSUER}|${env.APP_ORIGIN}`
  if (cached?.key !== key)
    cached = {
      key,
      auth: createFreebuffAuth({
        clientId: env.FREEBUFF_CLIENT_ID,
        issuer: env.FREEBUFF_ISSUER,
        baseUrl: env.APP_ORIGIN,
        allowInsecureLocalhost: env.APP_ORIGIN.startsWith('http://127.0.0.1:'),
      }),
    }
  return cached.auth
}
function housePlayer(env: Env): Player {
  return { id: 'house', name: houseName(env), sub: null, bot: true }
}
function houseToMove(game: Game) {
  if (game.status !== 'playing') return false
  const side = game.fen.split(' ')[1] === 'w' ? game.white : game.black
  return side?.id === 'house'
}
const app = new Hono<Context>()
app.use(
  '/api/*',
  bodyLimit({
    maxSize: 4096,
    onError: (c) => c.json({ error: 'Request too large.' }, 413),
  }),
)
app.use('/api/*', async (c, next) => {
  c.header('Cache-Control', 'private, no-store')
  if (!c.env.DB || !c.env.APP_ORIGIN)
    return c.json({ error: 'The game database is not connected.' }, 503)
  if (
    c.req.method !== 'GET' &&
    !isSameOriginRequest(c.req.raw, c.env.APP_ORIGIN)
  )
    return c.json({ error: 'Cross-origin request refused.' }, 403)
  if (
    c.req.method !== 'GET' &&
    !c.req.header('content-type')?.startsWith('application/json')
  )
    return c.json({ error: 'Send JSON.' }, 415)
  if (Number(c.req.header('content-length') ?? 0) > 4096)
    return c.json({ error: 'Request too large.' }, 413)
  await initialize(c.env.DB)
  const token = getCookie(
    c,
    c.env.APP_ORIGIN.startsWith('https:') ? '__Host-nyrook' : 'nyrook-local',
  )
  const stored =
    token && /^[a-f0-9]{64}$/.test(token)
      ? await c.env.DB.prepare(
          'SELECT id, name FROM players WHERE token_hash = ? AND expires_at > ?',
        )
          .bind(await hash(token), Date.now())
          .first<{ id: string; name: string }>()
      : null
  const user = await authFor(c.env)?.getUser(c.req.raw)
  if (stored)
    c.set('player', {
      ...stored,
      name: user?.name?.slice(0, 40) || stored.name,
      sub: user?.sub ?? null,
    })
  else if (c.req.path !== '/api/session')
    return c.json({ error: 'Refresh to join as a guest.' }, 401)
  await next()
})
app.post('/api/session', async (c) => {
  let player = c.get('player')
  const user = await authFor(c.env)?.getUser(c.req.raw)
  if (!player) {
    const token = Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) =>
      b.toString(16).padStart(2, '0'),
    ).join('')
    player = {
      id: crypto.randomUUID(),
      name:
        user?.name?.slice(0, 40) ||
        `Guest ${Math.floor(1000 + Math.random() * 9000)}`,
      sub: user?.sub ?? null,
    }
    await c.env.DB.prepare(
      'INSERT INTO players (id, token_hash, name, expires_at) VALUES (?, ?, ?, ?)',
    )
      .bind(
        player.id,
        await hash(token),
        player.name,
        Date.now() + 30 * 86400000,
      )
      .run()
    const secure = c.env.APP_ORIGIN.startsWith('https:')
    setCookie(c, secure ? '__Host-nyrook' : 'nyrook-local', token, {
      httpOnly: true,
      secure,
      sameSite: 'Lax',
      path: '/',
      maxAge: 30 * 86400,
    })
  }
  return c.json({
    name: player.name,
    signedIn: !!user,
    authEnabled: !!c.env.FREEBUFF_CLIENT_ID,
    realtime: !!c.env.REALTIME,
    ai: houseConfigured(c.env),
    aiName: houseName(c.env),
  })
})
app.get('/api/games', async (c) => {
  const rows = await c.env.DB.prepare(
    'SELECT state FROM games WHERE status = ? AND public = 1 AND created_at > ? ORDER BY created_at DESC LIMIT 20',
  )
    .bind('waiting', Date.now() - 1800000)
    .all<{ state: string }>()
  return c.json(
    rows.results.map((row) =>
      view(JSON.parse(row.state), c.get('player'), Date.now()),
    ),
  )
})
app.get('/api/history', async (c) => {
  const player = c.get('player')
  const rows = await c.env.DB.prepare(
    'SELECT state FROM games WHERE ((white_id = ? AND white_sub IS NULL) OR (black_id = ? AND black_sub IS NULL) OR white_sub = ? OR black_sub = ?) ORDER BY created_at DESC LIMIT 50',
  )
    .bind(player.id, player.id, player.sub, player.sub)
    .all<{ state: string }>()
  const games = rows.results.map((row) => {
    const game = JSON.parse(row.state) as Game
    const id =
      player.sub && game.white?.sub === player.sub
        ? game.white.id
        : player.sub && game.black?.sub === player.sub
          ? game.black.id
          : player.id
    return view(game, { ...player, id }, Date.now())
  })
  // Aggregate completed games for this authenticated account, with indexed predicates.
  const stats = player.sub
    ? await c.env.DB.prepare(
        `SELECT COUNT(*) AS played, SUM(CASE WHEN (white_sub = ? AND json_extract(state, '$.result') = '1-0') OR (black_sub = ? AND json_extract(state, '$.result') = '0-1') THEN 1 ELSE 0 END) AS wins, SUM(CASE WHEN json_extract(state, '$.result') = '½-½' THEN 1 ELSE 0 END) AS draws FROM games WHERE status = 'finished' AND (white_sub = ? OR black_sub = ?)`,
      )
        .bind(player.sub, player.sub, player.sub, player.sub)
        .first()
    : null
  return c.json({ games, stats })
})
// Modes: online (human vs human), agent (human vs your AI token), agents
// (AI vs AI) and house (human vs the server's NyRook AI).
app.post('/api/games', async (c) => {
  const body = await c.req.json<{
    minutes: number
    increment: number
    public: boolean
    color: string
    mode?: string
    name?: string
  }>()
  const mode = body.mode ?? 'online'
  if (
    !CONTROLS.some(
      (t) => t.minutes === body.minutes && t.increment === body.increment,
    ) ||
    typeof body.public !== 'boolean' ||
    !['w', 'b', 'random'].includes(body.color) ||
    !['online', 'agent', 'agents', 'house'].includes(mode)
  )
    return c.json({ error: 'Choose a time control and a side.' }, 400)
  if (mode === 'house' && !houseConfigured(c.env))
    return c.json({ error: 'NyRook AI is not configured on this server.' }, 503)
  const player = c.get('player')
  const admitted = await c.env.DB.prepare(
    'UPDATE players SET last_create = ? WHERE id = ? AND last_create < ?',
  )
    .bind(Date.now(), player.id, Date.now() - 5000)
    .run()
  if (!admitted.meta.changes)
    return c.json({ error: 'Wait a moment before creating another game.' }, 429)
  if (mode !== 'agents') {
    const active = await c.env.DB.prepare(
      "SELECT id FROM games WHERE status IN ('waiting', 'playing') AND (white_id = ? OR black_id = ?) AND created_at > ? LIMIT 5",
    )
      .bind(player.id, player.id, Date.now() - 86400000)
      .all()
    if (active.results.length >= 5)
      return c.json({ error: 'Finish or cancel an existing game first.' }, 409)
  }
  const now = Date.now()
  const color: Color =
    body.color === 'random'
      ? Math.random() < 0.5
        ? 'w'
        : 'b'
      : (body.color as Color)
  const options = {
    minutes: body.minutes,
    increment: body.increment,
    public: body.public && mode === 'online',
    color,
  }
  const name = (body.name ?? '').trim().slice(0, 40)
  const tokens: { seat: Color; name: string; token: string }[] = []
  let game: Game
  if (mode === 'agents') {
    game = newGame(null, options, now)
    game.locked = ['w', 'b']
    await insertGame(c.env.DB, game)
    for (const seat of ['w', 'b'] as const) {
      const label = seat === 'w' ? 'White' : 'Black'
      tokens.push(
        await issueAgentToken(
          c.env.DB,
          game,
          seat,
          name ? `${name} (${label})` : `AI (${label})`,
        ),
      )
    }
  } else if (mode === 'agent') {
    game = newGame(player, options, now)
    const seat: Color = color === 'w' ? 'b' : 'w'
    game.locked = [seat]
    await insertGame(c.env.DB, game)
    tokens.push(
      await issueAgentToken(c.env.DB, game, seat, name || 'Your AI'),
    )
  } else if (mode === 'house') {
    game = newGame(player, options, now)
    if (color === 'w') game.black = housePlayer(c.env)
    else game.white = housePlayer(c.env)
    game.status = 'playing'
    game.tickAt = now
    await insertGame(c.env.DB, game)
    if (houseToMove(game))
      c.executionCtx.waitUntil(driveHouse(c.env, game.id))
  } else {
    game = newGame(player, options, now)
    await insertGame(c.env.DB, game)
  }
  return c.json(
    {
      ...view(game, player, now),
      ...(tokens.length ? { tokens } : {}),
    },
    201,
  )
})
app.get('/api/games/:id', async (c) => {
  let game = await load(c.env.DB, c.req.param('id'))
  if (!game) return c.json({ error: 'Game not found.' }, 404)
  const settled = settleClock(game, Date.now())
  if (settled !== game) {
    try {
      game = await save(c.env.DB, game, settled)
      c.executionCtx.waitUntil(broadcast(c.env, game))
      if (game.status === 'finished')
        c.executionCtx.waitUntil(recordGame(c.env, game))
    } catch (error) {
      if (!(error instanceof GameError)) throw error
      game = (await load(c.env.DB, game.id))!
    }
  }
  // House replies are driven by the clients' normal polling, so a game does not
  // need a background worker to keep moving.
  if (houseToMove(game)) c.executionCtx.waitUntil(driveHouse(c.env, game.id))
  return c.json(view(game, c.get('player'), Date.now()))
})
app.post('/api/games/:id/:action', async (c) => {
  const game = await load(c.env.DB, c.req.param('id'))
  if (!game) return c.json({ error: 'Game not found.' }, 404)
  const player = c.get('player'),
    action = c.req.param('action'),
    now = Date.now()
  const body = await c.req.json<{
    revision?: number
    from?: string
    to?: string
    promotion?: string
  }>()
  const actor = seatFor(game, player.id) ? player.id : ''
  const seat = seatFor(game, actor)
  let next: Game
  if (action === 'join') next = actor ? game : joinGame(game, player, now)
  else {
    if (!seat)
      return c.json({ error: 'Only the players can change this game.' }, 403)
    if (body.revision !== game.revision)
      return c.json({ error: 'The board changed. Try again.' }, 409)
    next = settleClock(game, now)
    if (next === game) {
      if (action === 'cancel' && game.status === 'waiting')
        next = { ...game, status: 'cancelled' }
      else if (game.status !== 'playing')
        return c.json({ error: 'This game is not in play.' }, 409)
      else if (action === 'move')
        next = moveGame(
          game,
          actor,
          body.from ?? '',
          body.to ?? '',
          body.promotion,
          now,
        )
      else if (action === 'resign')
        next = finish(game, seat === 'w' ? '0-1' : '1-0', 'Resignation', now)
      else if (action === 'draw')
        next =
          game.drawOffer && game.drawOffer !== seat
            ? finish(game, '½-½', 'Draw agreed', now)
            : { ...game, drawOffer: seat }
      else if (action === 'decline') next = { ...game, drawOffer: null }
      else return c.json({ error: 'Unknown action.' }, 400)
    }
  }
  if (next !== game) next = await save(c.env.DB, game, next)
  c.executionCtx.waitUntil(broadcast(c.env, next))
  if (next.status === 'finished' && game.status !== 'finished')
    c.executionCtx.waitUntil(recordGame(c.env, next))
  if (houseToMove(next)) c.executionCtx.waitUntil(driveHouse(c.env, next.id))
  return c.json(view(next, player, Date.now()))
})
app.post('/api/realtime/ticket', async (c) => {
  if (!c.env.REALTIME) return c.json({ error: 'Realtime unavailable.' }, 503)
  const { room } = await c.req.json<{ room: string }>()
  if (typeof room !== 'string' || !room.startsWith('game:'))
    return c.json({ error: 'Invalid room.' }, 400)
  const game = await load(c.env.DB, room.slice(5))
  if (!game || !seatFor(game, c.get('player').id))
    return c.json({ error: 'Join the game first.' }, 403)
  return c.json(
    await createRealtimeTicket(c.env, {
      room: `game:${game.id}`,
      userId: c.get('player').id,
      origin: c.env.APP_ORIGIN,
      publish: false,
      presence: true,
    }),
  )
})
// Bring-your-own-AI: a stateless Streamable HTTP MCP endpoint. Each seat is
// authorised by its own bearer token, so any MCP client can play.
app.all(
  '/mcp',
  bodyLimit({
    maxSize: 16384,
    onError: (c) => c.json({ error: 'Request too large.' }, 413),
  }),
  (c) => handleMcp(c.req.raw, c.env, c.executionCtx),
)
app.onError((error, c) => {
  if (error instanceof GameError) return c.json({ error: error.message }, 409)
  if (error instanceof SyntaxError)
    return c.json({ error: 'Invalid request.' }, 400)
  console.error('Chess request failed', error.name)
  return c.json({ error: 'Could not complete that request. Try again.' }, 500)
})
app.notFound((c) =>
  c.req.path.startsWith('/auth/')
    ? c.json(
        {
          error: 'Sign in with Freebuff has not been enabled for this preview.',
        },
        503,
      )
    : c.req.path.startsWith('/api/')
      ? c.json({ error: 'Not found.' }, 404)
      : c.env.ASSETS.fetch(c.req.raw),
)
export default {
  fetch(request: Request, env: Env, ctx: ExecutionContext) {
    const handler = (req: Request) => Promise.resolve(app.fetch(req, env, ctx))
    return authFor(env)?.wrap(handler)(request) ?? handler(request)
  },
}

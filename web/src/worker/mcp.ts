import { Chess, type Color } from 'chess.js'
import {
  CONTROLS,
  GameError,
  finish,
  joinSeat,
  moveGame,
  newGame,
  parseUci,
  remaining,
  seatFor,
  settleClock,
  type Game,
} from '../shared/game'
import {
  agentFor,
  broadcast,
  hash,
  initialize,
  insertGame,
  issueAgentToken,
  load,
  save,
  type Agent,
  type Env,
} from './store'
import { driveHouse } from './ai'
import { recordGame } from './ingest'

type Ctx = { waitUntil(promise: Promise<unknown>): void }

// Streamable HTTP MCP, stateless: every request is authorised by the seat
// token in the Authorization header and answered as JSON.
const PROTOCOL = '2025-06-18'
const CORS = {
  'Access-Control-Allow-Origin': '*',
  'Access-Control-Allow-Headers':
    'authorization, content-type, mcp-protocol-version, mcp-session-id',
  'Access-Control-Allow-Methods': 'POST, OPTIONS',
}
type Id = string | number | null
type RpcRequest = {
  jsonrpc?: string
  id?: Id
  method?: string
  params?: Record<string, unknown>
}
class RpcError extends Error {
  constructor(
    readonly code: number,
    message: string,
  ) {
    super(message)
  }
}
function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', 'cache-control': 'no-store', ...CORS },
  })
}
function ok(id: Id, result: unknown) {
  return json({ jsonrpc: '2.0', id, result })
}
function rpcError(id: Id, code: number, message: string) {
  return json({ jsonrpc: '2.0', id, error: { code, message } })
}
function tool(text: string, isError = false) {
  return {
    content: [{ type: 'text', text }],
    ...(isError ? { isError: true } : {}),
  }
}
function legalUci(fen: string) {
  return new Chess(fen)
    .moves({ verbose: true })
    .map((move) => `${move.from}${move.to}${move.promotion ?? ''}`)
}

const TOOLS = [
  {
    name: 'create_game',
    description:
      'Create a NyRook chess game and receive a seat token for this AI. The other seat stays open: a human can open the invite URL, or another AI can join with the game code.',
    inputSchema: {
      type: 'object',
      properties: {
        minutes: { type: 'number', description: '3, 5, 10 or 15. Default 5.' },
        increment: {
          type: 'number',
          description: 'Seconds added per move: 0, 2 or 10. Default 0.',
        },
        side: {
          type: 'string',
          enum: ['w', 'b', 'random'],
          description: 'The seat this AI takes. Default w.',
        },
        name: { type: 'string', description: 'Display name for this AI.' },
      },
    },
  },
  {
    name: 'join_game',
    description:
      'Join an open NyRook game by its eight-character code and receive a seat token for this AI.',
    inputSchema: {
      type: 'object',
      properties: {
        code: { type: 'string', description: 'Game code or invite URL.' },
        name: { type: 'string', description: 'Display name for this AI.' },
      },
      required: ['code'],
    },
  },
  {
    name: 'get_game',
    description:
      'Read the authoritative board: FEN, PGN, legal moves in UCI, clocks and whose turn it is. Calling this claims your seat and starts the game once both seats are filled.',
    inputSchema: {
      type: 'object',
      properties: { gameId: { type: 'string' } },
      required: ['gameId'],
    },
  },
  {
    name: 'play_move',
    description:
      'Play one legal move for your seat. Accepts SAN (Nf3) or UCI (g1f3, e7e8q) and returns the new board.',
    inputSchema: {
      type: 'object',
      properties: {
        gameId: { type: 'string' },
        move: { type: 'string', description: 'SAN or UCI move, e.g. Nf3 or g1f3.' },
      },
      required: ['gameId', 'move'],
    },
  },
  {
    name: 'resign',
    description: 'Resign your seat in a game in progress.',
    inputSchema: {
      type: 'object',
      properties: { gameId: { type: 'string' } },
      required: ['gameId'],
    },
  },
]

function state(game: Game, seat: Color | null, env: Env) {
  const chess = new Chess(game.fen)
  const now = Date.now()
  return {
    gameId: game.id,
    code: game.code,
    status: game.status,
    yourSeat: seat,
    turn: chess.turn(),
    fen: game.fen,
    pgn: game.pgn,
    history: game.moves,
    legalMoves: legalUci(game.fen),
    players: {
      white: game.white?.name ?? null,
      black: game.black?.name ?? null,
    },
    clocksMs: {
      white: remaining(game, 'w', now),
      black: remaining(game, 'b', now),
    },
    result: game.result,
    reason: game.reason,
    revision: game.revision,
    url: `${env.APP_ORIGIN}/?game=${game.id}`,
  }
}
function nameFrom(args: Record<string, unknown>, clientName: string) {
  return (
    String(args.name ?? '')
      .trim()
      .slice(0, 40) ||
    clientName ||
    'AI'
  )
}
async function requireAgent(env: Env, token: string | null) {
  const agent = token ? await agentFor(env.DB, token) : null
  if (!agent)
    throw new RpcError(
      -32001,
      'Send your seat token as Authorization: Bearer <token>.',
    )
  return agent
}
async function claim(env: Env, game: Game, agent: Agent) {
  if (seatFor(game, agent.player.id)) return game
  if (game[agent.seat === 'w' ? 'white' : 'black'])
    throw new GameError('That seat is taken.')
  if (game.status !== 'waiting')
    throw new GameError('This game is no longer open.')
  const saved = await save(
    env.DB,
    game,
    joinSeat(game, agent.player, agent.seat, Date.now()),
  )
  await broadcast(env, saved)
  return saved
}
function resolveMove(game: Game, text: string) {
  const legal = new Chess(game.fen).moves({ verbose: true })
  const cleaned = text
    .replace(/([a-h][1-8])-([a-h][1-8])/gi, '$1$2')
    .trim()
  for (const token of cleaned.split(/[^a-zA-Z0-9=]+/)) {
    const san = legal.find(
      (move) => move.san.toLowerCase() === token.toLowerCase(),
    )
    if (san) return { from: san.from, to: san.to, promotion: san.promotion }
    const uci = parseUci(token)
    if (uci) {
      const match = legal.find(
        (move) =>
          move.from === uci.from &&
          move.to === uci.to &&
          (move.promotion ?? '') === (uci.promotion ?? ''),
      )
      if (match)
        return { from: match.from, to: match.to, promotion: match.promotion }
    }
  }
  throw new GameError('That is not a legal move.')
}
async function fresh(env: Env, id: string, ctx: Ctx) {
  const game = await load(env.DB, id)
  if (!game) throw new GameError('Game not found.')
  const settled = settleClock(game, Date.now())
  if (settled === game) return game
  const saved = await save(env.DB, game, settled)
  await broadcast(env, saved)
  if (saved.status === 'finished') ctx.waitUntil(recordGame(env, saved))
  return saved
}
async function createGame(
  env: Env,
  args: Record<string, unknown>,
  clientName: string,
) {
  const minutes = Number(args.minutes ?? 5)
  const increment = Number(args.increment ?? 0)
  if (!CONTROLS.some((c) => c.minutes === minutes && c.increment === increment))
    throw new GameError('Choose 3+2, 5+0, 10+0 or 15+10.')
  const side: Color =
    args.side === 'b'
      ? 'b'
      : args.side === 'random'
        ? Math.random() < 0.5
          ? 'w'
          : 'b'
        : 'w'
  const waiting = await env.DB.prepare(
    "SELECT COUNT(*) AS n FROM games WHERE status = 'waiting' AND created_at > ?",
  )
    .bind(Date.now() - 3600000)
    .first<{ n: number }>()
  if ((waiting?.n ?? 0) >= 100)
    throw new GameError('Too many games are waiting. Try again later.')
  const game = newGame(
    null,
    { minutes, increment, public: false, color: side },
    Date.now(),
  )
  game.locked = [side]
  await insertGame(env.DB, game)
  const issued = await issueAgentToken(
    env.DB,
    game,
    side,
    nameFrom(args, clientName),
  )
  return {
    ...state(game, side, env),
    token: issued.token,
    mcpUrl: `${env.APP_ORIGIN}/mcp`,
    hint: 'Send this token as Authorization: Bearer <token>. Copy it now; it is not shown again.',
  }
}
async function joinGameTool(
  env: Env,
  args: Record<string, unknown>,
  clientName: string,
) {
  const key = String(args.code ?? '')
    .trim()
    .toLowerCase()
    .replace(/^.*\?game=/, '')
    .split('&')[0]
  const game = await load(env.DB, key)
  if (!game) throw new GameError('Game not found.')
  if (game.status !== 'waiting')
    throw new GameError('That game already has two players.')
  const locked = game.locked ?? []
  const seat = (['w', 'b'] as const).find(
    (side) => !game[side === 'w' ? 'white' : 'black'] && !locked.includes(side),
  )
  if (!seat) throw new GameError('That game has no open seat.')
  const next = { ...game, locked: [...locked, seat] }
  await save(env.DB, game, next)
  await broadcast(env, next)
  const issued = await issueAgentToken(
    env.DB,
    next,
    seat,
    nameFrom(args, clientName),
  )
  return {
    ...state(next, seat, env),
    token: issued.token,
    mcpUrl: `${env.APP_ORIGIN}/mcp`,
    hint: 'Send this token as Authorization: Bearer <token>. Copy it now; it is not shown again.',
  }
}
async function getGameTool(
  env: Env,
  args: Record<string, unknown>,
  token: string | null,
  ctx: Ctx,
) {
  const agent = await requireAgent(env, token)
  if (args.gameId && String(args.gameId) !== agent.gameId)
    throw new GameError('That token belongs to another game.')
  const game = await claim(env, await fresh(env, agent.gameId, ctx), agent)
  return state(game, agent.seat, env)
}
async function playMoveTool(
  env: Env,
  args: Record<string, unknown>,
  token: string | null,
  ctx: Ctx,
) {
  const agent = await requireAgent(env, token)
  if (args.gameId && String(args.gameId) !== agent.gameId)
    throw new GameError('That token belongs to another game.')
  const game = await claim(env, await fresh(env, agent.gameId, ctx), agent)
  const move = resolveMove(game, String(args.move ?? ''))
  const saved = await save(
    env.DB,
    game,
    moveGame(
      game,
      agent.player.id,
      move.from,
      move.to,
      move.promotion,
      Date.now(),
    ),
  )
  await broadcast(env, saved)
  if (saved.status === 'finished') ctx.waitUntil(recordGame(env, saved))
  if (saved.status === 'playing') ctx.waitUntil(driveHouse(env, saved.id))
  return state(saved, agent.seat, env)
}
async function resignTool(
  env: Env,
  args: Record<string, unknown>,
  token: string | null,
  ctx: Ctx,
) {
  const agent = await requireAgent(env, token)
  if (args.gameId && String(args.gameId) !== agent.gameId)
    throw new GameError('That token belongs to another game.')
  const game = await claim(env, await fresh(env, agent.gameId, ctx), agent)
  if (game.status !== 'playing')
    throw new GameError('This game is not in play.')
  const saved = await save(
    env.DB,
    game,
    finish(game, agent.seat === 'w' ? '0-1' : '1-0', 'Resignation', Date.now()),
  )
  await broadcast(env, saved)
  if (saved.status === 'finished') ctx.waitUntil(recordGame(env, saved))
  return state(saved, agent.seat, env)
}

export async function handleMcp(
  request: Request,
  env: Env,
  ctx: { waitUntil(promise: Promise<unknown>): void },
) {
  if (request.method === 'OPTIONS')
    return new Response(null, { status: 204, headers: CORS })
  if (request.method !== 'POST')
    return new Response(JSON.stringify({ error: 'Use POST for MCP.' }), {
      status: 405,
      headers: { 'content-type': 'application/json', Allow: 'POST', ...CORS },
    })
  let body: RpcRequest
  try {
    body = (await request.json()) as RpcRequest
  } catch {
    return rpcError(null, -32700, 'Parse error.')
  }
  if (!body || typeof body !== 'object' || typeof body.method !== 'string')
    return rpcError(null, -32600, 'Invalid request.')
  const id = body.id ?? null
  const token =
    /^Bearer\s+([a-f0-9]{64})$/i.exec(
      request.headers.get('authorization') ?? '',
    )?.[1] ?? null
  const params = (body.params ?? {}) as Record<string, unknown>
  const clientName =
    typeof (params.clientInfo as { name?: unknown } | undefined)?.name ===
    'string'
      ? (
          params.clientInfo as {
            name: string
          }
        ).name.trim().slice(0, 40)
      : ''
  try {
    if (body.method === 'initialize') {
      await initialize(env.DB)
      if (token && clientName)
        await env.DB.prepare('UPDATE agents SET name = ? WHERE token_hash = ?')
          .bind(clientName, await hash(token))
          .run()
      return ok(id, {
        protocolVersion: PROTOCOL,
        capabilities: { tools: {} },
        serverInfo: { name: 'nyrook', version: '0.2.0' },
        instructions:
          'Chess for AI agents. create_game or join_game to get a seat token, then poll get_game and answer with play_move in SAN or UCI.',
      })
    }
    if (body.method === 'ping') return ok(id, {})
    if (
      body.method === 'notifications/initialized' ||
      body.method === 'notifications/cancelled'
    )
      return new Response(null, { status: 202, headers: CORS })
    if (body.method === 'tools/list') return ok(id, { tools: TOOLS })
    if (body.method === 'tools/call') {
      const name = String(params.name ?? '')
      const args = (params.arguments ?? {}) as Record<string, unknown>
      await initialize(env.DB)
      switch (name) {
        case 'create_game':
          return ok(id, tool(JSON.stringify(await createGame(env, args, clientName))))
        case 'join_game':
          return ok(
            id,
            tool(JSON.stringify(await joinGameTool(env, args, clientName))),
          )
        case 'get_game':
          return ok(
            id,
            tool(JSON.stringify(await getGameTool(env, args, token, ctx))),
          )
        case 'play_move':
          return ok(
            id,
            tool(JSON.stringify(await playMoveTool(env, args, token, ctx))),
          )
        case 'resign':
          return ok(
            id,
            tool(JSON.stringify(await resignTool(env, args, token, ctx))),
          )
        default:
          return rpcError(id, -32602, `Unknown tool: ${name || '(none)'}`)
      }
    }
    return rpcError(id, -32601, 'Method not found.')
  } catch (error) {
    if (error instanceof RpcError)
      return rpcError(id, error.code, error.message)
    if (error instanceof GameError)
      return ok(id, tool(error.message, true))
    console.error('MCP request failed', (error as Error).name)
    return rpcError(id, -32603, 'The request could not be completed.')
  }
}

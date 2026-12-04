import { Chess } from 'chess.js'
import {
  GameError,
  moveGame,
  parseUci,
  type Game,
} from '../shared/game'
import { broadcast, load, save, type Env } from './store'
import { recordGame } from './ingest'

export function houseName(env: Env) {
  return env.AI_NAME?.trim().slice(0, 40) || 'NyRook AI'
}
export function houseConfigured(env: Env) {
  return !!(
    env.AI_MCP_URL ||
    (env.AI_BASE_URL && env.AI_MODEL && env.AI_API_KEY)
  )
}
type Move = { from: string; to: string; promotion?: string }

function legalUci(fen: string) {
  return new Chess(fen)
    .moves({ verbose: true })
    .map((move) => `${move.from}${move.to}${move.promotion ?? ''}`)
}
function prompt(game: Game) {
  const chess = new Chess(game.fen)
  const color = chess.turn() === 'w' ? 'White' : 'Black'
  const history = game.moves
    .map((move, index) =>
      index % 2 === 0 ? `${index / 2 + 1}. ${move}` : move,
    )
    .join(' ')
  return [
    `You are playing chess as ${color}.`,
    'Reply with exactly one legal move in UCI, for example e2e4 or e7e8q. No other text.',
    `FEN: ${game.fen}`,
    `Legal moves: ${legalUci(game.fen).join(' ')}`,
    history && `Moves: ${history}`,
  ]
    .filter(Boolean)
    .join('\n')
}
function pick(content: string, fen: string): Move | null {
  const legal = new Chess(fen).moves({ verbose: true })
  for (const token of content.split(/[^a-zA-Z0-9=]+/)) {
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
  return null
}

// The house seat can be backed by any OpenAI-compatible chat endpoint, so a
// self-hosted or fine-tuned model works without changing this app.
async function fromModel(env: Env, game: Game) {
  const base = env.AI_BASE_URL!.replace(/\/+$/, '')
  const response = await fetch(`${base}/chat/completions`, {
    method: 'POST',
    headers: {
      'content-type': 'application/json',
      authorization: `Bearer ${env.AI_API_KEY}`,
    },
    body: JSON.stringify({
      model: env.AI_MODEL,
      messages: [
        {
          role: 'system',
          content:
            'You are a strong chess player. Reply with one legal UCI move only.',
        },
        { role: 'user', content: prompt(game) },
      ],
      temperature: 0,
      max_tokens: 32,
    }),
    signal: AbortSignal.timeout(20000),
  })
  if (!response.ok)
    throw new Error(`The model answered ${response.status}.`)
  const data = (await response.json()) as {
    choices?: { message?: { content?: unknown } }[]
  }
  const content = data.choices?.[0]?.message?.content
  if (typeof content !== 'string')
    throw new Error('The model returned no move.')
  const move = pick(content, game.fen)
  if (!move) throw new Error('The model returned an unusable move.')
  return move
}

type JsonRpc = { result?: unknown; error?: { message?: string } }
async function rpc(
  url: string,
  headers: Record<string, string>,
  body: unknown,
) {
  const response = await fetch(url, {
    method: 'POST',
    headers,
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(20000),
  })
  const text = await response.text()
  if (!response.ok)
    throw new Error(`The MCP server answered ${response.status}.`)
  if (!text.trim()) return { response, message: {} as JsonRpc }
  const type = response.headers.get('content-type') ?? ''
  const payload = type.includes('text/event-stream')
    ? text.split(/\r?\n/).find((line) => line.startsWith('data:'))?.slice(5)
    : text
  if (!payload) throw new Error('The MCP server returned no data.')
  return { response, message: JSON.parse(payload.trim()) as JsonRpc }
}

// Outbound MCP: the configured server exposes a `choose_move` tool.
async function fromServer(env: Env, game: Game) {
  const url = env.AI_MCP_URL!
  const headers: Record<string, string> = {
    'content-type': 'application/json',
    accept: 'application/json, text/event-stream',
    ...(env.AI_MCP_TOKEN
      ? { authorization: `Bearer ${env.AI_MCP_TOKEN}` }
      : {}),
  }
  const init = await rpc(url, headers, {
    jsonrpc: '2.0',
    id: 1,
    method: 'initialize',
    params: {
      protocolVersion: '2025-06-18',
      capabilities: {},
      clientInfo: { name: 'nyrook', version: '0.2.0' },
    },
  })
  if (init.message.error)
    throw new Error(
      init.message.error.message || 'The MCP server rejected the handshake.',
    )
  const session = init.response.headers.get('mcp-session-id')
  if (session) headers['mcp-session-id'] = session
  await rpc(url, headers, {
    jsonrpc: '2.0',
    method: 'notifications/initialized',
  })
  const call = await rpc(url, headers, {
    jsonrpc: '2.0',
    id: 2,
    method: 'tools/call',
    params: {
      name: 'choose_move',
      arguments: {
        fen: game.fen,
        pgn: game.pgn,
        history: game.moves,
        legalMoves: legalUci(game.fen),
      },
    },
  })
  if (call.message.error)
    throw new Error(
      call.message.error.message || 'The MCP server refused the move.',
    )
  const content = (
    call.message.result as
      | { content?: { type?: string; text?: string }[] }
      | undefined
  )?.content
  const text = content?.find((part) => part.type === 'text')?.text
  if (!text) throw new Error('The MCP server returned no move.')
  const move = pick(text, game.fen)
  if (!move) throw new Error('The MCP server returned an unusable move.')
  return move
}

async function chooseMove(env: Env, game: Game) {
  return env.AI_MCP_URL ? fromServer(env, game) : fromModel(env, game)
}

// Called after a request that may leave the house on move. It plays at most a
// few moves so a long game is driven by the clients' normal snapshots.
export async function driveHouse(env: Env, gameId: string) {
  try {
    for (let attempt = 0; attempt < 4; attempt++) {
      const game = await load(env.DB, gameId)
      if (!game || game.status !== 'playing') return
      const color = game.fen.split(' ')[1] === 'w' ? game.white : game.black
      if (!color?.bot || color.id !== 'house') return
      const move = await chooseMove(env, game)
      const next = moveGame(
        game,
        'house',
        move.from,
        move.to,
        move.promotion,
        Date.now(),
      )
      try {
        const saved = await save(env.DB, game, next)
        await broadcast(env, saved)
        if (saved.status === 'finished') await recordGame(env, saved)
      } catch (error) {
        if (error instanceof GameError) continue
        throw error
      }
    }
  } catch (error) {
    console.warn('House AI could not move', (error as Error).message)
  }
}

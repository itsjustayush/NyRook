import { describe, expect, test, afterEach } from 'bun:test'
import { newGame, joinGame, finish, moveGame, type Game } from '../src/shared/game'
import { ingestUrl, pgnDocument, recordGame } from '../src/worker/ingest'
import type { Env } from '../src/worker/store'

const white = { id: 'white', name: 'Ayush "A"', sub: null }
const black = { id: 'black', name: 'NychieChess', sub: null }

function finished(): Game {
  let game = joinGame(
    newGame(white, { minutes: 5, increment: 0, public: false, color: 'w' }, 1000),
    black,
    2000,
  )
  game = moveGame(game, 'white', 'e2', 'e4', undefined, 3000)
  return finish(game, '1-0', 'Resignation', 4000)
}

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

describe('ingest', () => {
  test('derives the dataset endpoint from the model endpoint', () => {
    expect(ingestUrl({ AI_BASE_URL: 'http://127.0.0.1:8080/v1' } as Env)).toBe(
      'http://127.0.0.1:8080/api/chess/pgn/ingest',
    )
    expect(ingestUrl({ AI_BASE_URL: 'https://ai.test/v1/' } as Env)).toBe(
      'https://ai.test/api/chess/pgn/ingest',
    )
    expect(
      ingestUrl({
        AI_BASE_URL: 'http://127.0.0.1:8080/v1',
        AI_INGEST_URL: 'http://dataset.test/ingest',
      } as Env),
    ).toBe('http://dataset.test/ingest')
    expect(ingestUrl({} as Env)).toBeNull()
  })

  test('builds a complete PGN document with tags and a result token', () => {
    const pgn = pgnDocument(finished(), 'http://127.0.0.1:5184')
    expect(pgn).toContain('[White "Ayush A"]')
    expect(pgn).toContain('[Black "NychieChess"]')
    expect(pgn).toContain('[Result "1-0"]')
    expect(pgn).toContain('[TimeControl "300+0"]')
    expect(pgn).toContain('[Termination "Resignation"]')
    expect(pgn.trim().endsWith('1-0')).toBe(true)
    expect(pgn).toContain('1. e4')
  })

  test('posts once, then skips a game that was already claimed', async () => {
    const calls: { url: string; init: RequestInit }[] = []
    globalThis.fetch = (async (url: string, init: RequestInit) => {
      calls.push({ url, init })
      return new Response('{"ingested":true}', { status: 200 })
    }) as unknown as typeof fetch

    let claimed = 0
    const db = {
      prepare: () => ({
        bind: () => ({
          run: async () => {
            const first = claimed++ === 0
            return { meta: { changes: first ? 1 : 0 } }
          },
        }),
      }),
    }
    const env = {
      DB: db,
      APP_ORIGIN: 'http://127.0.0.1:5184',
      AI_BASE_URL: 'http://127.0.0.1:8080/v1',
      AI_API_KEY: 'secret',
    } as unknown as Env

    await recordGame(env, finished())
    await recordGame(env, finished())

    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://127.0.0.1:8080/api/chess/pgn/ingest')
    expect(calls[0].init.headers).toMatchObject({
      authorization: 'Bearer secret',
      'content-type': 'application/json',
    })
    const body = JSON.parse(String(calls[0].init.body))
    expect(body.source).toBe('nyrook')
    expect(body.pgn).toContain('[Result "1-0"]')
  })

  test('does nothing without a finished result or credentials', async () => {
    let prepared = 0
    const env = {
      DB: {
        prepare: () => {
          prepared++
          return { bind: () => ({ run: async () => ({ meta: { changes: 1 } }) }) }
        },
      },
      APP_ORIGIN: 'http://127.0.0.1:5184',
      AI_BASE_URL: 'http://127.0.0.1:8080/v1',
    } as unknown as Env
    await recordGame(env, finished())
    expect(prepared).toBe(0)
    await recordGame(
      env,
      joinGame(
        newGame(white, { minutes: 5, increment: 0, public: false, color: 'w' }, 1),
        black,
        2,
      ),
    )
    expect(prepared).toBe(0)
  })
})

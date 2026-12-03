# NyRook — Chess Playground & BYO-AI Interface (Phase 2)

Open-source chess application and rules engine for **Project Nychie** (`NychieLab` tablet `CHESS` tab + web/mobile clients).

## Core Requirements
- **Modes**: Human vs Human, Human vs Stockfish (UCI), Human vs **NychieChess** (local neural policy/value engine), AI vs AI.
- **Rules Engine**: Complete legal move validation, FEN/PGN support, promotion, castling, en passant, and draw rules.
- **BYO-AI & Web Connector API**: External/local AI engines and web frontends query `NychieLabs` `/api/chess/*` and `/api/chess/nychiechess/move` with strict legality enforcement.
- **Zero UI Scraping**: No screen tapping or automated `chess.com` UI interaction.

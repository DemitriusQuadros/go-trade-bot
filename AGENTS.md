# AGENTS.md

How this project is actually developed, for any AI coding agent working in this repo (tool-agnostic — see
`CLAUDE.md` for Claude Code-specific technical reference and current architecture).

## The core pattern: spec-driven, agent-delegated development

Almost none of this codebase was written by a single agent working directly. The pattern, repeated across
four backend phases and one major frontend pivot:

1. **A `software-architect` agent** turns product requirements into a technical blueprint and, closer to
   implementation time, into detailed per-capability specs (Overview → Current Behavior with file:line
   references → Target Behavior with real signatures → numbered Given/When/Then Acceptance Criteria → Out
   of Scope → Dependencies). Specs are written to be implementable by a different agent with no
   conversation history — they must be self-contained.
2. **`go-backend-dev`/`frontend-specialist` agents** implement against those specs, usually in the
   background, often running in parallel when the backend and frontend halves of a feature are independent
   enough (they aren't fully independent — see "Cross-agent contracts" below).
3. **A coordinator (you, reading this)** does not trust either side's specs or implementation reports at
   face value. Every non-trivial claim in an agent's final report in this project's history has been
   spot-checked with a direct `grep`/`read` against the actual code before being treated as true. This has
   repeatedly caught real divergence: specs assuming an API shape that wasn't what got built, agents
   reporting a fix that only covered part of the actual bug, deviations from frozen interfaces, and outright
   contradicted decisions (see "Known current inconsistency" below).

**Do this too.** Don't assume an agent's own final-report summary is complete — check the actual diff.

## Where things live

`docs/` hosts the MkDocs Material documentation site (`docs/agents/`, `docs/api/`, `docs/architecture/`,
`docs/deploy/`, `docs/guides/`, `docs/trading/`, `docs/generated/strategy-authoring.md`) alongside
`docs/grafana/`. Local scratch/design specs under `docs/specs/`, `docs/prd/`, and `docs/superpowers/` are
gitignored. When picking up unfamiliar work, treat the actual code (and `CLAUDE.md`'s architecture section)
as the source of truth rather than any local design document.

```
.agents/workflows/*.md            Agent role definitions (software-architect, go-backend-dev,
                                   frontend-specialist, qa-specialist, product-manager-prd)
```

## Project history at a glance

1. **Phase 1** (live trading core, strategy plugin system) → **Phase 2** (backtesting, candle storage,
   observability) → **Phase 3** (multi-timeframe, position sizing, a full TUI built on `termui/v3`) →
   **Phase 4** (hyperparameter optimization, Monte Carlo, gRPC ML strategy adapter).
2. After Phase 3/4's TUI shipped and got real hands-on use, it was judged too limited — wrong medium
   entirely for how the bot is actually operated — and **removed outright** (not kept as a fallback, which
   was the first recommendation; overridden by explicit user decision).
3. A **web frontend** (React/TS/Vite, embedded into `cmd/api` via `go:embed`) was specced and built to
   replace it, reusing the entire existing REST API with zero backend changes for feature parity — one new
   requirement (bearer-token auth) was added deliberately, since a browser-reachable trading control plane
   has a materially different threat model than a TUI that requires shell access.

All of this has been merged into `master` (the old `refactor/full-rewrite` umbrella branch is retired);
ongoing work lands via feature/fix branches merged via PR into `master`.

## Cross-agent contracts — the recurring failure mode to watch for

When backend and frontend specs/implementation are split across two agents working concurrently, the
seam between them is where things break:
- Query parameter names, response field casing, and error shapes get guessed by whichever side writes
  first, then need reconciliation once the other side's real contract lands.
- The right process (used repeatedly in this project): each side flags its guesses explicitly
  ("reconcile against `backend-0X` once it exists"), and a reconciliation pass happens once both land —
  verified directly, not just re-summarized.
- Real examples from this project's history: the P&L history endpoint's query param name changed from a
  guessed `granularity=` to the actual `bucket=` (plus a required `symbol=` param neither side had
  originally scoped); `entities.Strategy`/`Signal` serializing as PascalCase JSON was caught only because
  someone checked the raw handler code, not the spec.

## Known safety-critical invariants — do not casually change these

This bot executes real trades with real money. Several deliberate, non-obvious safety decisions exist —
see `CLAUDE.md`'s "Safety notes" section for the mechanics. If a task seems to require relaxing one of
them (the dual-layer `Mode`/`MODE` guard, `CONFIRM_LIVE`, Testnet/Mode consistency, real exchange-side
stop-loss instead of software polling), treat that as a signal to stop and confirm with the user rather
than a normal refactor.

## Known outstanding issues

- **No frontend test suite** exists yet (`web/src/` has TypeScript typechecking and `check-i18n`, but no
  automated unit/component/E2E tests), unlike the backend's unit, contract, and `tests/e2e/real/` coverage.
- *(Resolved)* The frontend stack is standardized on `@tanstack/react-query` over `web/src/api/client.ts`,
  Tailwind CSS, and `lightweight-charts` (`recharts` and the old root patch scripts have been removed), and
  `config.example.yml` has been brought up to date with `internal/configuration/configuration.go`.

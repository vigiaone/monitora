# 0008. Reporting to vigia is queued per run; headless is serve without VIGIA_BASE_URL

- Status: Accepted
- Date: 2026-12-21

## Context

The template (go-app-template rule 12, goweb decision 0013) keeps reporting in `report.go`,
plugged in from its `init` hooks, queues what an app reports in the same transaction as the
change, and makes an installation headless with `panel: false` in the YAML. monitora reported
before the template had that shape, and its unit of change is different: it is not a web app
whose handlers change rows one by one, but a sweeper that runs from a timer, applies a whole
run's observations (`sweep.Apply`) and stops.

## Decision

- Reporting lives in `report.go` (renamed from `central.go`, a pure move) and stays called by
  `run` directly (`reportCentral` after a run, `reportQuiet` in the quiet window); no `init`
  hooks for now. *Changed in 2.9.3: it plugs in from `init` (see the update below).*
- What monitora reports is one item, `report.MonitoraStatus` under one key: the state of the
  fleet after a run, each run replacing the one before. It is queued once per run, after the
  state is written, and the run sends the queue. Not per change transaction: a run's changes
  are many keys at once, the platform wants the picture after the run (counts and every key
  that is not OK), and there is no daemon to send between runs, so what the platform did not
  take waits for the next run. A run in the quiet window measures nothing and still queues the
  stored state, so the platform hears from monitora every run.
- Headless is `serve` without `VIGIA_BASE_URL`: the read-only API (decision 0003), no sign-in,
  no panel, no writes. There is no `panel: false` key.

## Consequences

- One queued item per run, never a backlog of small changes; a lost run costs one picture.
- An app copying monitora must not copy this shape: new apps follow the template.
- Revisit when monitora gets a worker (decision 0009) or its config moves to the template's
  YAML-first shape: then reporting can plug in from `init` and headless can become the
  file's `panel: false`, with `VIGIA_BASE_URL` kept as the old way for one release.

## Update (2.9.3, 2026-12-21)

Reporting now plugs in from the `init` of its `report.go` files, as the template's rule 12
says: `run` calls the hooks `quietRuns` and `runEnds` at the same two places, and the settings
(`internal/config`, `internal/vfile`) and the queue table (`internal/state`) register the same
way. Nothing else here changes: one item per run, queued after the state is written and sent by
the run, and headless is still `serve` without `VIGIA_BASE_URL`.

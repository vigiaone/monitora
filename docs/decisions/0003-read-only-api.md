# 0003. A read-only API, tokens only, served apart from the run

- Status: Accepted (amended by 0006: with the panel on, a sign-in and three writes)
- Date: 2026-12-16

## Context

cve-watch, atualiza and updates speak one API style (open/gcn/goweb, decision 0009 there) and
are meant to call each other. vigia knows what is wrong in the fleet right now, but only said so
in messages to people. It has no sign-in and runs from a timer on a host, with the operator's
ssh keys.

## Decision

- `vigia serve` serves `/api/v1` in that style: hosts, problems, states, checks, acks, health,
  with `openapi.yaml` as the contract, embedded and checked against the routes by a test.
- It only reads what `run` stored, opening the database read-only per request. It never takes
  the run lock, measures, writes (not even to drop an expired ack) or sends, and it needs no
  `watch.env`: it holds no secret. `run` records its last run for the health.
- Every route needs a token (`auth.RequireBearer`): vigia has no sessions, and the data names
  hosts and services. One token per consumer.
- `serve` ships as an image; `run` stays a binary on the host, because a container would need
  the ssh keys. The container gets the database's own directory read-write (SQLite's WAL needs
  the -shm file) and the inventory and checks read-only.

## Consequences

Other apps can ask vigia instead of parsing its messages. The database moves to its own
directory in deployments that run the container. Writing through the API (an ack from another
app) would need a scope and its own decision.

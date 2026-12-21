# 0009. No worker on goweb jobs yet: run stays a host timer

- Status: Accepted
- Date: 2026-12-21

## Context

The template (rule 8, goweb decision 0006) runs background work in `<app> worker`: same image,
its own container, `jobs.Runner` scheduled in the database, nothing in cron, and "run now" as
`jobs.Enqueue`. monitora's work is `run`: it connects to the fleet over ssh with the
operator's keys and `known_hosts`, runs `pct exec`/`qm guest exec` on Proxmox nodes, and sends
the notifications with the channel tokens in `watch.env`. `serve`'s image holds none of that
on purpose (decision 0006: no ssh key, no channel token).

## Decision

- `run` stays a command started by a timer on the runner host (cron or a systemd timer, every
  ~20 min), not a worker in the image.
- The panel's and the API's "run now" is a row in the database (decision 0006), picked up by
  `monitora run --if-requested` from a minute timer on the same host; silent when nothing waits.
- `sweep.Collect` and `sweep.Apply` stay the seams a worker would call.

## Consequences

- The runner host keeps two timers (the sweep and `--if-requested`); the container stays free
  of ssh keys and channel tokens.
- Revisit when the sweep no longer needs the operator's keys on the host: an agent on each
  host that pushes, a dedicated key the worker's container may hold with the ssh pool and the
  PVE guard, or the platform (vigia) scheduling the sweep. Then `monitora worker` on goweb
  `jobs` replaces both timers, and "run now" becomes `jobs.Enqueue` with the same API.

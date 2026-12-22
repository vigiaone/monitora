# 0011. Built-in checks register themselves

- Status: Accepted
- Date: 2026-12-21

## Context

The built-in checks were a fixed list (`checks.Builtins()`: reach, disk, mem, load), and each
one's threshold had to be added in four places: `config.Tunables` and `TunableNames`, the
`vfile.Thresholds` struct and its `vars`, `config.Moved` for the key, and the texts. Nothing
said what a check measures except the README, so the panel could not explain itself, and a new
check meant editing code far from it. We want a new check to be one file, and the panel (and,
later, vigia's module page) to describe what is watched from the checks themselves.

## Decision

- A built-in check is a file in `internal/checks` whose `init` calls `checks.Register(Info)`:
  the check, its run order, what it measures and when it alerts (en and pt, `{VAR}` for a
  threshold's value), the thresholds it reads, the ones it brings (`config.Threshold`: variable,
  key under `thresholds:`, default, kind) and its message texts. `Builtins()` is the registry
  in run order; reach stays first.
- A brought threshold becomes a key of `thresholds:` and of every profile (`vfile.Thresholds`
  takes registered keys inline, `config.ValidateThresholds` refuses the rest) with its default,
  validated by its kind. Built-in thresholds keep their typed fields.
- `i18n.Add` takes a check's texts; a key taken twice panics at start.
- Register panics on anything wrong in the Info, so a bad check never starts;
  `TestRegisteredContract` catches it in CI first and also asks for a test that runs the check.
- The overview's "what monitora watches" box and the checks page are built from the registry
  and the configuration in use.
- Checks are still Go, compiled in: no scripts or plugins loaded at run time, because what runs
  on the hosts must be reviewed code. "Adding a file" means a new build and deploy.
- First check made this way: `files` (open file handles against the kernel's limit,
  `files_pct`, 80%; containers skipped because they see their host's counter; 0 turns it off).

## Consequences

- A new check is one file plus its test; no other file changes.
- Every host gets a new built-in on the next deploy, so a new check's default must be quiet on
  a healthy fleet (files: 80% of a limit that is in the millions on current kernels).
- The bash oracle (`checks.d/`) does not get the new checks; it only guards the state machine.

# 0007. People's own read tokens on the API page

- Status: Accepted (amends 0006: serve writes a fourth thing, the tokens file)
- Date: 2026-12-20

## Context

Every app of the family gets the same `/api-docs` page from goweb's `apidocs` (goweb decision
0014): the API's documentation for everyone and, signed in, a place to make one's own token.
0006 says serve writes only three things (ack, unack, run request). It already wrote the
tokens file, though only to record when a token was last used.

## Decision

- With the panel on (`VIGIA_BASE_URL`), `/api-docs` is goweb's page. Signed in at viewer or
  more, a person makes, lists and revokes their own tokens in the tokens file
  (`VIGIA_TOKENS`): read only, 1, 7 or 30 days, at most 10, shown once, every POST behind
  goweb's CSRF check. Write scopes (`acks:write`, `runs:write`) and longer lifetimes stay on
  the command line.
- The panel's CSP gains `script-src 'self'` for one file, `/api-docs.js` (the copy buttons).
  The page carries no inline script; the panel test allows that one script tag only.
- Without the panel, serve is unchanged: no page, no writes to the tokens file but last use.

## Consequences

- A person removed from the sign-in keeps a token they made until it ends (30 days at most),
  as goweb 0014 accepts; revoke it on the page or with `monitora token revoke`.
- The tokens file must be writable by serve (it already was, for last use).

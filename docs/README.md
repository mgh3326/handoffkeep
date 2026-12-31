# handoffkeep

`handoffkeep` is a small PostgreSQL-backed context warehouse for agent
checkpoints and handoff documents. It provides one HTTP core through
a CLI and MCP (stdio and authenticated streamable HTTP).

## 30-second start

```sh
export HANDOFFKEEP_URL=http://127.0.0.1:8800
export HANDOFFKEEP_TOKEN='operator-provided-token'
handoffkeep ctx checkpoint --session demo --kind checkpoint --title 'started' --body 'next: verify deployment'
handoffkeep ctx checkpoint --session demo --title 'PR saved' --body 'review next' --ref prs=26 --ref jobs=hk-v0
handoffkeep ctx recent --session demo
handoffkeep ctx search 'review' --session demo
```

For persistent local settings use mode 0600
`~/.config/handoffkeep/config.env` with `HANDOFFKEEP_URL=` and
`HANDOFFKEEP_TOKEN=`. `doc import` dry-runs unless `--apply` is supplied.

When `HANDOFFKEEP_URL` sits behind Cloudflare Access, a service token lets the
CLI through without a browser login: set `HANDOFFKEEP_CF_ACCESS_CLIENT_ID` and
`HANDOFFKEEP_CF_ACCESS_CLIENT_SECRET` together (env or config.env, same
precedence as the URL/token; whitespace-only values count as unset, and
setting only one is a config error). Every hk request then carries
`CF-Access-Client-Id`/`CF-Access-Client-Secret` plus an explicit
`User-Agent`; a redirect to the Access login fails with
`cf_access_login_redirect` instead of being followed, and the pair is never
sent to a different host or under a different scheme — a redirect that
switches `http`/`https` on the same host is refused as
`redirect_scheme_downgrade`/`redirect_scheme_change`. Redirect Locations that
cannot be parsed surface as `redirect_location_invalid`, never with the
Location text. Only Go's own canonical percent-q rendering of a bad Location is
recognized; noncanonical alternate escaping is not, though Go's rendering can
itself contain hex or unicode escapes for control characters, and those are
accepted. The default or shipped CLI and stdio set no client timeout and always
record the redirect response; a library caller that passes its own
positive-timeout client to `NewStdio` instead falls back to matching that
canonical text. With the pair configured, an attachment download that answers
a `text/html` page without an attachment disposition is
`unexpected_html_response` rather than saved bytes. A `text/html` body on a
JSON API call is rejected the same way with or without the keys, and a
`tasks add` rejected with `invalid_context` reports the server's own error
text instead of the retired `create_project_rejected` message.

## MCP registration

Local stdio delegates to the configured HTTP service:

```json
{"mcpServers":{"handoffkeep":{"command":"handoffkeep","args":["mcp"]}}}
```

For Codex, place the equivalent command entry in its MCP configuration. Remote
streamable MCP is `http://host:8800/mcp` and requires the same Bearer token.
Available tools are `search_context`, `recent_checkpoints`, `put_checkpoint`,
`get_document`, `put_document`, and `list_documents`.

## Web builds

The register of uploaded web builds and review pages (`handoffkeep builds`) is
described in [web-builds.md](web-builds.md).

## Operations

Set `HANDOFFKEEP_DB_URL`, `HANDOFFKEEP_AUTH_FILE`, and optionally
`HANDOFFKEEP_LISTEN_TAILNET`; the auth file contains lines such as
`HANDOFFKEEP_TOKEN_mac-personal=...`. Run the bootstrap SQL once, then install
`deploy/systemd/handoffkeep.service`. Normal serving is loopback-only;
`--listen-tailnet` only accepts a `100.64.0.0/10` address. Wildcard and public
binds are rejected.

The existing `at-pg-backup` service includes the `handoffkeep` database. This
repository intentionally ships no backup service or timer.

### MySQL

`HANDOFFKEEP_DB_URL` may be a `mysql://` URL. When the server certificate is
signed by a private CA and carries no SAN (the endpoint is reached by IP), set
both of these:

- `HANDOFFKEEP_MYSQL_CA_PEM`: the PEM text of the CA. It may hold several
  certificates. Set to an empty value, it is an error, not unset.
- `HANDOFFKEEP_MYSQL_SERVER_NAME`: the name the server certificate must carry,
  in its CN or a DNS SAN. Required while the CA is set.

With the CA set, every connection verifies the chain against that CA and the
name above; the URL's `tls=` must be omitted or `hk-pinned`. Go's own check
ignores the CN when there is no SAN, which is why the name check is done here.
With the CA unset, the URL's `tls=` works as before.

### Copying the store (`store-copy`)

`handoffkeep store-copy` copies the registered tables between a PostgreSQL and a
MySQL database and compares their parity. Give each database URL either as a flag
or by naming an environment variable that holds it. Prefer the environment form:
a URL carries a password, and a flag value shows in the process list.

```bash
export HK_COPY_SRC='postgres://copy:<password>@pg.internal:5432/handoffkeep?sslmode=require'
export HK_COPY_DST='mysql://copy:<password>@mysql.internal:3306/handoffkeep?tls=true'
handoffkeep store-copy --from-env HK_COPY_SRC --to-env HK_COPY_DST --verify-only
```

Exactly one of `--from` and `--from-env` is required, and the same for `--to` and
`--to-env`. An unset or empty variable is an error that names the variable, not its
value. Errors and logs show a URL with its password removed.

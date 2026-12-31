# Web builds (hk 12134)

hk keeps one row for each uploaded version of a playable web build or review
page: which game, version and commit is where. A row stays after its page is
taken down; only its address goes. Design lanes and upload commands write it
through the CLI, `/v1` or MCP. The console page is `/ui/web-builds` (below).

## Fields

| Field | Rule |
|---|---|
| `id` | set by hk; lists are newest first by it |
| `game` | `^[a-z0-9][a-z0-9-]{0,39}$` |
| `name` | 1 to 60 characters |
| `version` | 1 to 40 characters of `[A-Za-z0-9._+-]`; unique with `game` |
| `kind` | `trial`, `review`, `release_candidate` |
| `repo` | `owner/name` |
| `commit_sha` | full 40-character commit SHA |
| `task_id` | an existing hk task |
| `host` | `vercel`, `cloudflare` |
| `address` | optional secret link: absolute `https` URL with a host, no user part, no port other than 443, at most 500 bytes |
| `sha256`, `size_bytes` | optional, both or neither; size is 0 or more |
| `expires_at` | optional, after `created_at` |
| `changes` | one line, 1 to 200 characters |
| `created_at`, `state_changed_at`, `created_by`, `updated_by` | set by hk |
| `previous_id` | set by hk: the newest row of the same game when this one was added |

`name`, `version`, `repo` and `changes` are refused when they look like a
credential (`secret_like_content`).

Answers add `has_address` (the row holds an address) and `expired`
(`expires_at` has passed by the server's clock). Nothing stores `expired`, and
it does not change the state.

## States

`first`, `agent_review`, `fixing`, `your_turn`, `done`, `down`.

A row starts at `first`. Any state may follow any other, except that `down` is
final (`409 web_build_down`). Going to `down` removes the address. Setting the
state a row already has changes nothing and succeeds.

## The two refusals of an add

Sending the same add again is safe: the same `game` and `version` with the same
values answers the first row with `duplicate: true`. The values are compared
with the row as it is now, so after a renewal or `down` the original add is no
longer the same.

- `409 web_build_conflict`: this `game` and `version` exist with other values.
- `409 web_build_address_in_use`: another row that is not `down` holds the
  address. A renewal is refused the same way.

A renewal (`builds renew`, `PUT /v1/web-builds/{id}/address`) records that the
same bytes were put up again: a new address, and the new expiry or none. A
`down` row refuses it.

## The address is a secret link

The address is stored and never given back. No `/v1` answer, CLI output, MCP
answer, log line or error holds it or a part of it; answers carry
`has_address`. The console shows it only through its open route (below).

- The CLI reads it from a file or stdin, never from an argument. There is no
  `--address` flag, because arguments show up in shell history and process
  lists. The file or stdin holds at most 4096 bytes; a longer one is refused
  whole, and the refusal shows none of it.
- `name` and `changes` are returned as written. Do not put the address in them.

## Surfaces

| | |
|---|---|
| `/v1` (bearer) | `POST /v1/web-builds`, `GET /v1/web-builds`, `GET /v1/web-builds/{id}`, `PUT /v1/web-builds/{id}/state`, `PUT /v1/web-builds/{id}/address` |
| CLI | `handoffkeep builds add`, `state`, `renew`, `list`, `show` (`-h` on each) |
| MCP (HTTP) | `web_builds_list`, `web_build_add`, `web_build_set_state` |

`GET /v1/web-builds?game=&state=&latest=1&limit=&after=` returns 50 rows by
default and at most 100, with `next_after` when there are more. `latest=1`
keeps each game's newest row and then applies `state` to those. An unknown id
is `404 web_build_not_found`; a refused field is `400 invalid_web_build` with
the field in `reason`.

## Console page (hk 12135)

`/ui/web-builds` (nav 웹 빌드) shows one card per game with its newest row:
name, version, kind, state, the one line of changes, upload date, expiry, the
hk task (a link to `/ui/tasks/{id}`), and the repo and short commit (a link to
the commit on GitHub). State is written as a word; 볼 차례 also has a heavier
border. 해 보기 opens the row's address in a new tab through
`/ui/web-builds/{id}/open`; it is the card's one filled button. A row that is
down (state 내림, shown once in its state badge), has no address (not down: the
card says 주소 없음) or is past its expiry (기한 지남) has no 해 보기.

The open route answers, for a signed-in person, `303` to the address with
`Referrer-Policy: no-referrer` and `Cache-Control: no-store`. The checks run in
this order: down, no address, expired. Each gets its own short Korean `410`
page with no address in it. An unknown id is `404`. The log label for the route is the
pattern `/ui/web-builds/{id}/open`; no log line holds the address.

The page reads `GET /ui/api/web-builds` (each game's newest row, at most 100)
and `GET /ui/api/web-builds?game=<game>&after=<id>` (that game's rows, 50 by
default, `next_after` when there are more). The newest-row answer is never
paged: `next_after` is always null there. Both carry `has_address` and never
the address. A card whose newest row has a `previous_id` shows 이전 버전 보기
beside 해 보기; its older rows open below the buttons, a page at a time, with
더 보기 for the next page. A page that fails keeps the rows already shown and
offers 다시 시도 for that page. A service identity gets `403` on all three routes.

## Example

All values are made up. `address.txt` holds one line written by the upload
step, such as `https://lantern-maze-7f3a.example.com/`.

```sh
handoffkeep builds add \
  --game lantern-maze --name 'Lantern Maze' --version 0.3.0 --kind trial \
  --repo example-owner/lantern-maze \
  --commit 0123456789abcdef0123456789abcdef01234567 \
  --task 1234 --host cloudflare --address-file address.txt \
  --expires 2027-02-01T00:00:00+09:00 --changes 'second level and a pause button'
```

```json
{"build":{"id":7,"game":"lantern-maze","name":"Lantern Maze","version":"0.3.0","kind":"trial","repo":"example-owner/lantern-maze","commit_sha":"0123456789abcdef0123456789abcdef01234567","task_id":1234,"host":"cloudflare","has_address":true,"created_at":"2026-12-31T01:00:00Z","expires_at":"2027-01-31T15:00:00Z","expired":false,"state":"first","state_changed_at":"2026-12-31T01:00:00Z","changes":"second level and a pause button","previous_id":4,"created_by":"example-client","updated_by":"example-client"},"duplicate":false}
```

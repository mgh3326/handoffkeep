# Web builds (hk 12134)

hk keeps one row for each uploaded version of a playable web build or review
page: which game, version and commit is where. A row stays after its page is
taken down; only its address goes. Design lanes and upload commands write it
through the CLI, `/v1` or MCP. There is no console page yet (hk 12135).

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
`has_address`. It will be shown only on the console page (hk 12135).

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

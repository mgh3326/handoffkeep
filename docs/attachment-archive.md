# Attachment archive: hk attachments to the Google Drive mount

Authority: `decision/2026-11-09/hk-file-gateway` §3, §5, §7 and §8.
Design: `design/2026-11-16/hk-attachment-archive`.

An archived attachment's bytes live in the Drive mount, verified by size and
sha256; hk keeps its metadata and records where the copy is. The hot object in
OCI Object Storage is deleted only after hk has recorded the archive (mode
`on`, below).

## What moves, and when

An attachment is a candidate when every hk task that refers to it is closed
(merged, deployed, completed, dropped or duplicate) and the most recent of
those closes is at least the grace old: 7 days by default, set by
`HANDOFFKEEP_ATTACH_ARCHIVE_GRACE` (below). "Refers to" means a `task` ref or a
`document` ref whose document belongs to a task.

It is never a candidate when it has a ref of another kind (memory, checkpoint,
none, a document of no task), or when an open decision request names its sha
among an option's attachments.

The server answers the candidates; the CLI does not re-derive the rule. See
`GET /v1/attachments/archive-candidates`.

## Layout

```
<archive-root>/
  .hk-archive-root                                   marker, created once by the operator
  fleet-artifacts/archive/tasks/<task-id>/
    manifest.json
    attachments/<sha256>-<safe original name>
```

`<task-id>` is the storage task of the candidate: the lowest closed task that
refers to the sha. A sha several closed tasks refer to is stored once; every
referring task's manifest entry names that one `path`.

`<archive-root>` is the Drive mount on the host that runs the archiver. The
archiver refuses a root that is not an existing directory or that lacks
`.hk-archive-root`, so an unmounted Drive folder never fills the local disk.
The marker is created once, by the operator: `touch <archive-root>/.hk-archive-root`.

## Naming: the safe name

The stored file name is `<sha256>-<safe name>`. `<sha256>` is 64 lowercase hex
bytes, so a file name always starts with the content address and is unique per
sha.

The safe name is the candidate's `original_name` folded to:

- ASCII letters, digits, `.`, `-` and `_` kept as they are;
- every other rune (including `/`, `\`, `:`, spaces and non-ASCII) replaced by
  one `_`;
- cut to 180 bytes (sha256 plus `-` plus this cap stays under the 255-byte
  limit on one file name);
- `attachment` when the result is empty or nothing but dots.

Examples: `report.pdf` → `report.pdf`, `a/b c?.txt` → `a_b_c_.txt`,
`한글.txt` → `__.txt`, `...` → `attachment`.

The path is never derived from the original name alone; the sha prefix keeps
two different names for the same bytes from creating a second copy.

## manifest.json

Each task directory holds one `manifest.json`, with the archive copies that
task refers to in `sha256` order.

| field | meaning |
|---|---|
| `sha256` | content address of the archived bytes |
| `size` | size in bytes of the stored copy |
| `mime` | MIME type hk recorded |
| `original_name` | the name the attachment was uploaded with |
| `path` | archive file location, relative to `<archive-root>` |
| `archived_at` | when the archiver first put the copy in the archive (UTC) |
| `source` | `hk`: the bytes were downloaded through hk's attachment route |

```json
{
  "attachments": [
    {
      "sha256": "3f…64 lowercase hex…",
      "size": 18344,
      "mime": "image/png",
      "original_name": "screenshot.png",
      "path": "fleet-artifacts/archive/tasks/4210/attachments/3f…-screenshot.png",
      "archived_at": "2026-11-15T04:12:09Z",
      "source": "hk"
    }
  ]
}
```

A rerun keeps an existing entry's `archived_at` and rewrites nothing else when
the entry already names the stored path. A manifest that cannot be read is
never replaced: the run reports `manifest_failed` and leaves the file for an
operator.

## Who writes

Only `handoffkeep attachments archive` writes this tree
(`handoffkeep attach archive` is the same command). It runs from the Dagu DAG
`attachment-archive-daily`, on the m1 host when it is connected and on mbp
otherwise, the pattern of the fleet's weekly Drive backup.

Agents and services never write the archive folder (decision §1); they upload
to hk, and the archiver is the one path from hk to Drive. The bulk job and
worktree archives (`fleet-artifacts/archive/tasks/<task-id>/<job>/`,
`no-task/`) use the same manifest idea but a different writer (mergewake's
archive-jobs); this document covers attachments only.

## Verification and order

For each candidate, in this order:

1. Download the bytes with `GET /v1/attachments/{sha}`.
2. Write `<archive-root>/fleet-artifacts/archive/tasks/<task-id>/attachments/<sha256>-<safe name>`
   as a temp file in the same directory, `fsync` it, then rename it into place.
3. Read the stored file back and check its size and sha256.
4. Update the storage task's `manifest.json` and every other referring task's
   `manifest.json` atomically (temp file, `fsync`, rename).
5. Only then call `POST /v1/attachments/{sha}/archive` with the location
   relative to `<archive-root>`, the size and the sha.

A copy that fails its read-back is removed so a later run retries it; it is
never recorded. A stored file whose bytes differ from the candidate is not
overwritten and not recorded; the run reports `file_mismatch` for that sha and
continues with the next candidate.

The run is idempotent:

- a stored file with the right sha is not downloaded or rewritten;
- recording the same location again answers the recorded result;
- a run that stopped between the copy and the record converges on the next
  run: the copy is found present, the manifest is left as it is, and the
  record is made.

A read of the archive root can answer "not ready yet" while Drive for
desktop fetches an online-only file (EAGAIN or EDEADLK on macOS). The
archiver does that read again from the start — the file is opened and
hashed or decoded over — waiting 2 seconds between tries, at most 3 minutes
for one file and at most 20 minutes of waiting in one run (the scheduled
job has a two-hour limit). A file still not readable at a bound fails with
the usual reason; every other read error fails at once as before.

## Command

```bash
handoffkeep attachments archive --root <archive-root>            # dry run
handoffkeep attachments archive --root <archive-root> --apply    # copy, verify, record
handoffkeep attachments archive --root <archive-root> --apply --limit 20
```

The dry run lists every file it would write and writes nothing. `--limit N`
processes at most N candidates; without it the run pages through all of them.

Output is one JSON summary:

```json
{"dry_run":false,"candidates":12,"copied":9,"already_present":3,"recorded":12,"failed":[{"sha256":"…","task_id":4210,"reason":"file_mismatch","detail":"…"}],"planned":[…]}
```

`planned` appears in a dry run and lists the files it would write. A `failed`
entry is never recorded. Reasons: `candidate_refused`, `download_failed`,
`write_failed`, `verify_failed`, `file_mismatch`, `manifest_failed`,
`record_failed`.

Each action also logs one line: `attachment_archive.copied`,
`.already_present`, `.manifest_written`, `.recorded` or `.planned`. A candidate
that stops logs `.candidate_failed`, `.download_failed`, `.write_failed`,
`.verify_failed`, `.manifest_failed` or `.record_failed`.

## Restore by digest (다이제스트로 복원)

보관된 파일을 SHA-256 다이제스트로 찾아 hk에 다시 업로드합니다. 먼저
드라이런으로 확인하고, 복원하려면 `--apply`를 지정합니다.

```bash
handoffkeep attach restore --root <archive-root> --task <id> <sha256>...
handoffkeep attach restore --root <archive-root> --task <id> --apply <sha256>...
handoffkeep attach restore --root <archive-root> --task <id> --apply --read-timeout 5m <sha256>...
```

`attachments restore`도 같은 명령입니다. `--root`와 `--task`는 필수이며,
다이제스트를 하나 이상 지정해야 합니다. `--read-timeout`은 파일 하나를
읽는 최대 시간이며 기본값은 `5m`입니다. `--url`과 `--token`은 다른 원격
명령과 같은 방식으로 지정할 수 있습니다.

복원은 `GetAttachment` 결과를 확인합니다. 이미 핫 저장소에 있으면
`already_hot`으로 보고하고 업로드하지 않습니다. 아카이브 위치는 아카이브
루트 안의 깨끗한 상대 경로이며, 저장 작업 ID는 양의 정수여야 합니다.
저장 작업의 `manifest.json` 항목과 파일 크기 및 SHA-256을 확인한 뒤에만
업로드합니다. `--task`는 복원한 파일을 연결할 대상 작업이며 저장 작업과
달라도 됩니다. 아카이브 트리는 읽기 전용입니다.

조회가 `200`이면 핫 파일이 있으므로 `already_hot`을 반환하고 업로드하지
않습니다. 조회가 `410 attachment_archived`이면 파일은 읽을 수 없으므로
드라이런에서는 `planned`로 표시합니다. `--apply`에서 서버가 같은 상태를
`attachment_archived`로 거부하면 `restore_refused`와 해당 코드가 요약됩니다.

매니페스트와 첨부 파일 읽기는 각각 `--read-timeout`으로 제한합니다.
매니페스트는 최대 16 MiB까지 읽습니다. 복원은 `PUT /v1/attachments`의
64 MiB 한도까지 지원합니다. 매니페스트 크기가 64 MiB를 넘으면 파일을
열지 않고 `file_too_large`로 보고합니다. 그 이하 파일은 매니페스트 크기
보다 한 바이트까지만 읽어 크기 초과를 확인합니다. 아직 로컬에 없는
드라이브 파일의 읽기가 `EAGAIN`이나 `EDEADLK`로 실패하면 기다렸다가
다시 읽으며, `--read-timeout`이 끝날 때까지 이를 반복합니다.

요약의 실패 사유는 `not_found`, `lookup_failed`, `location_refused`,
`manifest_failed`, `file_mismatch`, `read_failed`, `read_timeout`,
`file_too_large`, `restore_refused`입니다. `restore_refused`의 `detail`에는
서버 오류 코드가 들어갑니다. 어떤 다이제스트든 실패하면 나머지를 계속
처리한 뒤 종료 코드 `1`을 반환합니다.

`--task`에는 가능하면 열린 대상 작업을 지정합니다. 닫힌 대상 작업을
지정하면 다음 아카이브 실행 때 해당 파일이 다시 후보가 될 수 있습니다.
마운트가 없는 호스트의 세션은 SSH로 마운트가 있는 호스트에서 이 명령을
실행합니다.

## Drive link (드라이브 링크)

보관된 사본은 다른 호스트에서도 열 수 있도록 hk가 Google Drive 파일 ID를
함께 기록합니다(`attachments.archive_file_id`, URL이 아니라 ID). ID를 알면
`https://drive.google.com/file/d/<id>/view`를 다음 자리에서 보여 줍니다.
운영자의 Google 계정으로 그곳에서 열거나 내려받습니다. 파일 바이트가 hk를
거쳐 돌아오지는 않습니다.

- `410 attachment_archived` 응답의 `drive_url`, `handoffkeep attach get`의 오류
- `attachment_read`와 `attachment_get_url`의 `drive_url`과 안내문
- `/v1`·`attachment_list`·보드 첨부 JSON의 `archive_url`(모르면 빈 문자열)
- `/ui/files` 보관 화면과 작업 화면의 "구글 드라이브에서 열기"

ID를 모르면 모든 자리가 전처럼 보관 경로만 알려 줍니다.

ID는 `handoffkeep attach archive`가 아니라 아래 명령이 채웁니다. Drive for
desktop이 아카이브 루트를 마운트한 Mac에서 실행합니다.

```bash
handoffkeep attach drive-links --root <archive-root>                    # 드라이런
handoffkeep attach drive-links --root <archive-root> --apply            # 기록
handoffkeep attach drive-links --root <archive-root> --apply --limit 20
```

ID가 없는 보관 행을 sha 순서로 읽고, `<archive-root>/<location>`의 확장 속성
`com.google.drivefs.item-id#S`만 읽습니다. 파일을 열지 않으므로 내려받지
않습니다. `.hk-archive-root`가 없는 루트는 `attach archive`처럼 거절하고,
루트를 벗어나거나 심볼릭 링크를 거치는 위치도 거절합니다.

출력은 JSON 요약 하나입니다: `dry_run`, `missing`(확인한 행), `found`(쓸 수
있는 ID), `recorded`, `unchanged`, `no_file`, `no_id`, `refused`. 파일이 없거나
(`no_file`), 속성이 없거나 아직 업로드 전이라 ID가 `local`로 시작하는 등
유효하지 않으면(`no_id`) 건너뛰고 다음 실행에서 다시 시도하며, 종료 코드는
`0`입니다. 거절된 항목(`refused`의 `reason`: `location_refused`, `not_found`,
`not_archived`, `location_mismatch`, `invalid_file_id`)이나 실패한 호출이 있으면
종료 코드 `1`입니다.

서버 라우트는 다른 아카이브 라우트처럼 모든 `/v1` 클라이언트에 열려 있습니다:
`GET /v1/attachments/archive-links?missing=1&after=<sha>&limit=<1..500>`,
`POST /v1/attachments/archive-links`
(`{"links":[{"sha256","location","file_id"}]}`, 1~500개).

ID는 보관 기록 하나에 속합니다. 새 보관 기록과 업로드 복원은 ID를 지웁니다.
이 기능 이전 버전의 서버가 복원하면 ID가 남지만, 보관 상태가 아닌 행에는
링크를 보여 주지 않습니다. 그 버전이 같은 파일을 다시 보관하면 링크는 바이트가
같은 이전 Drive 사본을 가리킵니다.

## Mode and the hot copy

`HANDOFFKEEP_ATTACH_ARCHIVE_MODE` decides what the server does with a record:

- `off` (default): the archive endpoint refuses.
- `record`: hk records the archive and keeps the hot object. This is the
  canary: reads keep working while the Drive copy is checked.
- `on`: hk records the archive and then deletes the hot object. The delete runs
  after the record commits; a failed delete is retried by the next call and
  reported, never silently ignored.

`HANDOFFKEEP_ATTACH_ARCHIVE_GRACE` (read at serve start, next to the mode) sets
the grace: a Go duration such as `24h` or `168h`. Unset means 7 days. A value
that does not parse, or is below `1h`, stops the server at start. It moves only
the candidate cutoff; the rule is otherwise unchanged.

Once recorded, reads of the attachment answer `410 attachment_archived` with
the location and sha on the download route, say "archived at `<location>`" in
`attachment_read` and `attachment_get_url`, and the console shows the file as
보관됨 with its location. Metadata (name, size, mime, sha) stays listed.

After hk deletes the hot copy, restore files up to 256 MiB by uploading the
same bytes from Drive with a normal put or a buffered direct upload. Streamed
completion for larger files still returns `attachment_archived`.
hk verifies the buffered bytes, writes the hot copy again and
adds the new ref to the existing attachment. This counts as one put and uses
storage again. The Drive copy and manifest stay in place. A recorded attachment
whose hot deletion is still pending refuses the upload with `attachment_archived`.

Use a ref to an open task. If all referring tasks have been closed longer than
the grace period, the restored attachment is eligible again on the next run.

Do not deploy or roll back across the release that introduces restore while an archive run is active.
After `attach.archive.hot_delete_failed`, wait at least 15 minutes before you send the archive call for that sha again. The object store may still apply the earlier delete.

## Rollout order

1. Deploy the server routes and the client (S1), then this CLI (S2).
2. Run a dry run on mbp with the Drive mount and compare `planned` with what
   the candidates should be.
3. Set `HANDOFFKEEP_ATTACH_ARCHIVE_MODE=record`, apply a few candidates, and
   check the download route, `attachment_read` and the console against them.
4. Set the mode to `on` and let the hot deletes run.
5. Register `attachment-archive-daily` in Dagu (m1 first, then mbp, a timeout
   and continue-on-failure per host, idempotent by marker).

hk-env changes and the DAG registration are operator commands.

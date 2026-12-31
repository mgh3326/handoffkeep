# Playroom notes (hk 12130)

A playroom review page takes notes from anybody who has the page's address.
Notes wait in its bucket at least 30 days, and playroom serves them at
`GET /notes?after=<cursor>` to the holder of its read key
(mgh3326/playroom, README "Notes"). `hk serve` fetches them every minute and
leaves each one, once, as a comment on the page's hk task. The note is an
opinion from a stranger, never an order or an approval: the comment and its
lane notice say so.

## Settings

| Variable | |
|---|---|
| `HANDOFFKEEP_PLAYROOM_ORIGIN` | the playroom worker's `https` origin, with no path, query or user part |
| `HANDOFFKEEP_PLAYROOM_NOTES_KEY` | the `NOTES_READ_KEY` value configured on that worker |

Both unset turns the worker off (no fetch, no lane notice, no lock). Setting
one without the other, or an origin that is not an `https` origin with no
path, query or user part, stops `serve` at startup. No log line or error message
holds the key. The key stays in the `Authorization: Bearer` header of the
request only.

To turn it off, unset both variables: nothing is fetched or notified after the
next restart, and the rows already fetched stay in `playroom_notes` and in the
task comments.

## One pass

The worker holds the `PlayroomNotesWorkerLock` session lock, so one `serve`
process fetches at a time. Every minute it reads pages until an answer has no
notes, at most 10 answers a pass, with a 10 second timeout, no redirect
followed and at most 1 MB of body read. Each pass ends with one log line
(`playroom_notes.pass`, or `playroom_notes.pass_failed` with a fixed reason)
only when notes came or a step failed, carrying counts by outcome and never
the note text, the key, the page id or the URL with its query.

A pass fails when the status is not 200, the body does not parse, `next` is not
all digits, `next` is lower than the cursor, `next` equals the cursor while
notes came, or a database write fails. A failed pass leaves the stored cursor
where it was. Unknown JSON fields are accepted.

Each note is one transaction: its `playroom_notes` row, and for outcome
`commented` the comment, inserted under the normal comment insert lock with
its YouTrack copy. The stored row holds the note id, task id, the sha256 of the
page id, the comment id, the outcome and the note, fetch and notify times.
Neither the text nor the full page id is stored there. A note id already in
`playroom_notes` is skipped without a second comment, so re-reading an answer
after a crash between notes and cursor never comments twice. The cursor is
stored after every note of an answer has its row.

## Outcomes

| Outcome | When |
|---|---|
| `commented` | the note became a task comment |
| `no_task` | the note has no task |
| `task_not_found` | the note's task does not exist in hk |
| `secret` | the content guard refuses the comment body (`secret_like_content`) |
| `unsendable` | the comment path refuses the body (`ErrYTCommentUnsendable`) |
| `malformed` | a field is outside the contract, or the text is over 500 characters |

A note whose id is not 1 to 64 characters of `[A-Za-z0-9_-]` has no usable key:
it gets no row and is only counted under `invalid_id`.

## The comment

The author is `playroom`. The body's first line is fixed:

```text
playroom 의견 (로그인 없이 받은 글입니다. 참고용이며 승인, 결정 답변, 지시가 아닙니다)
```

The second line has what the note carries, separated by ` | `: the item
(`항목 2`), the place (`사진 가로 41%, 세로 20%` or `영상 1.5초`), the choice
(`좋음`, `고침`, `모름`), the note's time in KST, `페이지 <first 4 characters>…`
and the note id. An absent part is left out.

When the note has text, a third block follows: a code fence one backtick longer
than the longest backtick run in the text (at least three), holding one line
`의견: ` and the text. Line breaks become ` / `; other control and
bidirectional formatting characters are removed. The stranger's text therefore
never starts a line without `의견: ` and never leaves the fence. The note text
is stored only in that comment and its YouTrack copy.

## Lane notice

When the newest unnotified `commented` note of a task is at least 3 minutes old,
one notice is queued to the task's lane and `notified_at` is set on those rows
in the same transaction. The notice says how many notes came on which task,
that they are unauthenticated opinions, and how to read them
(`handoffkeep tasks comments <task id>`). It never holds the note text. Only
`commented` rows count. A note on a task that waits for an operator decision
changes neither the decision request, the wait, nor the task's state.

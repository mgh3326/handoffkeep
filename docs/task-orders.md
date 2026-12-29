# Task orders (hk 5125)

An order is the operator's "set going" for one task that has not started. It
records the operator's words, the channel and the time, and hk delivers it to
the lane that owns the task's project. hk starts no worker (decision 390 is
unchanged); the lane reads the order from the record, acknowledges it, and
settles, briefs and spawns as before. Design: `design/2026-11-18/hk5112-track-b`
§5 and §8.1.

## Invariant table

| # | Invariant | Input | Transition | Enforced in | Observable result |
|---|---|---|---|---|---|
| 1 | **An order starts work and widens nothing.** It names an existing task; the words are the operator's instruction for that task only. No approval (merge, deploy, spending, secret, policy) rides on it. | task id, words | none beyond the order row, one task event and one outbox row | `CreateTaskOrder` writes only those three rows; the outbox text says "no approval" and the task's state, lane, refs and decision requests are never touched | the task's state, lane, priority, refs and updated_at are the same after an order (only the activity clock moves, through the task event); no decision request opened or answered |
| 2 | **Only operator principals write an order.** Console Access (verified), the operator bearer (verified), or dots relaying the operator's words (`verified=false`). Every other client is refused. The order row (actor, channel, key, words, time) is the audit record, so no `mcp_write_audit` row is written. | caller identity | refused before the store is called | handlers: `/v1` route and MCP tool check the caller; the store ties `verified` to the channel (`dots` is never verified, `console` and `cli` always are) and refuses a mismatch | other bearer clients get 403 `operator_required`; `task_orders.verified` and `channel` agree (CHECK) |
| 3 | **Idempotent write.** A key is required. The same actor, key, task and words replay the first order; the same key with other words or another task is refused. | actor, idempotency_key, task id, words | replay returns the stored order and writes nothing | UNIQUE (actor, idempotency_key) and an in-transaction compare, checked before the task-state and lane checks so a replay survives the task starting later | second call returns `duplicate=true` and the same order id; one row, one event, one outbox row; other words give 409 `order_key_conflict` |
| 4 | **Only a not-yet-started task.** State must be `backlog`, `unstarted` or `triage`. | task state | refused otherwise | `CreateTaskOrder` under the task row lock | 409 `order_task_started` with the state as reason; nothing written |
| 5 | **Target lane.** The project's `design_lane`, else the task's lane, else refused. | task project, task lane | `target_lane` fixed at write time | `CreateTaskOrder` reads `task_projects.design_lane` in the same transaction | order's `target_lane` equals the design lane, or the task lane; 409 `order_no_lane` when both are empty |
| 6 | **One transaction.** The order row, the task event and the outbox row commit together or not at all. | - | one transaction under the task-mutation lock and the task row lock | `CreateTaskOrder`, `AckTaskOrder`, `WithdrawTaskOrder` each use one `begin` | a forced failure after the order insert leaves no order, no event and no outbox row |
| 7 | **Delivery.** The outbox row has kind `task_order`, event id `task-order-<id>`, and goes to the target lane as hub type `order`. The text carries the order id, task id and title, the words and the channel. | outbox row | forwarded by `hubforward` | `notifyType` maps `task_order` to `order`; `notification_outbox_kind_check` admits the kind on both dialects | forwarder posts `type=order`; text contains the id, task, title, words, channel |
| 8 | **Acknowledge.** A lane records `acked_at`, the acker and a comment; a task comment is written (when the comment cannot be written, the ack still clears the wait and the task event carries the text). Any authenticated client may ack, as the lane's act; the acker is recorded. Ack is not an approval and changes no task state. | order id, comment | open -> acked, once | `AckTaskOrder` under the row lock; the second ack replays and writes nothing | `acked_at` set once; one task comment; replay is `duplicate=true` |
| 9 | **Withdraw.** Only an operator principal, with a reason, on an open order. It posts its own notice (event id `task-order-withdrawn-<id>`) to the same lane. | order id, reason | open -> withdrawn, once | handler principal check; `AckTaskOrder`/`WithdrawTaskOrder` share the open-state check; CHECK forbids acked and withdrawn together | `withdrawn_at` set; second notice never written; withdraw of an acked order is 409 `order_not_open` |
| 10 | **The lane wait clears exactly once.** An order waits on its target lane while it is open (not acked, not withdrawn). Acking or withdrawing clears it, and nothing else does. | order state | open -> closed | `waits_on_lane` is derived from the row (open orders only), so no second store exists to reconcile; the two closing writes are mutually exclusive | `waits_on_lane` is the lane while open and empty after either close; B-4 reads it |
| 11 | **Both dialects.** `task_orders` exists with the same constraints on PostgreSQL and MySQL, the outbox kind check admits `task_order` on both, and the copy registry carries the table. | - | migration `20261118-task-orders` and its MySQL twin | `migration_task_orders.go`, `migration_mysql_task_orders.go`, `copyTableRegistry` | the area cases run on both dialects; `TestMySQLMigrationRegistryCoversNewPostgresMigrations` passes |
| 12 | **Expand-only.** The migration adds a table and widens a check; the previous release keeps serving. | - | - | the new table is unused by the previous release; widening `notification_outbox_kind_check` rejects nothing it accepted | `scripts/test-previous-release-schema.sh` still passes |
| 13 | **Fixed target service.** The optional target service is fixed when the order is written. A key replay with a different target conflicts. | - | order creation | `CreateTaskOrder` key replay comparison | target change under the same key returns `order_key_conflict` |
| 14 | **One request per order.** The receiving lane issues explicitly, using `task-order/<order-id>` as the key. | any authenticated client | issue request and related task reference in one transaction | `IssueTaskOrderRequest` | same input replays the request; changed input conflicts |

`POST /v1/tasks/{id}/orders`와 MCP `task_order`에서 `target_service`를
지정할 수 있습니다. CLI `tasks order`에서는 `--target-service`, 콘솔의
**진행시키기**에서는 **실행 에이전트**를 사용합니다. 에이전트를 생략하면 기존처럼
진행 지시만 보냅니다. 지시 목록은 `GET /v1/tasks/{id}/orders`로 조회합니다.

요청 발행은 `POST /v1/task-orders/{order}/request` 또는 `tasks order-request`로
합니다. API 본문에는 `title`과 `body`를 보내고, 필요하면 `options`와 `docs`를
추가합니다. 첫 발행은 201, 같은 내용으로 재시도하면 200과 `duplicate: true`를
반환합니다. 접수 확인은 `POST /v1/task-orders/{order}/ack`, MCP `task_order_ack`,
또는 `tasks order-ack`로 합니다. 철회는 `POST /v1/task-orders/{order}/withdraw`
또는 `tasks order-withdraw`로 합니다.

예를 들어 운영자가 `duet`에 검토를 맡기려면 다음과 같이 지시합니다.

```sh
handoffkeep tasks order 42 --words '계획 검토를 진행시켜' --idempotency-key review-42 --target-service duet
```

담당 레인은 알림에서 지시 ID와 발행 명령을 확인한 뒤 요청을 발행하고 접수합니다.

```sh
handoffkeep tasks order-request ord-aaaaaaaaaa --title '계획 검토' --body '작업 42의 계획을 검토해 주세요.'
handoffkeep tasks order-ack ord-aaaaaaaaaa --comment '접수했습니다.'
```

발행된 요청이 43번이면 접수 댓글에 `요청: hk 43`이 붙습니다. 아직 접수하지
않은 지시를 철회하면 담당 레인에 철회가 전달되고 새 요청 발행이 막힙니다.
이미 발행한 요청은 별도로 남으므로, 취소하려면 요청을 발행한 레인에서
`handoffkeep agents cancel 43 --reason '검토가 필요 없어졌습니다.'`를 실행합니다.

## Shape notes

- `delivered_at` is not a column: the outbox row is the one record of delivery
  (`notification_outbox.sent_at`), and the order read joins it, so nothing
  copies the receipt or needs reconciling.
- The ack comment is a system task comment keyed `task-order-ack` + order id;
  `ack_comment_id` points at it.
- An order's `waits_on_lane` is derived from the row: the target lane while
  neither `acked_at` nor `withdrawn_at` is set. B-4 (hk 5128) reads it.
- Every order write is `validate -> begin -> task-mutation lock -> task row
  FOR UPDATE -> order row`, the order of `lockorder.go`.

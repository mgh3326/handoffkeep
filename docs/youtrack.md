# YouTrack 연동

YouTrack(`mgh3326.youtrack.cloud`)은 운영자의 화면이고, hk는 에이전트가 읽고 쓰는
기록 원본이다. hk가 YouTrack에 쓰는 경로는 **쓰기 프로토콜** 하나다. 작업·필드·
코멘트·문서·결정·이동은 hk 쓰기와 같은 트랜잭션에서 op로 남고, 워커가 그 op를
YouTrack에 보낸다. 프로토콜의 규칙, 상태 기계, 자동 복구는
`docs/youtrack-write-protocol.md`가 정본이다.

이 문서는 운영자가 쓰는 설정과 커맨드만 다룬다.

## 프로젝트 매핑

`youtrack_projects`가 `hk_project → YouTrack shortName / project id`를 가진다.
매핑이 없는 hk 프로젝트는 이슈를 만들지 않는다(`OTHER` 같은 대체 프로젝트로 보내지
않는다). 이슈 생성 시점에 매핑이 없으면 `yt_issue_intents` 행만 남기고, 나중에 매핑을
추가하면 그때 이슈를 만든다. 매핑 작업은 프로젝트를 만들지 않는다.

```sh
handoffkeep youtrack projects list
handoffkeep youtrack projects put handoffkeep HK
```

`put`은 YouTrack에서 shortName을 project id로 해석해 함께 저장한다. 매핑이
YouTrack에 없는 프로젝트를 가리키면 그 작업은 건너뛰고 경고만 남긴다.

## 점검과 상태

```sh
handoffkeep youtrack ops [--state S] [--kind K] [--task N]   # 쓰기 작업 상태 (별칭 yt ops)
handoffkeep youtrack canary add|remove|list                  # 코멘트 카나리 등록
handoffkeep youtrack audit [--project P] [--task N] [--enqueue] [--limit N]
handoffkeep youtrack authority show                          # 종류별 정본(hk 또는 youtrack)
handoffkeep youtrack authority set <kind|all> <hk|youtrack> --by NAME --note TEXT
```

`authority set`은 종류 하나의 정본을 바꾼다. `youtrack`으로 바꾼 종류는 hk 쓰기가
그 종류를 YouTrack에 보내지 않고, `audit`이 YouTrack에서 PG로 고친다.

## 백필

백필 커맨드는 이미 있는 hk 데이터를 YouTrack 쪽에 맞춘다. fields-backfill은
`HANDOFFKEEP_YT_FIELDS_MODE=on`이 아니면 아무것도 쓰지 않고 종료 코드 `6`으로 끝난다.

```sh
handoffkeep youtrack comments-preflight [--project P] [--days N] [--all]
handoffkeep youtrack comments-backfill  [--project P] [--days N] [--all] [--by NAME]
handoffkeep youtrack articles-preflight [--project P]
handoffkeep youtrack articles-backfill  [--project P] [--dry-run | --apply] [--by NAME] [--limit N]
handoffkeep youtrack issues-backfill    [--project P] [--dry-run]
handoffkeep youtrack fields-backfill    [--project P] [--task N] [--limit N] [--dry-run]
handoffkeep youtrack decisions-backfill [--apply] [--by NAME] [--limit N]
```

`articles-backfill`은 기본이 `--dry-run`이다: 문서마다 분류와 할 일(`action`)을 보고하고 아무것도
쓰지 않으며, 읽기 전용으로 연다. `--apply`는 검증된 임포트 article을 바인딩하고, 바인딩되지 않은
문서 중 임포트가 끝나기 전에 만들어진 것은 article_create op를, 240 KiB를 넘는 긴 문서는
article_split op를 준비한다. 두 op는 서버 catch-up과 같은 결정 경로(`prepareYTArticleTx`)로
만들어지므로 같은 op 식별자와 같은 거절을 받는다. 준비는 `HANDOFFKEEP_YT_DOCS_MODE=on`일 때만
하고, 아니면 바인딩만 한다. 긴 문서는 `HANDOFFKEEP_YT_ARTICLE_SPLIT=on`일 때만 준비되며, 그
가족(문서 키의 첫 세그먼트)의 root가 아직 없으면 `waiting_family_root`로 보이면서 기다린다(split은
root를 만들지 않는다). root는 같은 가족의 단일 article create가 만든다. root 생성이 결과를 알 수
없이 끝난 가족은 새 op 없이 `family_root_uncertain`으로 보류된다. `--limit N`은 준비하는 op 수를
센다. 롤아웃: `--dry-run`으로 보고 `--apply --limit 5`로 몇 개 확인한 뒤 나머지를 실행한다.
준비된 op 중 아직 보내지 않은 것은 버릴 수 있고, 이미 만들어진 article은 남는다.

`fields-backfill`의 `--limit`은 만든 op 개수를 센다. 프로젝트가 옮겨진 task는 op가 둘(이동과
스냅샷)이라 `--limit 1`로는 준비되지 않으니 `2` 이상을 쓴다. 남은 한도에 맞지 않는 task는 그
실행에서 건너뛰고 뒤의 task로 계속하며, 건너뛴 수는 보고서의 `over_limit`에 나온다.

## Stop the copy

hk가 YouTrack으로 복사하는 것을 멈추는 순서다. 모드와 원천 설정은 서버 시작 때
읽히므로, 바꾼 뒤에는 `serve`를 다시 시작해야 한다.

1. 검색과 콘솔 원천을 hk로 돌린다. `HANDOFFKEEP_SEARCH_BACKEND`는 `postgres`(또는 비움),
   `HANDOFFKEEP_UI_TASKS_SOURCE`는 `hk`(또는 비움)로 두고 재시작한다.
2. 코멘트 정본을 hk로 바꾼다: `handoffkeep youtrack authority set comments hk --by NAME --note TEXT`.
   hk로 바꾸는 것은 항상 성공한다. 순서가 중요하다. 정본이 `youtrack`인 채 코멘트 모드를
   끄면 hk의 모든 코멘트가 `yt_comment_unsendable`(400)로 거절된다.
3. 대기열을 비운다: `handoffkeep youtrack comments-drain --wait 10m`. 비우는 것은 실행 중인
   `serve`의 워커이므로 `serve`가 도는 동안 실행한다. 이 명령은 자기 환경의 모드 변수
   (`HANDOFFKEEP_YT_COMMENTS_MODE`, `HANDOFFKEEP_YT_FIELDS_MODE`, `HANDOFFKEEP_YT_MOVES_MODE`)를
   읽으므로, `serve`와 같은 값으로 실행하고 `HANDOFFKEEP_DB_URL`과 `YOUTRACK_URL`(또는
   `--tenant`)을 함께 준다. 다르게 실행하면 모든 op가 `held_mode`로 분류되어 `ready`가 0이 되고
   종료 코드 `0`이 나오는데, 실제로는 보내지 않은 op가 남는다. 보고서의 `modes`와 `held_mode`
   개수를 확인한다. 종료 코드 `0`은 댓글·필드·이동 op 중 보낼 준비가 된 것이 없다는 뜻이다.
   `3`이면 대기 시간 안에 비지 않은 것이니 다시 실행한다. `4`이면 `remote_unknown` op가 있으니
   `handoffkeep youtrack ops`로 확인해 정리한다.
   이 명령이 비우는 것은 댓글·필드·이동뿐이다. 이슈 생성, 링크, 문서 댓글, 문서 글, 결정 op는
   기다리지도 보고하지도 않는다. 4번 전에 `handoffkeep youtrack ops --state prepared`,
   `--state dispatched`, `--state remote_unknown`으로 이 종류들의 미완료 op가 없는지 확인한다.
   남아 있으면 그 종류의 모드를 끄기 전에 서버가 보내도록 둔다.
4. 모든 모드를 한 번의 재시작으로 끈다. `HANDOFFKEEP_YT_COMMENTS_MODE`, `ISSUES_MODE`,
   `FIELDS_MODE`, `LINKS_MODE`, `MOVES_MODE`, `DOC_COMMENTS_MODE`, `DECISIONS_MODE`,
   `DOCS_MODE`, 그리고 `HANDOFFKEEP_YT_BIND`를 모두 `off`(또는 비움)로 둔다. `BIND`가 `on`으로
   남아 있으면 코멘트 모드가 꺼진 채 시작하는 것이 실패하므로 같은 재시작에서 함께 끈다.

**멈춘 동안 (모든 모드가 off인 서버):**

- YouTrack으로 아무것도 보내지 않는다. 쓰기 워커가 돌지 않는다. 피드 소비자도 돌지 않는다
  (`RunYTFeedConsumers`는 댓글 워커 안에서만 불린다). 그래서 피드 커서는 움직이지 않는다.
  hk의 쓰기는 PG에만 남는다.
- 이미 준비된 op는 지우지 않는다. 그 종류의 모드가 꺼져 있으면 `held_mode`로 남고, 복구 패스가
  건드리지 않는다. 모드를 다시 켜면 그때 보낸다.
- 정본이 hk인 코멘트는 op 없이 PG에만 남는다. 정본이 `youtrack`이면 거절된다(위 2번).
- 멈춘 동안 만든 작업에는 이슈가 없다.
- 멈춘 동안 바뀐 작업 필드, 결정, 문서는 커서가 멈춰 있으므로 다시 켤 때 피드가 다시 읽는다
  (아래 "피드 재개").

**다시 켤 때:**

- 피드 재개(멈춤이 보존 기간 안일 때). 각 소비자는 커서 뒤의 변경을 다시 읽는다. 그 모드가
  켜져 있으면 멈춘 동안 바뀐 작업 필드(현재 스냅샷)와 멈춘 동안 만든 결정·문서도 YouTrack으로
  간다. 멈추기 전의 의도와 다를 수 있으니 켜기 전에 확인한다.
- 피드 정지(멈춤이 보존 기간을 넘었을 때). 보존 기간(`HANDOFFKEEP_SYNC_RETENTION`, 기본 30일)
  밖의 sync_log 행은 `PruneSync`가 커서와 무관하게 지운다. 그러면 커서가 정리된 범위 안에 있어
  소비자는 아무것도 읽지 않고, `ytwrite.feed_pruned` 로그와 알림을 남긴다. 이 릴리스에는 커서를
  옮기는 명령이 없다. 복구는 운영자가 DB에서 커서를 최신 sync_id로 맞추는 것이다:
  `UPDATE yt_feed_cursors SET last_sync_id = (SELECT max_sync_id FROM sync_state WHERE singleton)`.
  이렇게 하면 멈춘 동안의 변경은 피드로 가지 않는다. 작업 필드는 `fields-backfill`로 다시 준비한다.
  결정과 문서는 이 릴리스의 백필로 다시 준비되지 않으니, 멈춘 동안 만든 것을 운영자가 확인해 처리한다.
- 코멘트: `HANDOFFKEEP_YT_COMMENTS_MODE=on`으로 재시작하면 catch-up 패스
  (`HANDOFFKEEP_YT_COMMENTS_CATCHUP`, 기본 `on`)가 바인딩된 작업의 코멘트 중 op가 없는 것을
  오래된 순서로 한 패스에 200개씩 준비한다. 멈춘 동안 쓰인 코멘트도 여기에 든다. 바인딩이 없는
  작업의 코멘트는 대상이 아니다.
- 필드: `HANDOFFKEEP_YT_FIELDS_MODE=on`을 켠 뒤 `handoffkeep youtrack fields-backfill`로 작업의
  현재 스냅샷을 준비한다. 마지막으로 보낸 것과 같은 스냅샷은 아무것도 준비하지 않는다. 이 백필은
  모드가 꺼져 있으면 거절된다.
- 멈춘 동안 만든 작업: `handoffkeep youtrack issues-backfill --dry-run`으로 수를 보고, 같은 명령을
  `--dry-run` 없이 실행해 이슈 생성 op를 준비한다. 이 명령은 YouTrack을 부르지 않고, 보내는 것은
  `HANDOFFKEEP_YT_ISSUES_MODE=on`인 서버의 워커다.
- 정본은 hk로 남는다. 코멘트 정본을 다시 `youtrack`으로 옮기는 것은 별도 결정이며
  `docs/youtrack-write-protocol.md`의 §Authority를 따른다.

## 스키마 (`youtrack schema`)

YouTrack 쪽 필드·번들·프로젝트의 계약은 `internal/youtrack/schema.go`의 `Desired`
한 곳에 선언하고, `plan`과 `apply`가 같은 선언을 읽는다. 둘 다 서버 컨테이너에서
`HANDOFFKEEP_DB_URL`, `YOUTRACK_URL`, `YOUTRACK_BOT_API_KEY`로 돈다.

```sh
handoffkeep youtrack schema plan  [--project P] [--json]
handoffkeep youtrack schema apply [--project P] [--json]
```

`plan`은 아무것도 쓰지 않고 변경을 한 줄씩(탭으로 구분: hk 프로젝트, 대상,
동작, 값) 낸다. YouTrack 전체에 걸린 변경은 프로젝트 칸이 `-`다. `report` 줄은
`apply`가 고칠 수 없는 점검 결과다(내장 링크 타입 Subtask·Relates·Duplicate가
없거나 방향이 다름, 같은 이름의 필드가 다른 타입이거나 번들이 없음, `영역`과
`영역_0`처럼 `<이름>_<숫자>`가 기본 이름과 함께 붙은 중복 필드). 이런 필드는
건드리지 않는다. 링크 타입은 만들지 않는다.

`--project HK`(버킷의 short name, 대소문자 무관)를 주면 hk 프로젝트 대신 버킷만 계획한다. hk 프로젝트 이름이 정확히 `HK`이면 그 프로젝트가 먼저 잡힌다.
프로젝트 없는 task는 버킷 `HK`에 쓰이므로(`ytIssueProject`), `plan`은 버킷도 계획한다.
버킷은 아래 표와 같은 필드를 맞추되, 레인은 프로젝트 없는 task들의 레인만 쓴다. 계획의
프로젝트 칸은 `bucket HK`다. `apply`는 계획대로 버킷의 필드와 값을 쓰지만, 버킷 자체는
만들거나 이름을 바꾸지 않고 `youtrack_projects`에 넣지 않는다. 같은 short name의 프로젝트가 없거나 둘이면 `report`의
`bucket` 줄로 알리고, 다른 프로젝트의 계획은 그대로 낸다.

`unarchive` 줄은 선언된 값이 YouTrack에 보관(archived)된 채 있는 경우다. 보관된
값은 쓰기 경로에서 없는 값으로 취급되어 닫힌 집합 필드(예: `hk 상태`)에 쓰면
거부되므로, `apply`는 그 값을 되살린다(`ensureBundleValue`와 같은 호출). 선언에 없는
값은 보관 여부와 관계없이 건드리지 않는다. 예를 들어 `hk 상태`의 `분류 대기`가
보관돼 있으면 `plan`은 `unarchive` 한 줄을 내고, `apply` 뒤의 `plan`은 비어 있다.
되돌리려면 YouTrack에서 그 값을 다시 보관하면 된다.

`apply`는 같은 계획을 프로젝트 → 필드 정의 → 필드 연결 → 번들 값 → 플래그·ordinal
순서로, 한 번에 요청 하나씩 실행한다. 변경마다 `youtrack.schema_applied` 로그를
남기며, 첫 오류에서 멈춘다(`youtrack.schema_apply_failed`). 429는 서버의
`Retry-After` 전체(실행 제한 15분 안)만큼 기다린 뒤 다시 보내고, 기다림이 실행
제한을 넘으면 429를 그대로 돌려주며 멈춘다. 바로 이어서 `apply`를 다시 돌리면 계획이
비어 있다.

| 대상 | 하는 일 |
|---|---|
| `hk 상태` | 12개 상태 값을 모두 두고, 각 값의 `isResolved`와 ordinal을 hk 상태 순서로 맞춘다. 보관(archived)된 선언 값은 `unarchive`로 되살린다 |
| `종류`, `등급`, `티어`, `레인` | 없는 값만 추가한다(종류는 저장소의 닫힌 집합, 등급 S+·S·A+·A·B·C, 티어 T0–T3, 레인은 hk 작업에 쓰인 모든 레인). 보관된 선언 값은 `unarchive`로 되살린다 |
| `마감`, `영역`, `마일스톤`, `예상 소요` | 필드 정의가 없으면 만들고, 프로젝트에 없으면 연결한다 |
| `hk ID`, `hk 우선순위`, `hk 프로젝트`, `PR`, `작업 job`, `멈춤` | 위와 같이 정의를 만들고 연결한다 |
| 프로젝트 | hk 프로젝트마다 YouTrack 프로젝트와 `youtrack_projects` 행이 있게 한다. 같은 이름의 YouTrack 프로젝트가 있으면 매핑만 쓰고, 없으면 만든다. HK 버킷·SHRDOC·DEC에는 프로젝트를 만들거나 매핑하지 않는다 |
| 버킷 `HK` | 프로젝트 없는 task가 쓰는 YouTrack 프로젝트의 필드를 위 표와 같이 맞춘다(레인은 그 task들의 레인). 프로젝트를 만들거나 매핑하지 않는다 |

값·필드·번들·프로젝트를 지우거나 이름을 바꾸지 않고, 필드를 떼지 않는다.
`영역_0`·`마일스톤_0`처럼 기본 필드 이름에 `_<숫자>`가 붙은 필드는 `report` 줄로만
알리고, 지우거나 이름을 바꾸지 않는다. 프로젝트별 번들을 유지한다(공유 번들로
바꾸지 않는다).

## 검색

`HANDOFFKEEP_SEARCH_BACKEND=youtrack`이면 서버가 `/v1/search`의 작업·문서 결과를
YouTrack에 묻는다. 정확 일치 조회와 PostgreSQL 결과는 그대로 PG가 답한다.
YouTrack 호출이 실패하면 PostgreSQL 결과로 돌아가고 이유를 로그에 남긴다.

이 선택자는 `YOUTRACK_URL`과 `YOUTRACK_BOT_API_KEY`가 모두 있을 때만 적용된다.
없으면 서버는 `search.backend youtrack ignored reason=youtrack_credentials_unset`을
한 줄 남기고 PostgreSQL로 검색한다. 자격 값은 로그에 남기지 않는다.

## 환경 변수

| 변수 | 필수 | 뜻 |
|---|---|---|
| `HANDOFFKEEP_DB_URL` | 프로젝트·스키마·백필·점검 | hk PostgreSQL 접속 문자열 |
| `YOUTRACK_URL` | YouTrack을 쓰는 커맨드와 서버 | `https://mgh3326.youtrack.cloud` |
| `YOUTRACK_BOT_API_KEY` | YouTrack을 쓰는 커맨드와 서버 | hk-bot 토큰. 로그나 오류에 출력하지 않는다 |
| `HANDOFFKEEP_SEARCH_BACKEND` | 아니오 | `youtrack`이면 검색을 YouTrack에 묻는다. 그 밖의 값은 PostgreSQL |
| `HANDOFFKEEP_SEARCH_YOUTRACK_TIMEOUT` | 아니오 | YouTrack 검색 한 번의 상한(Go 기간 문자열) |
| `HANDOFFKEEP_YT_COMMENTS_MODE` | 아니오 | `off`(기본), `canary` 또는 `on`. 코멘트 쓰기 |
| `HANDOFFKEEP_YT_COMMENTS_CATCHUP` | 아니오 | `on`(기본)이면 코멘트 catch-up 패스를 돈다. `off`면 issue-create catch-up만 돈다 |
| `HANDOFFKEEP_YT_BIND` | 아니오 | `on`이면 10분마다 새 코멘트가 있는 작업의 기존 YouTrack 이슈를 검증해 자동 바인딩한다(기본 `off`). 이슈를 만들지는 않는다 |
| `HANDOFFKEEP_YT_ISSUES_MODE` | 아니오 | `on`이면 작업 이슈를 만든다 |
| `HANDOFFKEEP_YT_FIELDS_MODE` | 아니오 | `on`이면 작업 필드(상태·우선순위·레인 등)를 쓴다 |
| `HANDOFFKEEP_YT_MOVES_MODE` | 아니오 | `on`이면 프로젝트 이동을 쓴다. `FIELDS_MODE=on`이어야 한다 |
| `HANDOFFKEEP_YT_DOCS_MODE` | 아니오 | `on`이면 문서를 YouTrack 글(article)로 쓴다 |
| `HANDOFFKEEP_YT_ARTICLE_SPLIT` | 아니오 | `off`(기본) 또는 `on`. `on`이면 240 KiB가 넘는 새 문서를 색인 글 하나와 부분 글로 나눠 쓴다(hk 5085). `DOCS_MODE=on`일 때만 쓴다. `off`로 돌리면 새 분할을 멈추고, 이미 보낸 분할 op는 마저 정리한다 |
| `HANDOFFKEEP_YT_DOC_COMMENTS_MODE` | 아니오 | `on`이면 문서 코멘트를 쓴다 |
| `HANDOFFKEEP_YT_DECISIONS_MODE` | 아니오 | `on`이면 결정 요청을 DEC 프로젝트 이슈로 쓴다 |
| `HANDOFFKEEP_UI_TASKS_SOURCE` | 아니오 | `hk`(기본) 또는 `youtrack`. 콘솔 작업 화면의 원천(아래, hk 4430). 다른 값이나 YouTrack 자격 없는 `youtrack`은 서버 시작 실패 |

`HANDOFFKEEP_YT_COMMENTS_MODE`만 `canary`를 받는다. 나머지 모드는 `off`나 `on`만
받고, 다른 값은 시작하거나 커맨드를 실행할 때 오류다. 각 모드의 쓰기는 YouTrack
자격(`YOUTRACK_URL`, `YOUTRACK_BOT_API_KEY`)이 있어야 시작한다.

`handoffkeep youtrack comments-drain [--tenant T] [--wait 10m]
[--reject-held] [--task N]`은 작업 바인딩 쓰기 큐를 분류한다. 기본값은 읽기 전용이며,
`--reject-held`는 `HANDOFFKEEP_YT_COMMENTS_MODE=on`에서만 허용된다. `--tenant`를
생략하면 `YOUTRACK_URL`의 호스트를 사용한다. `HANDOFFKEEP_DB_URL`은 필요하지만
YouTrack 토큰은 필요하지 않다. 댓글·필드·이동의 작업 바인딩 op를 분류한다. 종료 코드
`0`은 보낼 준비가 된 op가 없음을, `3`은 지정한 대기 시간이 끝나도 ready op가 남았음을, `4`는 `remote_unknown` op가 있어
`youtrack ops resolve`가 필요함을 뜻한다. 설정 오류는 `2`다.

### 콘솔 작업 화면 (`HANDOFFKEEP_UI_TASKS_SOURCE`, hk 4430)

`youtrack`이면 콘솔의 작업 보드(`/ui/api/board/tasks`), 작업 현황
(`/ui/api/work-status`), 홈의 작업 수(`/ui/api/attention`의 tasks)가 hk 작업 표 대신
YouTrack 이슈를 읽는다. 서버가 봇 토큰으로 읽고 브라우저는 YouTrack에 닿지 않는다.

- 읽는 이슈: `youtrack_projects`의 프로젝트와 `HK` 버킷의 모든 이슈를 생성 순으로
  500개씩. 제목·상태·레인·종류·등급·티어·우선순위·hk 프로젝트·영역·PR·작업 job·
  멈춤과 생성·수정·해결 시각만 읽는다(본문·코멘트는 읽지 않는다).
- 캐시: 한 번 읽은 결과를 15초 쓴다. YouTrack 이슈 목록은 ETag를 주지 않으므로 시간으로만
  만료한다. 읽는 중에 온 요청은 그 결과를 기다린다.
- 이슈와 작업: `yt_task_bindings`, 미러 링크(`task_origins`), `yt_entity_map` 순으로
  찾고, 없으면 이슈의 `hk ID` 필드를 쓴다.
- hk에 남는 것: 작업 job·호스트·PR·묶음 부모·상태 진입 시각·배포 기록·대기 중
  스폰(hk 4377)·결정 요청·받은편지함 상태. 작업 id로 붙인다.
- YouTrack을 읽지 못하면 그 화면은 `502 {"error":"youtrack_unavailable"}`로 답한다.
  hk 작업 표로 조용히 대신하지 않는다.

## 종료 코드

| 코드 | 뜻 |
|---|---|
| `0` | 성공 |
| `1` | 실패(리포트나 로그 참고). 다시 실행하면 이어서 처리한다 |
| `2` | 환경 변수나 URL 설정 오류 |
| `6` | fields-backfill을 `HANDOFFKEEP_YT_FIELDS_MODE=on` 없이 실행함. 아무것도 쓰지 않았다 |

## 실패했을 때

- **YouTrack 장애**: hk 쓰기는 그대로 성공하고, 쓰기 op가 재시도한다. 상태는
  `youtrack ops`에서 본다.
- **429/5xx**: 클라이언트가 `Retry-After`를 존중하며 재시도한다.
- **프로젝트 없음/매핑 없음**: 경고만 남기고 그 작업을 건너뛴다. 프로젝트는 만들지
  않는다.
- **토큰 노출**: 토큰은 `Authorization` 헤더에만 넣고, 오류 문자열에서도
  `[redacted]`로 지운다.

## 테이블

쓰기 프로토콜은 `yt_*` 테이블과 `task_origins`(미러 링크), `youtrack_projects`,
`youtrack_comment_links`, `youtrack_doc_articles`를 쓴다. 옛 동기화 세대가 쓰던
`youtrack_outbox`, `youtrack_field_cache`, `youtrack_cursor`, `youtrack_attempts`,
`youtrack_processed_activities`, `youtrack_decision_mirrors`는 더 이상
읽거나 쓰지 않는다. 테이블은 빈 채로 남겨 두고, 나중의 마이그레이션이 지운다.

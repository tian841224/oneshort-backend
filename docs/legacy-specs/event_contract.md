# Backend Event Contract

This document freezes the current backend event ownership boundary before the deeper architecture refactor. Runtime guardrails now live in `pkg/event`: the outbox relay validates durable stream envelopes, direct Redis realtime publishers include `schema_version`, and the relay-owned notify projector derives shared effects from event metadata. Gateways only validate SQL completion and deliver to their own authorized sockets.

## Fixed Decisions

| Decision | Contract |
| --- | --- |
| Redis immediate party source of truth | Immediate party runtime state, including quick parties, stays Redis-native. Durable party/application/slot events from these paths are still enqueued through the outbox; chat and presence remain on the ephemeral Redis realtime lane. |
| Standard party source of truth | Scheduled public parties and all guild parties remain PostgreSQL-backed; public immediate parties are Redis-authoritative. Durable writes and should enqueue durable events through the outbox in the same transaction as the mutation. |
| Chat durability | Party, lobby, and guild chat are bounded Redis chat history plus Redis stream fan-out. History keeps at most the latest 100 messages; party/lobby retain at most 24 hours, guild chat at most 30 days. They are realtime messages, not durable notification records. |
| Quick party event bus | Production SaveImmediateParty commits actor history and semantic outbox events after Redis persistence, restoring the previous snapshot on reported SQL failure; cross-store crash windows remain. |
| Actor notifications | Only event types with `durable-notification-event` in actor rooms are persisted by the relay projector; insertion/intentional skip and SQL receipt commit together. |
| Party list refresh | Only event types with `party-list-refresh-event` may refresh lists, and scope is required: PUBLIC -> `parties:global`, GUILD -> `guild:{id}`. Unknown scope fails closed. |
| Durable envelope | Outbox relay events must include `outbox_id`, `event_type`, `room_id`, `payload`, `emitted_at`, `schema_version`, `aggregate_type`, and `aggregate_id` when the event requires an aggregate. |
| Worker ownership | Production API replicas must run with `ENABLE_SYSTEM_WORKERS=false`; singleton background jobs run in `cmd/system-worker` and use Redis leases where concurrent execution would duplicate side effects. |

## Event Classes

| Class | Meaning |
| --- | --- |
| `durable-domain-event` | A domain event tied to a persisted state change. |
| `durable-notification-event` | A party event that may be persisted as an actor notification when targeted at an actor room. |
| `ephemeral-realtime-event` | A Redis-stream websocket event without durable notification semantics. |
| `party-list-refresh-event` | A party event that should refresh the appropriate public or guild-scoped list projection. |
| `projection-refresh-event` | A non-party projection refresh event handled by a dedicated consumer path. |

## Source Lanes

| Source | Allowed use |
| --- | --- |
| `postgres` | Durable mutation paths that enqueue through the outbox after or within the database write. |
| `redis-immediate-party` | Immediate party paths where Redis room state is authoritative, including quick parties. |
| `redis-realtime` | Bounded chat, presence, and other transient websocket fan-out. |
| `system-worker` | Background workers that emit operational prompts such as idle warnings. |

## Standard Application List Read Failures

A failed authoritative Redis application-list command is propagated to the existing sanitized HTTP 500 response. The LRANGE error branch does not become a successful empty list or enqueue application, membership, history, or semantic outbox changes. Successful empty lists and the separate quick snapshot reader retain their existing behavior; normal party read-side cache/index maintenance is not a domain mutation. No event shape or destination changes. See the [application read-error decision](party-application-read-error-review-2026-10-14.md).

## Durable Standard Admission Eligibility

SQL-backed standard acceptance reads the applicant character's current profile and active flag under `FOR SHARE` in the mutation transaction, before slot assignment or admission events. Missing/inactive rejection leaves the application PENDING and does not emit accepted/member-joined/status-changed/auto-cancelled events or write participation history. Storage failures are still errors, not eligibility rejections.

Successful events use the locked canonical applicant profile and actor ID. Existing destinations remain: accepted to the applicant personal room; member-joined to the leader personal room and party room; transition to a full ACTIVE party to those rooms plus the applicant. Competing-slot cancellation occurs only after successful admission. Future-party rejection must not alter another pending future application or acquire an activity reservation.

The character lock lasts through the history/outbox commit. If admission commits first, a later allowed deactivation does not retract those valid admission events. No event envelope, schema, relay policy, quick/Redis-immediate persistence protocol or global event ordering is changed. See the [SQL eligibility decision and measured baseline](standard-application-eligibility-review-2026-10-05.md).

Redis-only standard acceptance now separately holds the original applicant C's primary `FOR SHARE` lock before acquiring the Redis party lease, rechecks application identity/PENDING under that lease, and uses the locked canonical profile for its accepted/member events. The same transaction spans Redis publication and history/outbox commit; reader-aware SQL calls reuse it. Missing/inactive rejection emits no accepted/member/status/auto-cancelled event and preserves PENDING, history/version and raw admission state; usecase cleanup releases the failed review's new activity reservation. Genuine guests keep their characterless snapshot path. Redis success removes the PENDING payload/mapping/ref rather than writing a SQL ACCEPTED row.

The character lock defines the deactivation/admission winner, not an atomic Redis+SQL commit. Raw Redis may be visible before durable event commit; observed SQL-failure restoration remains compensation. Crash, partial Redis writes, lease loss, ambiguous commit and failed restoration are still outside an all-or-nothing guarantee. No new event fields or global ordering are introduced. See the [immediate eligibility decision and real-HTTP red baseline](immediate-application-eligibility-review-2026-10-05.md).

## SQL Snapshot Replacement Departures

For Redis-authoritative standard PUT, a surviving guest keeps its authoritative guest identity/profile through a permitted slot move or swap. This preserves subsequent guest membership and personal-room identity; `party.updated` retains its existing party/leader fan-out and summary payload. No synthetic kick/join/leave event or reservation mutation is added. Existing outbox-first publication and runtime/history compensation limits remain. See the [guest identity decision](party-replace-guest-identity-review-2026-10-14.md).

SQL full-PUT snapshots with repeated retained slot IDs are rejected with the existing invalid-request response before derived counts, party/slot writes, identity staging, history transitions or outbox creation. Repository enforcement is authoritative; a cached/usecase-only check is insufficient. See the [slot-ID guard decision](party-replace-sql-slot-id-review-2026-10-14.md).

For fixed-order SQL character moves/swaps, surviving source identities are staged only inside the existing roster transaction before final slot writes. Original/final rosters still determine true departures; no survivor reservation or ACCEPTED application is released. Existing history triggers may temporarily end a moving actor in the transaction and restore it before commit, preserving joined_at. The existing summary payload and two-room fan-out remain the only replacement events. Staging/final/history/outbox failures roll back through the same transaction. See the [SQL move decision](party-replace-sql-move-review-2026-10-14.md).

SQL final-order permutations additionally use checked order-only staging before character clearing. A complete prewrite plan reserves distinct temporary SMALLINT values outside old/final orders; party/ID/old-order predicates must affect exactly one row. These temporary updates preserve occupancy and cannot create an order-only departure. History clocks may advance normally; ACCEPTED provenance/reservations and final active membership stay unchanged. Stage/final/history/version/outbox failures roll back together, and neither events nor cache expose temporary orders. Duplicate final orders retain the old uniqueness failure. See the [SQL order decision](party-replace-sql-order-review-2026-10-14.md).

For SQL-authoritative standard PUT, the locked old roster and resolved final roster determine actual character departures. This party’s departed ACCEPTED/PENDING applications and character+activity reservations are removed in the same transaction as slots, participation-history triggers and the existing `party.updated` outbox fan-out. Failed cleanup/history/outbox rolls all of these SQL changes back. The event still targets the party and leader rooms with the existing summary payload; snapshot editing does not synthesize kick/leave events. Redis-authoritative publication and reservation cleanup are separate and gain no cross-store guarantee from this change. See the [SQL departure decision](party-replace-sql-departure-review-2026-10-14.md).

## Quick Party Event-Bus Contract

New quick joins and PENDING application acceptance now share the same primary character resolver as creation. Acceptance uses the stored applicant actor key; HOST authority to review is not ownership of the applicant's character. Failed eligibility or primary reads happen before membership/application mutation, so no accepted/member-joined/updated event or participation write is generated. An eligibility/read failure keeps the existing application PENDING; reject/cancel remain separate actions. Successful actor acceptance updates its application/member/slot to the current profile, so existing event display names reflect the admitted character. Guest application-time profile fields and all event envelopes/destinations are unchanged. See the [admission decision and measured regressions](quick-admission-identity-review-2026-10-05.md).

Authenticated quick creation validates the exact claimed character's current primary owner/active state and copies its primary profile before entering the initializer. An unavailable character or failed authoritative read therefore emits no created/updated event and writes no runtime/history. Existing guest and originally characterless actor paths remain valid. The read is a validation snapshot, not a lock against later character changes. No envelope, event destination, session-revocation or delivery-authorization contract is changed; see the [quick-host identity decision](quick-host-identity-review-2026-10-05.md).

Initial quick creation is a distinct repository initializer: it commits the existing created event first, publishes one complete HOST snapshot under the normal party lease, then commits initial history and updated events in a separate SQL transaction. On reported failure, exact-byte WATCH cleanup removes only the unchanged owned initial snapshot; a newer roster is preserved. Initial created still targets the party room, and updated targets the party plus HOST personal room. This preserves enqueue chronology, not strict delivery order. A lost SQL commit acknowledgment can leave durable history/updated events despite a failed API response and runtime compensation. See the [quick initialization decision](quick-create-initialization-review-2026-10-04.md).

Production repository `SaveImmediateParty` writes the Redis snapshot, then commits actor history and semantic snapshot-delta outbox events together in one PostgreSQL transaction. Stable per-snapshot/event/room IDs make enqueue retry idempotent. SQL failure triggers restoration of the previous Redis snapshot and returns an error; the usecase suppresses its older best-effort emitter when the repository owns durable events. Fake/compatibility repository implementations can retain the old usecase emitter for tests, but that is not the production persistence guarantee.

Created/pending/accepted/rejected applications and new members derive from old/new snapshots; `party.updated` is emitted for relevant room invalidation. Close paths emit disband/lifecycle events and preserve terminated history. Standard durable slots now enqueue party.updated inside their SQL transaction. See [party-lifecycle.md](party-lifecycle.md) for exact storage paths and regressions.

Redis and PostgreSQL do not share an atomic commit protocol. Compensating rollback handles reported SQL failures, but process-crash windows remain; no documentation should claim that the relay retries an event that was never inserted. Outbox rows that exist are retried by the relay under their configured attempt/backoff limits.

## Ordinary Creation Status

Ordinary creation derives the initial status from roster occupancy: full is ACTIVE, otherwise RECRUITING, independently of future schedule. Its durable INSERT now explicitly persists that same value used by the response, cache and existing `party.created` payload. Created-event rooms, payload shape and cardinality are unchanged; this adds no `party.status_changed` event or historical backfill. The existing SQL transaction and best-effort postcommit cache boundary remain unchanged. See the [initial-status decision](party-create-status-review-2026-10-14.md).

## Event Matrix

Payload version is currently `1` for every event in `pkg/event`. Direct Redis realtime publishers write `schema_version=1`; durable outbox events are validated by `pkg/event.ValidateEnvelope` before relay. During rollout, the stream consumer may drain already-pending pre-contract entries that lack `schema_version` through `pkg/event.ValidateLegacyEnvelope` only when `WS_STREAM_LEGACY_SCHEMA_FALLBACK_UNTIL` is set to a fixed RFC3339 cutoff and the Redis stream ID timestamp is at or before that cutoff. The default is strict rejection, and new producers must not rely on the fallback path.

| Event type | Source command / path | Rooms / recipients | Payload version | Durability classes | Projector side effects | Migration status |
| --- | --- | --- | --- | --- | --- | --- |
| `party.created` | `repository_party_write.go`, `repository_redis.go` | `party:{id}`, actor leader, optional `guild:{id}` | 1 | durable domain, party-list refresh | `parties:global` | Transactional for DB-backed parties; Redis immediate create uses Redis state plus outbox enqueue. |
| `party.updated` | `repository_events.go`, `usecase_quick.go` | `party:{id}`, leader/quick personal rooms | 1 | durable domain, party-list refresh | `parties:global` | DB-backed updates use tx helper; quick/immediate paths use Redis source. |
| `party.expired` | `repository_lifecycle.go`, `repository_redis.go` | `party:{id}`, actor/member rooms | 1 | durable domain, durable notification | actor notification store | Redis immediate expiration is current behavior and remains explicitly allowed. |
| `party.application_created` | `repository_application.go`, `usecase_quick.go` | leader actor room, party room, quick host rooms | 1 | durable domain, durable notification | actor notification store | Repository paths enqueue durable outbox rows; zero-bypass guard blocks legacy helper/direct publish reintroduction. |
| `party.application_accepted` | `repository_application.go`, `usecase_quick.go` | applicant actor/quick personal room, party room | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global` | Quick applicant personal room delivery is part of the Redis-immediate contract. |
| `party.application_rejected` | `repository_application.go`, `usecase_quick.go` | applicant actor/quick personal room | 1 | durable domain, durable notification | actor notification store | Quick applicant personal room delivery is part of the Redis-immediate contract. |
| `party.application_auto_cancelled` | `repository_application.go`, `usecase_application.go` | applicant actor room | 1 | durable domain, durable notification | actor notification store | Existing durable helper usage is frozen; new bypasses should be rejected in review/tests. |
| `party.application_cancelled` | `repository_application.go`, `usecase_quick.go` | leader actor room, quick host room | 1 | durable domain | none | Repository paths enqueue durable outbox rows; no direct `party:events` publish remains. |
| `chat` | `notify/handler.go` | `party:{id}`, quick participant personal rooms | 1 | ephemeral realtime | websocket delivery only | Redis chat history plus `ws_events`; not persisted as actor notification. |
| `party.member_joined` | `repository_application.go`, `usecase_quick.go` | party room, leader/host rooms | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global` | Quick member joined is explicitly allowed from Redis-immediate source. |
| `party.member_left` | `repository_slot.go` | party room, leader room | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global` | Repository paths enqueue durable outbox rows. |
| `party.member_kicked` | `repository_slot.go` | kicked actor room | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global` | Repository paths enqueue durable outbox rows. |
| `party.disbanded` | `repository_party_write.go` | party room, actor member rooms | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global`, chat cleanup | Transactional outbox. |
| `party.status_changed` | `repository_party_write.go`, `repository_application.go`, `repository_slot.go` | party room, actor rooms | 1 | durable domain, durable notification, party-list refresh | actor notification store, `parties:global` | DB-backed paths use transaction-owned outbox rows; Redis immediate repository paths return outbox enqueue errors. |
| `party.auto_closed_leader_check` | `activity_closer.go` | leader actor room | 1 | durable notification | actor notification store | System worker source. |
| `party.auto_closed_member_check` | `activity_closer.go` | member actor rooms | 1 | durable notification | actor notification store | System worker source. |
| `party.idle_warning` | `activity_closer.go` | party room, actor rooms | 1 | durable notification | actor notification store | System worker source. |
| `party.guide_state.updated` | `guide/repository.go` | `party:{id}` | 1 | durable domain | websocket party guide refresh | DB-backed parties store state in `party_guide_states` with transactional outbox; Redis-only immediate parties write `party:guide_states:{id}` and append the matching event to `party:guide_state_outbox_pending:{id}` in one Redis transaction with the party TTL, then flush pending events to the SQL outbox in FIFO order under a renewed per-party Redis lock. Flush peeks the queue head and only acknowledges it after SQL outbox enqueue succeeds, so failed or interrupted enqueue attempts leave the pending event queued for later replay. Pending replay uses a stable outbox row id per party/widget/revision so ack retries do not duplicate SQL outbox rows. |
| `guild.created` | `guild` repository helpers | `guild:{id}` | 1 | durable domain | websocket guild refresh | Transactional outbox. |
| `guild.updated` | `guild` repository helpers | `guild:{id}` | 1 | durable domain | websocket guild refresh | Transactional outbox. |
| `guild.disbanded` | `guild/repository_member.go`, `admin/repository.go` | `guild:{id}`, actor member rooms | 1 | durable domain | revoke guild subscriptions | Transactional outbox. Not persisted as actor notification in current behavior. |
| `guild.member_joined` | `guild/repository_member.go` | `guild:{id}` | 1 | durable domain | websocket guild refresh | Transactional outbox. |
| `guild.member_left` | `guild/repository_member.go` | `guild:{id}` | 1 | durable domain | revoke guild subscriptions | Transactional outbox. |
| `guild.member_role_changed` | `guild/repository_member.go` | `guild:{id}`, actor room | 1 | durable domain | revoke officer room if demoted | Transactional outbox. |
| `guild.join_request.created` | `guild/repository_member.go` | `guild:{id}` / officer room | 1 | durable domain | websocket guild request refresh | Transactional outbox. |
| `guild.join_request.reviewed` | `guild/repository_member.go` | applicant actor room | 1 | durable domain | websocket applicant update | Transactional outbox. Not persisted as actor notification in current behavior. |
| `guild.chat` | `guild/repository_chat.go` | `guild:{id}` | 1 | ephemeral realtime | websocket delivery only | Redis stream chat history plus `ws_events`; not persisted as actor notification. |
| `guild.announcement.created` | `guild/repository_announcement.go` | `guild:{id}` | 1 | durable domain | websocket guild announcement refresh | Transactional outbox. |
| `guild.match.completed` | `guild` match usecase | `guild:{id}` | 1 | durable domain | websocket guild match refresh | Transactional outbox. |
| `character.updated` | `user/repository.go`, `auth/repository.go`, `character_update_processor.go` | `system:character:{id}`, actor rooms, party rooms | 1 | projection refresh | character sync and party/member projection refresh | Shared `pkg/character` transactional producer; source-aware relay projector for `system:character:*`; actor/party refreshes never recurse. |
| `system.online_count` | `stats/redis_stats.go` | `public:broadcast` | 1 | ephemeral realtime | online count display | Direct Redis realtime with `schema_version=1`. |
| `system.notice.updated` | `admin/repository.go` | `public:broadcast` | 1 | durable domain, projection refresh | NoticeBar refresh | Transactional outbox. `ClearNotice` currently has no aggregate id and is the explicit aggregate-id exception. |

## Direct Event Path Inventory

| Path | Current status |
| --- | --- |
| `internal/party/repository_redis.go` | Redis immediate party create and expire paths persist runtime state in Redis and enqueue durable outbox events. |
| `internal/party/usecase_quick.go` | Quick party application, member, and update paths emit the Redis immediate party event subset. |
| `internal/party/repository_application.go` | Redis immediate application mutations enqueue durable outbox rows explicitly; legacy best-effort helper and direct `party:events` publish callsites are blocked at zero by unit guard. |
| `internal/party/repository_slot.go` | Redis immediate slot mutations enqueue durable outbox rows explicitly; legacy best-effort helper callsites are blocked at zero by unit guard. |
| `pkg/worker/activity_closer.go` | Worker emits durable notification events through `outbox.EnqueuePartyEventDB`. |
| `internal/notify/handler.go` | Party and lobby chat append bounded Redis history capped at 100 messages / 24 hours and emit websocket events with `schema_version=1`. |
| `internal/guild/repository_chat.go` | Guild chat appends bounded Redis history capped at 100 messages / 30 days and emits guild chat websocket events with `schema_version=1`. |
| `internal/stats/redis_stats.go` | Online count emits ephemeral realtime events with `schema_version=1`. |
| `internal/admin/repository.go` | System notice changes enqueue `system.notice.updated` through the outbox. |
| `internal/user/repository.go` | Direct character edits enqueue the internal `character.updated` sync event. |
| `internal/auth/repository.go` | Current-character profile edits enqueue the same sync event in the profile transaction. |
| `internal/user/character_update_processor.go` | Character sync fan-out emits actor and party `character.updated` projection events. |
| `pkg/worker/outbox_relay.go` | Infrastructure relay validates durable envelopes, completes injected shared projections and SQL receipts, then writes unchanged Redis stream fields. |
| `internal/notify/stream_consumer.go` | SQL receipt validation, per-instance delivery, DLQ handling, party-list fan-out, and guild subscription revocation. |

## Ownership Matrix

| Boundary | Owner | Authz | Membership / sender | Room selection | History | Event classification | Delivery |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Standard party lifecycle | Party module | Party usecase/repository | Party repository | Party/actor/guild rooms | PostgreSQL | `pkg/event` durable classes | Outbox relay -> stream consumer |
| Redis immediate party lifecycle | Party module | Party quick usecase | Redis party state | Party and quick personal rooms | Redis party state | `pkg/event` Redis-immediate source | Outbox enqueue from Redis-authoritative paths |
| Party chat | Notify handler with party capability checks | Party usecase | Party usecase resolves sender | Party room plus quick personal mirror rooms | Redis list `chat:party:{id}` capped at 100 messages / 24 hours | `chat` ephemeral realtime | Direct Redis stream -> stream consumer |
| Guild chat | Guild repository | Guild usecase/repository | Guild repository | Guild room | Redis stream `guild:{id}:chat` capped at 100 messages / 30 days | `guild.chat` ephemeral realtime | Direct Redis stream -> stream consumer |
| Actor notifications | Notify outbox projector in relay | N/A | Actor room parsing | `actor:{id}` only | PostgreSQL notifications + source receipt | `durable-notification-event` | Insert/skip + receipt before XADD |
| Presence / online count | Stats module | N/A | Connection leases | `public:broadcast` | Redis sorted sets | `system.online_count` ephemeral realtime | Direct Redis stream -> stream consumer |

## Migration Backlog

| Path | Guardrail now | Target |
| --- | --- | --- |
| `enqueueOutboxBestEffort` | Unit test requires zero callsites. | Keep durable mutations on transaction-owned or explicit outbox enqueue paths. |
| `enqueuePartyEventBestEffort` | Unit test requires zero callsites. | Keep Redis immediate slot changes on explicit outbox enqueue paths. |
| `r.rdb.Publish(ctx, "party:events", ...)` | Unit test requires zero durable direct-publish callsites. | Keep durable events outbox-only; use `ws_events` only for ephemeral realtime lanes. |
| `system.notice.updated` clear without aggregate id | Explicit relay validator exception. | Add a stable notice aggregate id or source id in a migration-safe change. |

## Adding or Changing an Event

1. Add the event constant in `pkg/event/publisher.go`.
2. Add metadata in `pkg/event/contract.go` with classes, sources, payload version, and projector side effects.
3. Keep `pkg/event` tests green; they parse `publisher.go` and fail if a public event constant has no metadata.
4. If the event participates in party list refresh or actor notifications, rely on metadata classes; do not add local runtime maps.
5. Add or update the matrix row in this document, including source command, rooms, recipients, side effects, and migration status.
6. Do not add new durable event bypasses through legacy best-effort helpers or `party:events`.


## 2026-10-03 reliability and confidentiality rules

- The matrix's `parties:global` side effect is conditional on verified PUBLIC scope, never an unconditional copy of a party room payload. Explicit GUILD metadata requires a valid guild_id. Missing legacy scope is resolved through the party repository; unavailable/invalid/contradictory scope is suppressed. Deleted parties need scope in their event payload because repository lookup may no longer succeed.
- Shared projection completes in SQL before relay XADD. Notification insert/intentional guest or deleted-actor skip and the source receipt commit atomically. A user-deleted notification is not recreated by retry because its receipt survives. Projection failures stay in SQL outbox; gateway receipt read errors keep PEL pending. Malformed event DLQ writes must succeed before ACK.
- A missing or failing required projector never marks the event completed. Embedded and split relays inject the same source-aware CharacterUpdateProcessor. The committed target plan survives cache invalidation, SQL child event IDs are stable, and gateways never rerun this shared work. Per-instance party scope resolution remains in every gateway.
- Established WS credentials are rechecked before client commands, outbound frames, and each 5-second idle interval. New JWTs have a session-family sid and generation: refresh preserves both, logout revokes sid, identity replacement advances generation with Redis CAS; frontend must reconnect on auth or guest-cookie change.
- Per-group delivery dedupe is a 24-hour optimization, not an exactly-once guarantee. SQL projection receipts, not global Redis seen keys, govern shared effects. New instance groups start at the stream tail; preserve stable per-instance group identities when continuity is needed. Redis stream trimming can remove backlog if a consumer falls farther behind than configured retention. WS buffers are bounded and slow consumers can lose invalidations; REST re-fetch is required after reconnect.
- Old already-ACKed events lost by previous buggy notification handling cannot be recovered just by deploying this code. Inspect retained outbox/stream records before an explicitly planned replay. Do not replay unknown events blindly.


Guest realtime身份目前沿用actor:前綴，但其UUID沒有actors資料列；notification insert以同一SQL的actor存在檢查跳過guest/已刪actor的持久投影，仍允許即時送達。真正DB錯誤使 SQL receipt 保持未完成，relay 從 outbox 重試，不會將 guest 當成假帳號建立；skip 與 receipt 同 transaction。

## Durable projection ownership and migration 0050

See [the complete decision, failure matrix and controlled cutover preconditions](durable-projection-review-2026-10-05.md). `processed_at` continues to mean stream publication; `projection_completed_at` is the separate durable-effects receipt. No public envelope fields, notification recipients, permission checks or tail-only gateway startup are changed. Existing processed rows remain unverified; no automatic backfill/replay or blanket quarantine is performed. Legacy pending rows block new relay readiness until separately approved preflight resolution. Old and new durable owners must not overlap during cutover.


### Applicant aggregate read failures

The applicant aggregate reader propagates actor-ref SMEMBERS and required-list LRANGE failures without returning partial applications. Both applicant GETs use their existing sanitized 500; the authenticated guest-cancel alias stops before cancellation when that shared read fails. These error branches introduce no application/admission/history/outbox write or new event. Existing party-cache/index read housekeeping and successful cancellation events remain unchanged. See the [aggregate read-error decision](applicant-aggregate-read-error-review-2026-10-14.md).

### Pending application discovery

Fresh Redis-only standard application creation registers both applicant discovery
directions together with the application row/mapping/actor reference. The existing
internal character.updated producer and source-aware projector are unchanged;
this supplies targets for a later profile source instead of adding a new event or
repairing completed journals. The source receipt remains the eventual-convergence
barrier. Cosmetic projection preserves application identity/status and runtime TTL,
while creation intentionally renews list/reference retention. A failed create
attempts guarded compensation; Redis command errors and SQL/Redis failure windows
still require explicit handling. See [the decision and unexecuted verification
status](pending-application-profile-review-2026-10-06.md).

Foreground list renewal also renews every retained application's ID mapping and
actor recovery member, preserving longer/persistent shared lookup retention.
Normal replacement compares the caller's raw list under WATCH; explicit acceptance
compensation retains its separate restoration contract. No new event, recipient,
receipt or projection owner is introduced. Cosmetic projection still preserves
TTL. The source-backed retention defect and unexecuted accelerated coverage are
documented in [the lookup-retention decision](application-lookup-retention-review-2026-10-06.md).

### Consumer startup lifecycle

Consumer group 初始化是 entrypoint 的同步啟動門檻：新 group 仍從 `$` 開始，BUSYGROUP 保留既有 cursor 與 PEL。初始化失敗不啟動消費迴圈，也不開放 HTTP/WebSocket listener；embedded relay 的 SQL cutover preflight 更早完成。這不更改事件 envelope、shared projection owner、授權或 ACK/DLQ 規則，也不保證 runtime delivery readiness。啟動後 Redis read/reclaim retry 沿用現有行為；故障修正後重新啟動與 timeout 限制見 [startup lifecycle 決策](startup-lifecycle-review-2026-10-05.md)。

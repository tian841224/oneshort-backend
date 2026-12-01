# Guild workflows and backend contracts

This document describes the implemented guild system, including the weekly confirmation repair in migration `0049`. It is source-grounded documentation, not a proposal. The runtime API prefix is `/api/v2`; paths below are relative to it.

## Architecture and ownership

- [`internal/guild/handler.go`](../internal/guild/handler.go) binds HTTP input and maps domain errors to HTTP status/code pairs.
- [`usecase.go`](../internal/guild/usecase.go) owns actor/role checks, input normalization, HTML sanitization, cycle selection, and matching orchestration.
- [`domain.go`](../internal/guild/domain.go) defines API shapes and the repository/use-case interfaces.
- The split `repository_*.go` files own PostgreSQL transactions and reads. Chat history is the Redis-backed exception.
- [`match.go`](../internal/guild/match.go) is the deterministic, storage-independent planner.
- [`pkg/worker/guild_weekly_match.go`](../pkg/worker/guild_weekly_match.go) triggers the weekly job. [`cmd/server/main.go`](../cmd/server/main.go) wires guild membership verification into the party module and starts the worker.
- Guild mutations enqueue durable events into `outbox_events` in the same transaction as their data changes. The outbox relay and notification module own delivery. See [`event_contract.md`](event_contract.md) for the cross-module contract.

## Actors, memberships, and roles

Membership belongs to an actor (`guild_members.user_id` references `actors.id`), not to an individual character. An actor's active characters supply names and matching candidates. The same actor can belong to multiple guilds; migration `0032` removed the old one-guild unique index.

| Operation | Required access |
| --- | --- |
| Browse/search guilds and view the public guild profile/officers | Public |
| Create a guild; view own guild list; request to join | Authenticated actor |
| Members, announcements, chat, own preferences/calendar, guild party list, generated match history | Current member |
| Review join requests, create/pin announcements, boss configuration/member settings, preview/confirm matches | Leader or officer |
| Edit or delete an announcement | Its officer author, or the guild leader |
| Update profile/settings, transfer leadership, change officer/member roles, disband | Leader |
| Kick another member | Leader may kick officer/member; officer may kick member only |
| Leave | The membership's actor |

`GetMember` and member lists require an active guild. `IsActorInGuild`, `IsActorGuildOfficer`, and `IsCharacterInGuild` expose the same current-membership checks to the party and websocket modules. The guild use case requires a nonzero authenticated actor UUID; it does not require a particular linked login provider.

### Create, join, leave, and disband

1. Creating a guild inserts an active guild and its `LEADER` membership atomically. Display names may repeat; slugs include a UUID suffix.
2. `OPEN` joins add membership immediately. `PASSWORD` compares a bcrypt hash before adding membership. `APPROVAL` creates a `PENDING` request for officer review.
3. Approving a request inserts membership and changes request status to `APPROVED` in one transaction. Rejection changes status to `REJECTED`, with an optional sanitized reason. Capacity is rechecked under a guild-row lock for both direct admission and approval.
4. Leaving/kicking deletes membership and evicts that actor's characters from **recruiting** guild-party slots. Counts, leader and status are recalculated; an empty affected party is closed. Active parties are not evicted by this path.
5. A leaving leader is replaced by the earliest-joined officer, or earliest-joined remaining member. The last member leaving makes the guild inactive.
6. Explicit leadership transfer locks the guild and rechecks the original actor's current leader role inside the transaction. A stale concurrent second transfer is rejected, preventing two leaders.
   The same applies to kick, role change and disband: the use case supplies a `MemberMutationGuard` (rules in `member_authorization.go`) and the repository evaluates it inside the mutating transaction, after locking the guild row and then the actor/target member rows (`ORDER BY user_id FOR UPDATE`). The use case's earlier unlocked read is only a fast reject. Role-changing and member-removing transactions also verify before commit that a non-empty guild still has exactly one `LEADER`, otherwise they return `ErrGuildLeaderInvariant` and roll back. Lock order across the module is guild row, then member rows.
   Every other role-gated guild write is authorized the same way inside its own transaction through `withAuthorizedGuildTx` (guild row lock, then the actor's member row `FOR SHARE`, then the use case's guard): join-request review, guild settings update, announcement create/update/delete/pin, BOSS config, preferences, and the manual match draft / cancel / confirm and user-triggered persist. The guild row lock already serializes every membership writer, so the actor's role cannot change before commit. Announcement edit rights (author vs leader) are decided on the locked actor row, not by a flag the use case computed earlier. Join-request review now locks the guild row before the request row (it used to be the reverse). The scheduled (cron) match persist has no actor and is accepted only as `triggered_by = CRON`. Guild chat posts go to Redis and are only pre-checked by the use case.
7. Disband marks the guild inactive, removes memberships and closes every non-closed guild-visible party, including expired parties. It emits guild/actor invalidations.

Preferences can remain as reusable defaults after leave. They are not eligible for matching without current membership. Weekly confirmations are deleted through their membership foreign key, so rejoining does not resurrect a previous confirmation.

## HTTP surface

| Method and path | Purpose |
| --- | --- |
| `GET /guilds`, `GET /guilds/:id` | Public search/profile |
| `POST /guilds`, `GET /guilds/me` | Create; list own guilds |
| `PUT /guilds/:id`, `PATCH /guilds/:id` | Partial profile/settings update |
| `DELETE /guilds/:id` | Disband |
| `POST /guilds/:id/join` | Join/request admission according to mode |
| `GET /guilds/:id/members` | Current member roster and active characters |
| `GET /guilds/:id/join-requests`, `PATCH /guilds/:id/join-requests/:rid` | Pending requests; review |
| `DELETE /guilds/:id/me` | Leave |
| `POST /guilds/:id/transfer` | Transfer to `new_leader_user_id` |
| `PATCH /guilds/:id/members/:uid/role`, `DELETE /guilds/:id/members/:uid` | Change role; kick |
| `GET /guilds/:id/announcements`, `POST /guilds/:id/announcements` | List/create announcements |
| `PUT /guilds/:id/announcements/:aid`, `DELETE /guilds/:id/announcements/:aid` | Edit/delete announcement |
| `PATCH /guilds/:id/announcements/:aid/pin` | Set pinned state |
| `GET /guilds/:id/chat`, `POST /guilds/:id/chat` | Bounded chat history/send |
| `GET /guilds/:id/me/preferences`, `PUT /guilds/:id/me/preferences` | Read/replace own defaults and cycle confirmation |
| `GET /guilds/:id/boss-configs`, `PUT /guilds/:id/boss-configs` | Read/upsert boss templates |
| `GET /guilds/:id/match/member-settings?boss_id=...` | Officer view of per-character boss/time preferences |
| `POST /guilds/:id/match` | Dry-run preview or persist a draft |
| `GET /guilds/:id/match-runs/current-draft` | Current upcoming-cycle draft |
| `POST /guilds/:id/match-runs/:runId/generate` | Confirm edited assignments using `draft_revision` |
| `GET /guilds/:id/me/match-history` | Generated runs for this guild |
| `GET /guilds/:id/parties`, `GET /guilds/:id/me/calendar` | Guild party list; actor-scoped boss calendar |

`GET /guilds/me` returns `guilds` plus the legacy `guild`/`membership` pair pointing to the most recently joined guild. The match-history endpoint is membership-gated, but its SQL returns **guild-wide generated runs**, not only runs containing the caller.

### Partial profile updates and clearing values

Both PUT and PATCH preserve omitted fields. Explicit clearing is distinct from omission:

- `description: null`, an empty string, or sanitized HTML with no text clears the description.
- `icon_url: null` or a blank string clears the icon.
- `member_limit: null` or `0` means unlimited. Negative values are invalid. A positive limit cannot be below the current membership count.
- `min_level: null` resets to `0`; the column is not nullable. Omission retains its current value.
- Switching away from `PASSWORD` clears the stored join-password hashes. Switching into it requires a nonblank password unless already in that mode. An omitted/blank password while remaining in password mode preserves the hash.

The input's JSON presence bits survive sanitization, so clearing no longer silently becomes an unchanged field. Guild names are trimmed; HTML descriptions are sanitized; icon URLs are validated. The guild `min_level` value is currently profile metadata: join admission does **not** enforce a character-level threshold. Boss configuration minimum levels are enforced by the planner.

## Preferences and one-cycle participation

A character preference contains:

- `character_id`: an active character owned by the actor
- Ordered `boss_ids`: preference ranking
- `time_slots`: unique half-hour indices, `0..335`
- `auto_schedule`: `true` or absent means automatic participation; `false` means manual mode
- `confirmed_this_week`: readback of a persisted confirmation for the server-selected target cycle

Despite the compatibility field name, `confirmed_this_week` is for the **upcoming matching cycle**, not the browser's current calendar week. The response includes `cycle_start` and `cycle_end`; clients should display those boundaries instead of deriving their own week.

### Cycle definition

The system uses Asia/Taipei. The cycle begins on the next Monday at 00:00, including when the request itself arrives on Monday (which targets the following Monday). `cycle_end` is the following Sunday at 23:59:59.999999999 in that zone. Timestamps are returned in UTC. Slot `0` is that Monday 00:00, slot `1` is 00:30, and slot `335` is Sunday 23:30.

Example: a request on Thursday 2026-10-01 in Taipei targets Monday 2026-10-05 00:00 Taipei (`2026-10-04T16:00:00Z`). Thursday's scheduled job uses exactly the same cycle calculation.

### Save/read semantics

`PUT /guilds/:id/me/preferences` remains a full preference replacement. The per-character `confirmed_this_week` field is optional:

- `true`: insert/update the character's current target-cycle confirmation
- `false`: delete that cycle's confirmation
- Omitted: preserve that character's existing confirmation
- Removing a character from the full preference replacement removes its current-cycle confirmation

Weekly state lives in `guild_weekly_participations`, not in the reusable `character_preferences` JSON. Preferences and confirmation changes commit together. Writes recheck current membership and active character ownership inside the transaction. Reads hydrate the boolean from the cycle-keyed table, so old confirmations automatically read false for the next cycle without a scheduled cleanup job.

Legacy aggregate `boss_ids`/`time_slots`/`character_ids` input remains supported and is expanded into per-character preferences. Duplicate character preference entries are merged; boss rank keeps first occurrence order, time slots are sorted/deduplicated, and the last explicitly supplied boolean wins.

A character enters the automatic planning pool when it has valid preferences and either automatic mode is enabled (including legacy omission) **or** its manual confirmation is true for that cycle. Turning off automatic mode alone does not confirm participation.

## Matching and generation

### Shared eligibility and planning

`buildGuildMatchPlan` is used by both officer previews and cron:

1. Load stored preferences joined to current memberships in an active guild.
2. Hydrate manual confirmation for the requested cycle.
3. Load only active, currently owned characters.
4. Exclude characters already occupying a filled slot in a `RECRUITING` or `ACTIVE`, scheduled, guild-visible boss party in that guild/cycle.
5. Expand per-character preferences and run `BuildMatchPlan`.

The planner iterates half-hour slots in chronological order, boss preference ranks, and sorted boss IDs. It respects enabled boss configurations, minimum levels, member limits and job-class requirements. It favors earlier eligible times. Automatically planned characters are assigned at most once in a cycle and their actors at most once per day; one team does not use multiple characters from the same actor.

Job slots support one or multiple allowed classes, required `count` and class `max_count` ceilings. Unrestricted capacity fills the remaining slots. The response includes generated teams, unmatched candidate information and reasons such as `INSUFFICIENT_CANDIDATES` and `JOB_SLOT_UNFILLABLE`.

Officer match requests may select bosses and override the minimum team size, minimum level and slot template for that run. Explicit boss selection enables the selected boss for that request. These overrides do not rewrite the stored templates.

### Manual lifecycle

- `dry_run: true` returns an in-memory plan with no draft, party, or outbox write.
- A non-dry run with teams replaces the current draft with a `DRAFT` run. Earlier drafts are marked `CANCELLED`. An empty plan cancels the current draft and returns `run: null`.
- Confirmation supplies the draft's `updated_at` timestamp as `draft_revision`, encoded as RFC3339/RFC3339Nano. The repository locks the draft and rejects an obsolete revision with HTTP 409 / `GUILD_MATCH_DRAFT_REVISION_CONFLICT`.
- The client may edit assignments and leader, but not the number/order of parties, boss, time slot, scheduled time, capacity, minimum, or job-slot shape.
- Characters are resolved from the current roster; submitted user/name/class/level snapshots are not trusted. The leader must be one of the assigned characters, levels and slot constraints must hold, and a character cannot appear twice inside one party.
- Intentional officer overrides allow multiple characters of one actor in a party, an actor in multiple parties on a day, and a character in multiple parties within the submitted plan. These differ deliberately from automatic planning heuristics and are covered by existing tests.
- Characters already assigned to another active guild boss party for the cycle are filtered again during confirmation. Underfilled or job-invalid plans are removed; displaced characters retain unmatched information. If no teams remain, the run becomes `CANCELLED`; otherwise it becomes `GENERATED`.

### Transactional write boundary

Match writes lock the active guild to serialize competing generation, leave/disband and preference mutations. Immediately before creating parties, the repository locks and re-reads each assigned active character and current membership; a stale/deactivated/nonmember character fails the transaction rather than creating an invalid party. Current names/classes/levels are used for party slot construction and notifications. Leadership transfer and membership removal use the same guild-first lock order.

Generated parties are PostgreSQL-authoritative, `BOSS`, `visibility = GUILD`, `generated_by_match = true`, and initially `RECRUITING`. They have actual filled slots plus any allowed unfilled capacity, no password/approval requirement, and disallow quick-login players. Their target stores the boss option UUID; read projections resolve its display name. The active-until timestamp is scheduled time plus two hours.

Generated party creation and per-member notifications are in the same transaction as the run update. `party.created` goes to the guild room; assignment notifications go to actor rooms. All these party event payloads explicitly carry `guild_id` and `visibility: GUILD`.

### Weekly worker

The worker runs Thursday at 08:00 Asia/Taipei. A renewable Redis lock coordinates replicas (30-minute lease, renewal every 10 minutes); release uses a separate bounded context. Without Redis, the worker has no distributed lock, though repository locking and run checks still prevent overlapping generated runs from overtaking a draft.

Cron skips a guild/cycle that already has a non-dry `DRAFT` or `GENERATED` run. Otherwise it generates directly without an officer confirmation window. One guild's failure is logged and does not stop other guilds. The worker schedules the next Thursday: it has no startup catch-up and no same-week retry queue for a missed/failed run.

## Party views, calendar, and content

- Guild parties are filtered to `visibility = GUILD` and the selected guild. Default lists exclude closed/expired parties; explicit type/status/history filters are supported.
- The personal calendar is based on the caller's active characters in filled slots of scheduled recruiting/active guild boss parties. It starts at today's Taipei midnight and extends through at least seven days and the end of the upcoming match cycle.
- Announcements store sanitized HTML body, title, author and pinned state in PostgreSQL. Officer authors can edit their own; leaders can moderate all. Lists return at most 50, with pinned entries first. Creating an announcement trims older unpinned entries to the remaining space; pinned entries themselves have no count limit, so more than 50 pinned entries are not all visible in one list response.
- Chat stores sanitized HTML in the Redis stream `guild_chat:{guild_id}`, limited to 100 messages and 30-day retention. Reads support an exclusive Redis message-ID `before` cursor and return chronological order. Chat publishes an ephemeral `guild.chat` event to `ws_events`; it is not an SQL-backed notification/outbox history.

## Storage and events

| Storage | Purpose |
| --- | --- |
| `guilds` | Profile, join mode/password hashes, capacity, active flag, level metadata |
| `guild_members` | Current actor memberships and role/join timestamp |
| `guild_join_requests` | Pending/approved/rejected admission review |
| `guild_announcements` | Durable authored/pinned guild content |
| `guild_member_preferences` | Reusable aggregate/per-character defaults |
| `guild_weekly_participations` | `(guild_id, character_id, cycle_start)` confirmation, member owner, confirmed timestamp |
| `guild_boss_configs` | Per-guild boss capacity, minimum level, job slots, enabled flag |
| `guild_match_runs` | Draft/generated/cancelled state, cycle, draft JSON, revision timestamp, generated IDs and skip reasons |
| `parties`, `party_slots` | Generated and ordinary guild parties and live assignments |
| `outbox_events` | Transaction-owned durable domain events |
| Redis `guild_chat:{id}` / `ws_events` | Bounded chat / realtime transport |

Important migrations: `0027` guild runtime, `0028` duplicate names, `0029`/`0030` per-character preferences, `0031` draft state, `0032` multiple guilds, `0033` draft revision timestamp, `0035` incremental runs, `0036` HTML content, `0043` guild level metadata, and `0049` cycle confirmation.

Guild rooms are `guild:{id}` and `guild:{id}:officers`; personal invalidations use actor rooms. Membership removal, role changes and disband emit the actor/guild events needed by websocket subscription revocation. A removed actor cannot keep access merely by retaining an old websocket room subscription. Generated-party and membership-eviction party events include private guild visibility metadata for downstream routing.

## Verification and current limits

Run with the repository's Go version and a disposable migrated PostgreSQL database:

```sh
go test -p 2 ./internal/guild ./pkg/worker
go test -p 2 -tags unit ./internal/guild ./pkg/worker
TEST_DATABASE_URL='postgres://.../oneshort_test?sslmode=disable' go test -p 2 -tags integration ./internal/guild
```

The integration helper seeds schema via the normal migration path; guild chat integration tests use miniredis. Never point this test suite at a production database.

Regression coverage includes nullable omission/null/blank semantics; weekly confirmation persistence, cancellation and omission-preservation; exclusion after cycle rollover; identical officer-preview/cron eligibility; former-member and inactive-character exclusion; stale draft rejection at generation time; private generated event metadata; and stale leadership transfer rejection. Existing suites cover admission limits, multi-guild behavior, job constraints, intentional manual overrides, draft revision/state transitions, announcements, chat retention, generated parties and calendars.

Limits to preserve or address deliberately:

- The compatibility field name `confirmed_this_week` means the server's upcoming target cycle. Do not calculate its meaning from a client-local week.
- Preference changes do not automatically regenerate an existing draft or undo an already generated party. Officer confirmation remains an explicit manual override operation.
- Match-history reads are guild-wide; the `/me/` route does not make the returned run list actor-private.
- Automatic duplicate-assignment exclusion uses current recruiting/active party slots, not a durable per-character completion ledger. Closed/expired parties do not exclude a character.
- Guild `min_level` is not a join admission check.
- Chat history append and realtime publish are separate Redis operations. A publish error can follow a successfully stored message; clients must not assume the history write was rolled back.
- Weekly opt-in is cycle-scoped and expires logically, but old confirmation rows are not periodically purged while membership remains. Membership/character deletion cascades remove them.
- No automatic worker catch-up, guaranteed retry, or external calendar synchronization is implemented.


Authorization membership/role reads use the primary database, including websocket subscriptions. A lagging replica may serve ordinary display lists but cannot reauthorize a kicked member or demoted officer after the revocation event.

# Party lifecycle and durability

This describes the implemented `/api/v2` party routes and their storage boundaries.

## Storage and privacy

- Public immediate parties (including quick parties and guest-led standard parties) keep their live roster, applications, and guest snapshots in Redis. Scheduled and guild parties have PostgreSQL rows and Redis read caches.
- A durable party remains durable if its schedule is changed to “now.” The Redis cache envelope records this independently of `scheduled_at`. Immediate parties cannot be changed into scheduled parties: PATCH/replace returns a validation error; create a scheduled party instead.
- Guild privacy requires an authoritative guild ID and current guild membership. Missing guild metadata fails closed. `GetParty`, password verification, mutations, chat capability resolution, and room access enforce the same rule. Public lists exclude guild-scoped rows, including cache hits.
- Update, replacement, warmup, and idle-sweep projections preserve `guild_id`, visibility, revision, quick flags, and storage classification. Old Redis cache envelopes are checked against primary database metadata and upgraded in place. A failed metadata check must not grant access or remove a live list index.
- Party event payloads identify their visibility and guild when available. The notification projector also resolves authoritative scope before lobby projection. Guild events must never reach `parties:global`.

Sources: `repository_party_read.go`, `repository_party_write.go`, `repository_lifecycle.go`, `repository_redis.go`, `usecase_helpers.go`, `usecase_lookup.go`, `repository_events.go`.

## Slots and membership

- Every SQL slot lookup/update/delete binds both the route party ID and slot ID. Usecases independently verify that the selected slot belongs to the authorized party.
- A party has one to six slots; the leader's occupied slot cannot be cleared or reassigned through the slot editor. Occupied slots must be emptied before deletion. Membership/capacity counts are derived from occupancy.
- `UpdateSlot` rejects clearing or replacing an occupied character/guest identity; use kick/leave so activity locks and accepted applications are cleaned up. Manual placeholders without an identity remain editable.
- Individual slot mutations share the immediate-party lock with editor, membership, and close operations. Creating an immediate application reloads the snapshot after acquiring the lock, preventing a pre-lock read from overwriting a concurrent membership change.
- Durable slot mutation refresh events are written inside the SQL transaction. Immediate slot and quick snapshot changes commit participation history and semantic outbox events together; a failed commit restores the prior Redis snapshot and returns an error. Event IDs are deterministic for the same snapshot, event, and destination.
- Standard Redis-only replacement preserves an existing guest occupant's display/job/level snapshot and guest identity flag by occupant UUID, including a permitted cross-slot move or swap. Destination slot requirements and ordering remain unchanged; character enrichment cannot replace a trusted guest profile or attach actor/code fields. Quick replacement retains its separate behavior. See the [guest identity decision](party-replace-guest-identity-review-2026-10-14.md).

Sources: `usecase_slot.go`, `repository_slot.go`, `repository_application.go`, `repository_quick_events.go`, `immediate_lock.go`.

## Quick creation initialization

Before this initializer, an authenticated caller with an explicit character claim resolves that exact character from primary. The usecase requires its current owner to match the actor and its active flag to be true, then copies the current profile into a request-local viewer. Missing, transferred or inactive claims return the existing 400 validation envelope; a lookup error retains the 500 create-failed envelope. Neither path reaches created events, runtime publication, history or cache/expiry updates. No other character is selected, and an invalid nonempty claim is not converted into a guest. See the [identity decision and measured regressions](quick-host-identity-review-2026-10-05.md).

Quick creation supplies the complete HOST identity to the repository before the first runtime publication. A private initializer holds the same per-party lease as quick joins/edits: commit the existing created outbox event, write one complete Redis snapshot, then commit initial participation history and updated events in a separate SQL transaction. The usecase does not save a second roster snapshot. Ordinary leader fields remain unset; initial updated events still reach the party and HOST personal room.

Creation failure uses bounded background compensation with WATCH and the exact originally encoded snapshot bytes, including password ciphertext. Only the unchanged owned snapshot and its indexes/references are removed. A newer roster is preserved and the cleanup error is surfaced. A possibly applied Redis write is not retried as a whole roster; only confirmed WATCH conflicts are retried.

All room types, guest and originally characterless-actor profile fallbacks, guest cookie issuance and same-identity multiple-room behavior remain unchanged. The character lookup is a validation snapshot; the party lease does not serialize a later character merge/deactivation with publication. This is not an all-or-nothing cross-store protocol or a strict websocket ordering guarantee. Once initialization begins, the earlier created event may survive failure; a lost SQL commit acknowledgment can also leave history/updated events durable despite an unsuccessful API response. Lease loss, process crash or failed compensation still require operational recovery. See the [full initialization decision and verification limits](quick-create-initialization-review-2026-10-04.md).

## Quick admission identity

New quick joins reuse creation's primary-backed resolver after the existing-member early return and password gate. An actor's exact selected character must still be active and owned by that actor before installing either a PENDING application or a new member. Profile fields are copied into the request-local viewer; shared claims and the primary row are never changed by admission.

Accepting a stored PENDING application is a fresh admission decision. After HOST authorization, its stored `actor:<uuid>` key supplies the applicant principal; neither the acting HOST nor the old profile owner grants access. The exact application character is revalidated against primary and its current profile is used for the new member/slot. Only successful installation advances the accepted actor application's profile and display name. Guest application-time job/level snapshots remain intact.

Missing, inactive or transferred characters return the existing validation envelope; primary-read failures remain server errors. Failure leaves PENDING and admission state unchanged, without admission history/events or cache invalidation. Rejection/cancellation remain available. Guest and originally characterless actors need no character query, and valid actors may still join multiple quick rooms. This does not add a standard-party activity lock, revoke sessions, revalidate an existing member retry, or change quick-enter and HOST management.

The guarantee covers state committed before the primary validation read. The party lease does not serialize later character mutations with Redis publication. See the [decision, baseline evidence and verification limits](quick-admission-identity-review-2026-10-05.md).

## Durable standard application eligibility

Standard Apply already validates the requested character's ownership and active state from primary. A later acceptance is a fresh admission: after reviewer authorization and the existing PENDING/party checks, the SQL transaction separately rereads the exact applicant character under `FOR SHARE`. Its current profile and actor ID drive compatibility, the returned application and event identities. The lock is held through the slot, party, application, history-trigger and outbox commit.

Missing/inactive applicants receive `400 / PARTY_APPLICATION_VALIDATION_FAILED`; database failures remain server errors. Both the standard review endpoint and its authenticated-actor guest-route alias map this typed validation consistently. Rejection leaves all admission rows, competing pending applications, history, events and cache invalidation unchanged. Reject/cancel remain available, and reactivating the same character permits retrying the preserved application.

The winner boundary is the character row lock. A deactivation that commits first is observed after the acceptance wait and prevents admission. If acceptance locks an active character first, it commits before the waiting deactivation can proceed. Later deactivation remains permitted for an existing member. This adds no session policy, membership-removal rule, or ongoing activity reservation for future parties; the same character may still join multiple future parties. Redis-only standard admission uses the additional guard below; quick admission retains its separate consistency boundary.

See the [measured failure, decision, lock-order analysis and regression coverage](standard-application-eligibility-review-2026-10-05.md).

## Redis-only standard admission eligibility

Standard PUBLIC immediate PENDING acceptance now acquires the primary applicant
character `FOR SHARE` before the Redis party lease, matching character projection's
SQL-to-Redis order. After taking the lease it rechecks mapping, exact application,
party, C, guestness and PENDING, uses the locked canonical profile, and retains
the same SQL transaction through Redis publication and history/outbox commit.
All admission-time SQL reads reuse that transaction, including member display,
legacy scope/upgrade history and competing-profile fallback, so a single-connection pool works.

Missing/inactive C receives the same typed 400 validation. No admission state or
semantic events change; the failed review's acquired activity reservation is
released. Redis success removes the pending payload/mapping/ref rather than
creating a SQL ACCEPTED row. Reject, cancel, reactivation, genuine characterless
guests, immediate exclusion and scheduled multiple memberships remain supported.

Deactivation-first prevents admission; admission-first permits later deactivation
after commit without eviction. Redis can be visible before SQL commit, and existing
SQL-failure restoration is compensation, not cross-store atomicity. Crash,
lease-loss, partial-write and ambiguous-commit windows remain. The owner-unchanged
deactivation proof is not an account-merge/original-principal guarantee.
See the [measured baseline and decision](immediate-application-eligibility-review-2026-10-05.md).

## Fresh pending application profile discovery

Standard Redis-only application creation writes its list row, application mapping,
actor reference and bidirectional applicant discovery references in one watched
Redis transaction. LPUSH ordering, duplicate-PENDING checks and the party lease
remain unchanged. Renewing the list renews every retained applicant's discovery
score, including guest IDs and retained rejected rows. Shared character keys use
Redis 7 EXPIRE NX/GT so shorter-lived parties cannot shorten another live party's
finite discovery-key lifetime.

Failed creation attempts exact-payload compensation under WATCH. It removes only
its own list row/mapping/actor reference and recomputes discovery from current
survivors with remaining TTL. Missing lists are never rebuilt; changed/duplicate
owned rows or undecodable rows fail cleanup before metadata deletion. Partial
Redis command failures and failed compensation remain visible errors, not a claim
of transaction rollback. Existing acceptance guards and projector no-resurrection
behavior remain unchanged. The source-backed correction and unexecuted runtime
verification are documented in [the pending profile decision](pending-application-profile-review-2026-10-06.md).

## Retained application lookup lifetime

Append and normal application/editor list replacement renew each retained row's
application mapping and actor recovery member with the list. Atomic lookup TTL
maintenance initializes missing keys, extends shorter finite deadlines, and keeps
longer or persistent shared actor keys. Guest and authenticated actor identities
remain distinct. Legacy pending snapshots need one primary owner lookup; admission
reuses its existing SQL transaction and captures that owner plan for compensation.

Normal replacements WATCH and compare the original raw list, rejecting expiry or
concurrent changes rather than reconstructing a stale snapshot. Explicit acceptance
compensation remains intentional reconstruction and preserves captured independent
mapping/actor retention. Heartbeats do not extend application lists, unrenewed lists
still expire, and close/idle behavior is unchanged. No new independent per-row age
policy or historical repair job is introduced. Source evidence, alternatives and
the unexecuted accelerated tests are recorded in [the retention decision](application-lookup-retention-review-2026-10-06.md).

## Close and idle behavior

- A standard, guest-led, or quick close uses the repository lifecycle path. Read the current runtime snapshot before removing any Redis artifacts.
- Close emits disband/status events to the party and relevant personal rooms, clears actor activity locks, clears pending application references, removes the recruitment expiry entry, and releases guest activity locks only when they still belong to this party.
- Closed immediate snapshots remain available for 72 hours. This short detail/list cache is separate from durable participation history.
- The activity closer checks once a minute. An initial idle warning is due after one hour; the party becomes hidden. The final warning follows after another 55 minutes and closure follows a five-minute grace period. Liveness clears both warning markers and restores an auto-hidden party. A stale expiry selection cannot close a newly confirmed party.
- A quick party with no recoverable creator uses a distinct `MISSING_CREATOR` close reason.

Sources: `repository_lifecycle.go`, `repository_redis.go`, `list_scope.go`, `pkg/worker/activity_closer.go`.

## SQL snapshot replacement departures

Standard PUT on a database-backed party calculates old-minus-final occupied identities under the existing SQL locks. Truly departed characters lose only this party’s active applications and matching activity reservations, within the roster/history/outbox transaction. A surviving identity is retained regardless of slot ordering; another surviving character owned by the same actor keeps actor-level history active. Rejected/cancelled application history and unrelated parties’ data remain. This does not repair Redis-authoritative departure reservations or change explicit occupancy input semantics. See the [decision and verification](party-replace-sql-departure-review-2026-10-14.md).

## Durable personal history

`GET /api/v2/actors/me/party-history?limit=20&offset=0` returns `{ "data": [...], "total": n }`.

- The default page size is 20, capped at 100. Offset defaults to zero. Ordering is deterministic (`joined_at` descending, then party ID descending), and `total` remains correct for an empty/out-of-range page.
- Migration 0048 adds an actor/party participation ledger. Multiple characters owned by one actor produce one party history entry. The leader role is retained if that actor led the party.
- The query includes participation active within the previous 30 days. Leaving or being kicked ends that actor's participation without deleting it. Later unrelated party activity does not extend a departed actor's history window.
- PostgreSQL party/slot triggers record durable-party joins, departures, closures, and deletion. Successful immediate/quick mutation snapshots record actor participation separately from transient applications and Redis retention.
- The ledger survives application deletion, character deletion, party deletion, and Redis loss; deleting the actor removes its history. It contains a display name, party type, dates, role, and observed member count, never guest tokens or join passwords.
- Migration backfills recoverable durable-party memberships. Already-deleted applications and expired historical Redis snapshots cannot be reconstructed. Existing live Redis snapshots are backfilled when loaded/upgraded or next mutated.

Sources: `history_handler.go`, `repository_history.go`, `migrations/0048_party_participation_history.up.sql`.

## Guest sessions and login claims

- A standard guest's stored pending application yields `viewer_capabilities.chat_reason=PENDING_APPROVAL`, without membership, chat, or channel access. Password-protected pending parties return a redacted detail for recovery; rejection/cancellation clears pending state and only an occupied guest slot upgrades it to membership. Cancellation rechecks the application's pending status under the party lock.
- Identity verification reads the existing guest hash and positive TTL. Websocket revalidation does not write or renew the session; missing, expired, and revoked sessions fail verification.
- Creating a guest profile with an expired/revoked token creates a fresh token rather than reviving the old identity. Cookie issuance/clear responses include `X-Oneshort-Guest-Session: changed`; the token itself is not exposed in that header.
- Login claims preserve the guest cookie on `LOCK_BUSY`, `SAVE_FAILED`, `ACTIVITY_CONFLICT`, or `NO_CHARACTER`. Discovery failures return an error instead of pretending there were no parties to claim. A successful terminal claim revokes the guest Redis session before clearing the cookie.
- Claims increment party revisions so realtime consumers can refresh ownership and participation. Frontend cleanup must preserve retryable saved-party sessions and avoid clearing a newer guest session created during the request.

Sources: `usecase_quick.go`, `usecase_helpers.go`, `usecase_guest_party.go`, `repository_application.go`, `usecase_guest_claim.go`, `handler_guest_claim.go`, `handler_party.go`.

## Operational limits

Redis and PostgreSQL do not share a transaction. Quick runtime writes use compensating restoration if their SQL history/outbox commit fails; a simultaneous restoration failure is surfaced to the caller and logged by the request path. A process crash between the two stores still requires operational recovery. Standard immediate creation retains its existing bounded-retry/outbox-first ordering, so an event can be durable even if the final Redis write fails. Do not describe outbox relay retries as recovering an event that was never inserted.

The live immediate roster still depends on persistent, correctly configured Redis; durable history does not reconstruct a lost live roster. Deploy migration 0048 before this code. Keep Redis persistence and no-eviction protections enabled, and monitor failures in lifecycle/history writes and outbox delivery.

## Verification

Regression coverage includes cross-party SQL slot IDs, malformed guild scope, old cache metadata, durable parties changed to “now,” guild update/warmup privacy, history after leave/delete/Redis loss, 30-day filtering and empty-page totals, transaction-failure snapshot restoration, deterministic quick event IDs, and guest verification/revocation behavior. Run the `unit` and `integration` tagged party tests with PostgreSQL and Redis; race-enabled integration tests also exercise immediate application contention.


## Post-PR concurrency and identity checks

Character display refresh never writes a stale whole party from a read request. The projector acquires the common per-party lock and reloads immediate state before updating it; durable caches are invalidated so SQL remains authoritative. Legacy cache metadata upgrades use compare-and-set and preserve TTL, avoiding resurrection of a concurrent close or accepted roster.

Actor merge transfers the participation ledger to the surviving actor in the same database transaction. Overlapping party rows combine earliest join, latest activity, leader precedence and the latest summary/count; an active participation remains active. Source ledger rows are removed only after the merge succeeds.


History snapshot application is monotonic per party: migration0048 also stores a last-snapshot timestamp, serializes updates at that row, and ignores older whole-party actor sets. Late legacy cache upgrades cannot end a newer member or recreate a member missing from a newer snapshot. Individual summary/count updates preserve newer values. Read-side index repair and sliding metadata refresh watch the actual current snapshot, and closed retention is not extended by stale reads.

`party_history_snapshot_versions` stores only party UUID and last accepted snapshot timestamp. The 30-day history window filters queries; it does not automatically delete ledger or marker rows. Retain markers for as long as old snapshots can be replayed; any future history retention/garbage-collection policy must coordinate ledger and markers rather than independently deleting ordering protection.


## Legacy list fallback repair

The immediate-party list's legacy-envelope fallback uses the same current-state metadata refresh as other read-side repair. After the detail path attempts its guarded upgrade, list processing never saves its earlier complete snapshot again. Indexes and member references are derived from a fresh WATCH read; a concurrently deleted key is not recreated and a closed snapshot's bytes and remaining retention are preserved. A competing WATCH write can make this best-effort repair a no-op. This preserves storage state without promising a linearizable list response. See [the decision and regression coverage](legacy-list-refresh-review-2026-10-05.md).

## SQL retained-slot character movement

A validated full PUT can move or swap existing character occupants with retained source IDs and fixed explicit slot_order regardless of request array ordering. Only surviving moved sources are temporarily cleared inside the SQL transaction; true departures keep the existing cleanup phase. Final history keeps survivors active with the original joined_at, and current ACCEPTED rows/reservations remain exact. The leader identity stays unchanged even if its occupied slot moves. This does not relax single-slot PATCH rules or placeholder constraints. See the [original character-move decision](party-replace-sql-move-review-2026-10-14.md); order permutations are covered by the separate correction below.

## SQL snapshot slot-ID integrity

Every resolved SQL replacement slot ID must be unique before any mutation. Repeated retained IDs otherwise let sequential writes disagree with the declared final roster, membership counts, departure cleanup and actor history. SQL-only repository validation rejects these malformed snapshots before staging, while multiple new ID-less slots receive independent IDs and remain supported. See the [guard decision and regression](party-replace-sql-slot-id-review-2026-10-14.md).

## SQL final slot-order mapping

Validated SQL snapshots use a pure prewrite blocker plan and order-only temporary updates inside the existing transaction, after removed-empty deletion and before character clearing. Only retained old holders needed by a different final ID stage; temporary orders are distinct and disjoint from every old/final order. Checked SMALLINT allocation does not change the accepted request order range or position fallback. New/removed empty slots and character moves compose with the final order mapping, independent of request array order. Original identities, ACCEPTED provenance and reservations are preserved; PENDING tie-breaking uses final orders. History may advance its normal clocks but order-only staging does not create departure transitions. Duplicate final orders still fail SQL uniqueness, duplicate IDs retain prewrite rejection, and every write failure rolls back before cache publication. See the [order decision and verification](party-replace-sql-order-review-2026-10-14.md).

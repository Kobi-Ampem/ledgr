# Engineering log

Real bugs (symptom, root cause, fix, lesson) and failed ideas (with numbers), newest last.

## 2 Dec 2026: concurrent migrators crashed on CREATE TABLE IF NOT EXISTS

- **Symptom.** The test that starts 8 migrators at once failed in 7 of the 8 with
  `duplicate key value violates unique constraint "pg_type_typname_nsp_index"`.
- **Root cause.** The first version took the advisory lock inside each migration's
  transaction, but created the `schema_migrations` table before that, unlocked.
  `CREATE TABLE IF NOT EXISTS` checks for the table and then creates it; two sessions can both
  see "no table" and both try to create it, and the loser hits the catalog's unique index.
  The `IF NOT EXISTS` makes the statement idempotent, not safe under concurrency.
- **Fix.** One connection takes a session-level `pg_advisory_lock` before anything else and
  holds it for the whole run; every migration runs on that connection. 5 of 5 runs pass.
- **Lesson.** "Idempotent" and "safe to run twice at the same time" are different properties.
  Several replicas starting together after a deploy is exactly the second case.

## 2 Dec 2026: failed idea, a property test that mostly tested refusals

- **What I tried.** The first property-based test drew a random transfer type and two random
  accounts out of five (one system, three users, one merchant) and an amount from -10 to 50,000.
- **Numbers.** Over 100 runs, 21 of 1,603 steps posted (1.3%). Almost every step was refused
  as invalid, so the invariants were checked against books that barely moved. It still caught a
  planted bug (floor check removed) because one overdraft got through to the database CHECK.
- **Root cause.** Most random type and account pairs are not allowed (a TRANSFER needs two user
  accounts, and so on). On top of that, rapid deliberately favours edge values, so the "rare"
  branch written as `IntRange(0, 9) == 0` was not rare at all.
- **Fix.** Draw accounts of the right kinds for the type 9 times in 10 (the rare branch is a
  middle value, 5), and a non-positive amount 1 time in 20. Three runs: 382 to 540 posted
  (25 to 36%), 632 to 705 refused for insufficient funds, 219 to 262 invalid. The planted bug
  is now caught after 0 or 1 runs.
- **Lesson.** Count what a property test actually exercises before trusting a green result.

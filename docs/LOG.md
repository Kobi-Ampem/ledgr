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

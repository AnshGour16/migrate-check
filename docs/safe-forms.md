# Safe forms

Each section is referenced from `migrate-check` output. These are patterns, not
guarantees: test them against a staging copy of the real table.

---

## lock-timeout

Every brief `ACCESS EXCLUSIVE` statement can still cause a long outage if it
queues behind a running query. Always give it a deadline:

```sql
SET lock_timeout = '2s';
ALTER TABLE users ADD COLUMN last_seen timestamptz;
```

If it times out (SQLSTATE `55P03`), retry with exponential backoff and jitter.
Do not retry in a tight loop.

**PgBouncer caveat:** under transaction pooling, `SET lock_timeout` may not apply
to the session that runs the DDL. Run migrations on a direct connection, or set
the parameter at the role/database level for the migration user.

---

## expand-contract

For a type change that rewrites the table. This is **not** a pure-SQL fix — it
requires an application deploy.

```sql
-- 1. Expand: catalog-only, ACCESS EXCLUSIVE for a few ms
ALTER TABLE users ADD COLUMN age_v2 bigint;

-- 2. Mirror writes while the app still writes the old column
CREATE OR REPLACE FUNCTION sync_users_age() RETURNS trigger AS $$
BEGIN
  NEW.age_v2 := NEW.age;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER users_age_sync
BEFORE INSERT OR UPDATE ON users
FOR EACH ROW EXECUTE FUNCTION sync_users_age();

-- 3. Backfill in batches; no long lock
UPDATE users
SET age_v2 = age
WHERE id IN (
  SELECT id FROM users WHERE age_v2 IS NULL LIMIT 10000
);
-- repeat until zero rows, with a short sleep between batches

-- 4. Deploy the app reading age_v2 (and still writing age, via the trigger)

-- 5. Contract: switch the app to write age_v2, then drop the trigger and the
--    old column under a lock_timeout
DROP TRIGGER users_age_sync ON users;
ALTER TABLE users DROP COLUMN age;
```

**The trap:** if you backfill without the trigger, every write that lands during
the backfill is lost. If you point the trigger the wrong way after cutover, you
lose writes in the other direction. Stage this.

---

## not-null

On Postgres 12+, a validated `CHECK` lets `SET NOT NULL` skip the full scan.

```sql
ALTER TABLE users
  ADD CONSTRAINT users_email_not_null CHECK (email IS NOT NULL) NOT VALID;

ALTER TABLE users VALIDATE CONSTRAINT users_email_not_null;

ALTER TABLE users ALTER COLUMN email SET NOT NULL;

ALTER TABLE users DROP CONSTRAINT users_email_not_null;
```

`VALIDATE CONSTRAINT` takes `SHARE UPDATE EXCLUSIVE` and does not block reads or
writes.

---

## defaults

A non-volatile default is metadata-only on Postgres 11+. A volatile one rewrites.

```sql
-- fast: constant or stable default
ALTER TABLE users ADD COLUMN status text NOT NULL DEFAULT 'pending';

-- fast: now() is stable
ALTER TABLE users ADD COLUMN created_at timestamptz DEFAULT now();

-- SLOW: gen_random_uuid(), random(), clock_timestamp(), nextval() rewrite
ALTER TABLE users ADD COLUMN token uuid;                    -- nullable first
UPDATE users SET token = gen_random_uuid() WHERE token IS NULL;  -- batch
ALTER TABLE users ALTER COLUMN token SET DEFAULT gen_random_uuid();
```

Unknown functions are treated as volatile. That is deliberate.

---

## constraints

```sql
ALTER TABLE users ADD CONSTRAINT age_positive CHECK (age > 0) NOT VALID;
ALTER TABLE users VALIDATE CONSTRAINT age_positive;
```

The validating form scans every row under `ACCESS EXCLUSIVE`.

---

## foreign-keys

```sql
ALTER TABLE orders
  ADD CONSTRAINT fk_orders_user FOREIGN KEY (user_id) REFERENCES users(id) NOT VALID;

ALTER TABLE orders VALIDATE CONSTRAINT fk_orders_user;
```

Without `NOT VALID`, the statement locks both tables against writes and scans
the referencing table.

---

## indexes

```sql
CREATE INDEX CONCURRENTLY idx_users_age ON users (age);
```

Concurrent builds do not block reads or writes, but they:

- cannot run inside a transaction block;
- take longer;
- can leave an `INVALID` index if they fail.

Check for one after a failed build:

```sql
SELECT indexrelid::regclass
FROM pg_index
WHERE NOT indisvalid;
```

---

## reindex-concurrently

A plain `REINDEX` rebuilds the index under `ACCESS EXCLUSIVE`. The concurrent
form takes only `SHARE UPDATE EXCLUSIVE`:

```sql
REINDEX (CONCURRENTLY) TABLE users;
```

It cannot run inside a transaction block. On Postgres 12+ it also rebuilds the
table's indexes one at a time; a failure can leave an invalid index, so check
`pg_index` afterwards.

---

## unique

```sql
CREATE UNIQUE INDEX CONCURRENTLY uq_users_email ON users (email);
ALTER TABLE users ADD CONSTRAINT uq_users_email UNIQUE USING INDEX uq_users_email;
```

The second statement adopts the already-built index instead of building a new one
under `ACCESS EXCLUSIVE`.

Pre-flight the data first:

```sql
SELECT email, count(*) FROM users GROUP BY email HAVING count(*) > 1;
```

---

## deploy-order

`DROP COLUMN` and `RENAME COLUMN` are metadata-only, and both break running code
instantly.

Never rename in place. Add the new name, dual-write, backfill, switch reads,
then drop the old one. The migration is the easy part; the deploy order is the
work.

---

## repack

`VACUUM FULL`, `CLUSTER`, `SET TABLESPACE`, `SET LOGGED`/`SET UNLOGGED` and
`SET ACCESS METHOD` rewrite the table under `ACCESS EXCLUSIVE`. For an online
rewrite:

```bash
pg_repack --table users --no-superuser-check
```

`pg_repack` needs the extension installed and takes a brief lock at the end.

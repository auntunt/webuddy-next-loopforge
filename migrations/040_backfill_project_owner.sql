-- Manual operational backfill for legacy projects created without an owner (owner_id = 0).
-- Assigns owner_id to the earliest platform admin user so fail-closed project isolation applies consistently.
UPDATE projects
SET owner_id = (
    SELECT COALESCE(
        (SELECT u.id
         FROM users u
         INNER JOIN platform_admins pa ON LOWER(TRIM(pa.login_name)) = LOWER(TRIM(u.login_name))
         ORDER BY u.id ASC
         LIMIT 1),
        (SELECT id FROM users ORDER BY id ASC LIMIT 1),
        0
    )
)
WHERE owner_id = 0;

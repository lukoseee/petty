-- Keycloak's own role and database, next to Petty's in the same Postgres.
-- Idempotent: runs as an init script on a fresh volume, and `make keycloak-up`
-- runs it again so volumes created before Keycloak was added get it too.
-- Dev credentials only; the VM sets its own.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'keycloak') THEN
        CREATE ROLE keycloak LOGIN PASSWORD 'keycloak';
    END IF;
END
$$;

SELECT 'CREATE DATABASE keycloak OWNER keycloak'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'keycloak')\gexec

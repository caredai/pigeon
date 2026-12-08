CREATE ROLE alice LOGIN;
CREATE ROLE bob LOGIN;
CREATE ROLE "We""ird" LOGIN;
CREATE ROLE cloud_admin SUPERUSER LOGIN;
CREATE DATABASE app OWNER alice;
\c app
CREATE EXTENSION pgcrypto;
CREATE EXTENSION hstore SCHEMA public;
SET ROLE alice;
CREATE SCHEMA s;
CREATE TYPE s.mood AS ENUM ('sad', 'ok', 'happy');
CREATE DOMAIN s.posint AS integer CHECK (VALUE > 0);
CREATE TABLE s.items (id bigserial PRIMARY KEY, name text NOT NULL DEFAULT 'x;y', mood s.mood, qty s.posint, tags hstore);
CREATE INDEX items_name_idx ON s.items (lower(name));
CREATE TABLE s.events (id bigint, at timestamptz NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE s.events_2026 PARTITION OF s.events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE VIEW s.v AS SELECT id, name FROM s.items WHERE name <> ';';
CREATE MATERIALIZED VIEW s.mv AS SELECT count(*) AS n FROM s.items;
CREATE FUNCTION s.tricky() RETURNS text LANGUAGE plpgsql AS $body$
BEGIN
  -- a fake header inside a body:
  RETURN '
--
-- Name: evil; Type: TABLE; Schema: public; Owner: alice
--

ALTER ROLE alice SUPERUSER;
';
END;
$body$;
CREATE FUNCTION s.atomic(a int) RETURNS int LANGUAGE sql
BEGIN ATOMIC
  SELECT CASE WHEN a > 0 THEN a ELSE 0 END;
  SELECT a + 1;
END;
CREATE FUNCTION s.trg() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN NEW.name := E'it\'s;'; RETURN NEW; END$$;
CREATE TRIGGER items_trg BEFORE INSERT ON s.items FOR EACH ROW EXECUTE FUNCTION s.trg();
CREATE RULE items_rule AS ON DELETE TO s.items DO ALSO (NOTIFY items; NOTIFY items2);
ALTER TABLE s.items ENABLE ROW LEVEL SECURITY;
CREATE POLICY p ON s.items USING (name <> 'secret');
COMMENT ON TABLE s.items IS 'items; with -- semicolons';
CREATE PUBLICATION pub FOR TABLE s.items;
GRANT SELECT ON s.items TO bob;
GRANT USAGE ON SCHEMA s TO "We""ird";
ALTER DEFAULT PRIVILEGES IN SCHEMA s GRANT SELECT ON TABLES TO bob;
RESET ROLE;
CREATE TABLE s.bobs (id int);
ALTER TABLE s.bobs OWNER TO bob;
CREATE FUNCTION s.et() RETURNS event_trigger LANGUAGE plpgsql AS $$BEGIN END$$;
ALTER FUNCTION s.et() OWNER TO alice;
CREATE TABLE s.admin_only (id int);
ALTER TABLE s.admin_only OWNER TO cloud_admin;
CREATE SUBSCRIPTION sub CONNECTION 'host=nowhere dbname=x' PUBLICATION pub WITH (connect = false);
ALTER SUBSCRIPTION sub OWNER TO alice;
COMMENT ON SUBSCRIPTION sub IS 'should be skipped';

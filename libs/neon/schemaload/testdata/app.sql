--
-- PostgreSQL database dump
--

\restrict MlAtN6QknMw45Ih23XY03l0lmsbeHOdZu9ejhCTej1j4ym2f0LPokzV7uQ8d0D6

-- Dumped from database version 18.6 (Debian 18.6-1.pgdg13+2)
-- Dumped by pg_dump version 19.0

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: s; Type: SCHEMA; Schema: -; Owner: alice
--

CREATE SCHEMA s;


ALTER SCHEMA s OWNER TO alice;

--
-- Name: hstore; Type: EXTENSION; Schema: -; Owner: -
--

CREATE EXTENSION IF NOT EXISTS hstore WITH SCHEMA public;


--
-- Name: EXTENSION hstore; Type: COMMENT; Schema: -; Owner: 
--

COMMENT ON EXTENSION hstore IS 'data type for storing sets of (key, value) pairs';


--
-- Name: pgcrypto; Type: EXTENSION; Schema: -; Owner: -
--

CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public;


--
-- Name: EXTENSION pgcrypto; Type: COMMENT; Schema: -; Owner: 
--

COMMENT ON EXTENSION pgcrypto IS 'cryptographic functions';


--
-- Name: mood; Type: TYPE; Schema: s; Owner: alice
--

CREATE TYPE s.mood AS ENUM (
    'sad',
    'ok',
    'happy'
);


ALTER TYPE s.mood OWNER TO alice;

--
-- Name: posint; Type: DOMAIN; Schema: s; Owner: alice
--

CREATE DOMAIN s.posint AS integer
	CONSTRAINT posint_check CHECK ((VALUE > 0));


ALTER DOMAIN s.posint OWNER TO alice;

--
-- Name: atomic(integer); Type: FUNCTION; Schema: s; Owner: alice
--

CREATE FUNCTION s.atomic(a integer) RETURNS integer
    LANGUAGE sql
    BEGIN ATOMIC
 SELECT
         CASE
             WHEN (a > 0) THEN a
             ELSE 0
         END AS "case";
 SELECT (a + 1);
END;


ALTER FUNCTION s.atomic(a integer) OWNER TO alice;

--
-- Name: et(); Type: FUNCTION; Schema: s; Owner: alice
--

CREATE FUNCTION s.et() RETURNS event_trigger
    LANGUAGE plpgsql
    AS $$BEGIN END$$;


ALTER FUNCTION s.et() OWNER TO alice;

--
-- Name: trg(); Type: FUNCTION; Schema: s; Owner: alice
--

CREATE FUNCTION s.trg() RETURNS trigger
    LANGUAGE plpgsql
    AS $$BEGIN NEW.name := E'it\'s;'; RETURN NEW; END$$;


ALTER FUNCTION s.trg() OWNER TO alice;

--
-- Name: tricky(); Type: FUNCTION; Schema: s; Owner: alice
--

CREATE FUNCTION s.tricky() RETURNS text
    LANGUAGE plpgsql
    AS $$
BEGIN
  -- a fake header inside a body:
  RETURN '
--
-- Name: evil; Type: TABLE; Schema: public; Owner: alice
--

ALTER ROLE alice SUPERUSER;
';
END;
$$;


ALTER FUNCTION s.tricky() OWNER TO alice;

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: admin_only; Type: TABLE; Schema: s; Owner: cloud_admin
--

CREATE TABLE s.admin_only (
    id integer
);


ALTER TABLE s.admin_only OWNER TO cloud_admin;

--
-- Name: bobs; Type: TABLE; Schema: s; Owner: bob
--

CREATE TABLE s.bobs (
    id integer
);


ALTER TABLE s.bobs OWNER TO bob;

--
-- Name: events; Type: TABLE; Schema: s; Owner: alice
--

CREATE TABLE s.events (
    id bigint,
    at timestamp with time zone NOT NULL
)
PARTITION BY RANGE (at);


ALTER TABLE s.events OWNER TO alice;

--
-- Name: events_2026; Type: TABLE; Schema: s; Owner: alice
--

CREATE TABLE s.events_2026 (
    id bigint,
    at timestamp with time zone CONSTRAINT events_at_not_null NOT NULL
);


ALTER TABLE s.events_2026 OWNER TO alice;

--
-- Name: items; Type: TABLE; Schema: s; Owner: alice
--

CREATE TABLE s.items (
    id bigint NOT NULL,
    name text DEFAULT 'x;y'::text NOT NULL,
    mood s.mood,
    qty s.posint,
    tags public.hstore
);


ALTER TABLE s.items OWNER TO alice;

--
-- Name: TABLE items; Type: COMMENT; Schema: s; Owner: alice
--

COMMENT ON TABLE s.items IS 'items; with -- semicolons';


--
-- Name: items_id_seq; Type: SEQUENCE; Schema: s; Owner: alice
--

CREATE SEQUENCE s.items_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


ALTER SEQUENCE s.items_id_seq OWNER TO alice;

--
-- Name: items_id_seq; Type: SEQUENCE OWNED BY; Schema: s; Owner: alice
--

ALTER SEQUENCE s.items_id_seq OWNED BY s.items.id;


--
-- Name: mv; Type: MATERIALIZED VIEW; Schema: s; Owner: alice
--

CREATE MATERIALIZED VIEW s.mv AS
 SELECT count(*) AS n
   FROM s.items
  WITH NO DATA;


ALTER MATERIALIZED VIEW s.mv OWNER TO alice;

--
-- Name: v; Type: VIEW; Schema: s; Owner: alice
--

CREATE VIEW s.v AS
 SELECT id,
    name
   FROM s.items
  WHERE (name <> ';'::text);


ALTER VIEW s.v OWNER TO alice;

--
-- Name: events_2026; Type: TABLE ATTACH; Schema: s; Owner: alice
--

ALTER TABLE ONLY s.events ATTACH PARTITION s.events_2026 FOR VALUES FROM ('2026-01-01 00:00:00+00') TO ('2027-01-01 00:00:00+00');


--
-- Name: items id; Type: DEFAULT; Schema: s; Owner: alice
--

ALTER TABLE ONLY s.items ALTER COLUMN id SET DEFAULT nextval('s.items_id_seq'::regclass);


--
-- Name: items items_pkey; Type: CONSTRAINT; Schema: s; Owner: alice
--

ALTER TABLE ONLY s.items
    ADD CONSTRAINT items_pkey PRIMARY KEY (id);


--
-- Name: items_name_idx; Type: INDEX; Schema: s; Owner: alice
--

CREATE INDEX items_name_idx ON s.items USING btree (lower(name));


--
-- Name: items items_rule; Type: RULE; Schema: s; Owner: alice
--

CREATE RULE items_rule AS
    ON DELETE TO s.items DO (
 NOTIFY items;

 NOTIFY items2;
);


--
-- Name: items items_trg; Type: TRIGGER; Schema: s; Owner: alice
--

CREATE TRIGGER items_trg BEFORE INSERT ON s.items FOR EACH ROW EXECUTE FUNCTION s.trg();


--
-- Name: items; Type: ROW SECURITY; Schema: s; Owner: alice
--

ALTER TABLE s.items ENABLE ROW LEVEL SECURITY;

--
-- Name: items p; Type: POLICY; Schema: s; Owner: alice
--

CREATE POLICY p ON s.items USING ((name <> 'secret'::text));


--
-- Name: pub; Type: PUBLICATION; Schema: -; Owner: alice
--

CREATE PUBLICATION pub WITH (publish = 'insert, update, delete, truncate');


ALTER PUBLICATION pub OWNER TO alice;

--
-- Name: pub items; Type: PUBLICATION TABLE; Schema: s; Owner: alice
--

ALTER PUBLICATION pub ADD TABLE ONLY s.items;


--
-- Name: sub; Type: SUBSCRIPTION; Schema: -; Owner: alice
--

CREATE SUBSCRIPTION sub CONNECTION 'host=nowhere dbname=x' PUBLICATION pub WITH (connect = false, slot_name = 'sub', streaming = parallel);


ALTER SUBSCRIPTION sub OWNER TO alice;

--
-- Name: SUBSCRIPTION sub; Type: COMMENT; Schema: -; Owner: alice
--

COMMENT ON SUBSCRIPTION sub IS 'should be skipped';


--
-- Name: SCHEMA s; Type: ACL; Schema: -; Owner: alice
--

GRANT USAGE ON SCHEMA s TO "We""ird";


--
-- Name: TABLE items; Type: ACL; Schema: s; Owner: alice
--

GRANT SELECT ON TABLE s.items TO bob;


--
-- Name: DEFAULT PRIVILEGES FOR TABLES; Type: DEFAULT ACL; Schema: s; Owner: alice
--

ALTER DEFAULT PRIVILEGES FOR ROLE alice IN SCHEMA s GRANT SELECT ON TABLES TO bob;


--
-- PostgreSQL database dump complete
--

\unrestrict MlAtN6QknMw45Ih23XY03l0lmsbeHOdZu9ejhCTej1j4ym2f0LPokzV7uQ8d0D6


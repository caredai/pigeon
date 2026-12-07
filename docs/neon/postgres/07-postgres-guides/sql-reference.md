---
title: "Postgres SQL Quick Reference (Data Types & Functions)"
category: "Postgres Guides"
lang: en
canonical: "./sql-reference.md"
fetched_at: "2026-12-06"
sources:
  - title: "Postgres data types"
    url: "https://neon.com/docs/data-types/introduction"
    last_updated: "2026-06-05"
  - title: "Postgres Array data type"
    url: "https://neon.com/docs/data-types/array"
    last_updated: "2026-06-05"
  - title: "Postgres Boolean data type"
    url: "https://neon.com/docs/data-types/boolean"
    last_updated: "2026-06-05"
  - title: "Postgres Date and Time data types"
    url: "https://neon.com/docs/data-types/date-and-time"
    last_updated: "2026-06-05"
  - title: "Postgres Character data types"
    url: "https://neon.com/docs/data-types/character"
    last_updated: "2026-06-05"
  - title: "Postgres JSON data types"
    url: "https://neon.com/docs/data-types/json"
    last_updated: "2026-06-05"
  - title: "Postgres Decimal data types"
    url: "https://neon.com/docs/data-types/decimal"
    last_updated: "2026-06-05"
  - title: "Postgres Floating-point data types"
    url: "https://neon.com/docs/data-types/floating-point"
    last_updated: "2026-06-05"
  - title: "Postgres Integer data types"
    url: "https://neon.com/docs/data-types/integer"
    last_updated: "2026-06-05"
  - title: "Postgres tsvector data type"
    url: "https://neon.com/docs/data-types/tsvector"
    last_updated: "2026-06-05"
  - title: "Postgres UUID data type"
    url: "https://neon.com/docs/data-types/uuid"
    last_updated: "2026-06-05"
  - title: "Postgres functions"
    url: "https://neon.com/docs/functions/introduction"
    last_updated: "2026-10-02"
  - title: "Postgres array_agg() function"
    url: "https://neon.com/docs/functions/array_agg"
    last_updated: "2026-06-05"
  - title: "Postgres avg() function"
    url: "https://neon.com/docs/functions/avg"
    last_updated: "2026-06-05"
  - title: "Postgres COUNT() function"
    url: "https://neon.com/docs/functions/count"
    last_updated: "2026-06-05"
  - title: "Postgres max() function"
    url: "https://neon.com/docs/functions/max"
    last_updated: "2026-06-05"
  - title: "Postgres sum() function"
    url: "https://neon.com/docs/functions/sum"
    last_updated: "2026-06-05"
  - title: "Postgres array_length() function"
    url: "https://neon.com/docs/functions/array_length"
    last_updated: "2026-06-05"
  - title: "Postgres age() function"
    url: "https://neon.com/docs/functions/age"
    last_updated: "2026-06-05"
  - title: "Postgres current_timestamp() function"
    url: "https://neon.com/docs/functions/current_timestamp"
    last_updated: "2026-06-05"
  - title: "Postgres date_trunc() function"
    url: "https://neon.com/docs/functions/date_trunc"
    last_updated: "2026-06-05"
  - title: "Postgres extract() function"
    url: "https://neon.com/docs/functions/extract"
    last_updated: "2026-06-05"
  - title: "Postgres now() function"
    url: "https://neon.com/docs/functions/now"
    last_updated: "2026-06-05"
  - title: "Postgres array_to_json() function"
    url: "https://neon.com/docs/functions/array_to_json"
    last_updated: "2026-06-05"
  - title: "Postgres json() Function"
    url: "https://neon.com/docs/functions/json"
    last_updated: "2026-06-05"
  - title: "Postgres json_agg() function"
    url: "https://neon.com/docs/functions/json_agg"
    last_updated: "2026-06-05"
  - title: "Postgres json_array_elements() function"
    url: "https://neon.com/docs/functions/json_array_elements"
    last_updated: "2026-06-05"
  - title: "Postgres json_build_object() function"
    url: "https://neon.com/docs/functions/json_build_object"
    last_updated: "2026-06-05"
  - title: "Postgres json_each() function"
    url: "https://neon.com/docs/functions/json_each"
    last_updated: "2026-06-05"
  - title: "Postgres JSON_EXISTS() Function"
    url: "https://neon.com/docs/functions/json_exists"
    last_updated: "2026-06-05"
  - title: "Postgres json_extract_path() function"
    url: "https://neon.com/docs/functions/json_extract_path"
    last_updated: "2026-06-05"
  - title: "Postgres json_extract_path_text() Function"
    url: "https://neon.com/docs/functions/json_extract_path_text"
    last_updated: "2026-06-05"
  - title: "Postgres json_object() function"
    url: "https://neon.com/docs/functions/json_object"
    last_updated: "2026-06-05"
  - title: "Postgres json_populate_record() function"
    url: "https://neon.com/docs/functions/json_populate_record"
    last_updated: "2026-06-05"
  - title: "Postgres JSON_QUERY() Function"
    url: "https://neon.com/docs/functions/json_query"
    last_updated: "2026-06-05"
  - title: "Postgres json_scalar() Function"
    url: "https://neon.com/docs/functions/json_scalar"
    last_updated: "2026-06-05"
  - title: "Postgres json_serialize() Function"
    url: "https://neon.com/docs/functions/json_serialize"
    last_updated: "2026-06-05"
  - title: "Postgres JSON_TABLE() function"
    url: "https://neon.com/docs/functions/json_table"
    last_updated: "2026-06-05"
  - title: "Postgres json_to_record() function"
    url: "https://neon.com/docs/functions/json_to_record"
    last_updated: "2026-06-05"
  - title: "Postgres JSON_VALUE() Function"
    url: "https://neon.com/docs/functions/json_value"
    last_updated: "2026-10-09"
  - title: "Postgres jsonb_array_elements() function"
    url: "https://neon.com/docs/functions/jsonb_array_elements"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_each() function"
    url: "https://neon.com/docs/functions/jsonb_each"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_extract_path() function"
    url: "https://neon.com/docs/functions/jsonb_extract_path"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_extract_path_text() Function"
    url: "https://neon.com/docs/functions/jsonb_extract_path_text"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_object() function"
    url: "https://neon.com/docs/functions/jsonb_object"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_populate_record() function"
    url: "https://neon.com/docs/functions/jsonb_populate_record"
    last_updated: "2026-06-05"
  - title: "Postgres jsonb_to_record() function"
    url: "https://neon.com/docs/functions/jsonb_to_record"
    last_updated: "2026-06-05"
  - title: "Postgres dense_rank() function"
    url: "https://neon.com/docs/functions/dense_rank"
    last_updated: "2026-06-05"
  - title: "Postgres lag() window function"
    url: "https://neon.com/docs/functions/window-lag"
    last_updated: "2026-06-05"
  - title: "Postgres lead() window function"
    url: "https://neon.com/docs/functions/window-lead"
    last_updated: "2026-06-05"
  - title: "Postgres rank() window function"
    url: "https://neon.com/docs/functions/window-rank"
    last_updated: "2026-06-05"
  - title: "Postgres concat() function"
    url: "https://neon.com/docs/functions/concat"
    last_updated: "2026-06-05"
  - title: "Postgres substring() function"
    url: "https://neon.com/docs/functions/substring"
    last_updated: "2026-06-05"
  - title: "Postgres lower() function"
    url: "https://neon.com/docs/functions/lower"
    last_updated: "2026-06-05"
  - title: "Postgres regexp_match() function"
    url: "https://neon.com/docs/functions/regexp_match"
    last_updated: "2026-06-05"
  - title: "Postgres regexp_replace() function"
    url: "https://neon.com/docs/functions/regexp_replace"
    last_updated: "2026-06-05"
  - title: "Postgres trim() function"
    url: "https://neon.com/docs/functions/trim"
    last_updated: "2026-06-05"
  - title: "Postgres abs() function"
    url: "https://neon.com/docs/functions/math-abs"
    last_updated: "2026-06-05"
  - title: "Postgres random() function"
    url: "https://neon.com/docs/functions/math-random"
    last_updated: "2026-06-05"
  - title: "Postgres round() function"
    url: "https://neon.com/docs/functions/math-round"
    last_updated: "2026-06-05"
---

# Postgres SQL Quick Reference (Data Types & Functions)

> Languages: **English** | [简体中文](./sql-reference.zh-CN.md)

A consolidated quick-reference index of Neon's 60 PostgreSQL data type and built-in function guides—covering syntax signatures, key gotchas, indexing/performance notes, and version requirements (including PostgreSQL 17 SQL/JSON additions).

---

## 1. Data Types

> Source Hub: [Postgres data types](https://neon.com/docs/data-types/introduction) (updated 2026-06-05)

| Data Type | Storage / Variants | Summary & Typical Use | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| **Array** | `type[]`, `type[][]` (multi-dimensional) | Ordered, typed collections in a single column (tags, phone numbers, series) without a join table. | **1-based indexing**; supports slicing, `ANY`, `unnest()`, `||`, and **GIN indexes** (`@>`, `&&`). Can be less performant and harder to query than normalized tables at scale. | [Array](https://neon.com/docs/data-types/array) |
| **Boolean** | `BOOLEAN` (1 byte) | Three-valued logic (`TRUE`, `FALSE`, `NULL`); accepts `t/f`, `yes/no`, `on/off`, `1/0`. | `NULL` means *unknown* and does **not** evaluate to `FALSE` in conditionals. Aggregates with `bool_and()` / `bool_or()`. | [Boolean](https://neon.com/docs/data-types/boolean) |
| **Date & Time** | `DATE`, `TIME`, `TIMESTAMP`, `TIMESTAMPTZ`, `INTERVAL` (1 μs resolution) | Moments, times of day, and durations; `TIMESTAMPTZ` normalizes timezone-aware input to UTC internally. | Prefer `TIMESTAMPTZ` for global apps; index date/time columns for range queries & sorting; watch Daylight Saving Time (DST) boundaries; supports `OVERLAPS`, `EXTRACT`, `AGE`. | [Date and time](https://neon.com/docs/data-types/date-and-time) |
| **Character** | `CHAR(n)`, `VARCHAR(n)`, `TEXT` | Fixed-length (`CHAR`), length-capped (`VARCHAR`), and unlimited (`TEXT`) strings. | No meaningful performance difference between the three in Postgres; `CHAR(n)` space-pads shorter strings. Use `VARCHAR(n)` only when max-length validation is desired; otherwise prefer `TEXT`. | [Character](https://neon.com/docs/data-types/character) |
| **JSON / JSONB** | `JSON` (text), `JSONB` (decomposed binary) | Semi-structured documents without schema migrations; operators `->`, `->>`, `@>`, `jsonb_set`. | **Prefer `JSONB`** for almost all workloads: supports **GIN indexes** and fast containment queries. Use `JSON` only if exact input whitespace/key order must be preserved. | [JSON](https://neon.com/docs/data-types/json) |
| **Decimal / Numeric** | `DECIMAL(p, s)` / `NUMERIC(p, s)` (exact) | Exact arbitrary-precision arithmetic for financial, currency, and scientific calculations. | Never approximates (unlike floats), but slower than floating-point math. Choose realistic precision/scale to avoid unnecessary storage and CPU overhead. | [Decimal](https://neon.com/docs/data-types/decimal) |
| **Floating-Point** | `REAL` (4 B, ~6 digits), `DOUBLE PRECISION` (8 B, ~15 digits) | Approximate binary floats for sensor, statistical, and scientific workloads; supports `infinity`, `-infinity`, `NaN`. | Subject to compounding rounding errors—**never use for currency** (use `NUMERIC`/`DECIMAL` instead). | [Floating point](https://neon.com/docs/data-types/floating-point) |
| **Integer** | `SMALLINT` (2 B), `INTEGER` (4 B), `BIGINT` (8 B); `SERIAL`/`BIGSERIAL` | Signed whole numbers (no unsigned integer types in Postgres). | Integer division truncates fractions; `INTEGER` caps at ~2.1 billion (use `BIGINT` for larger counters/IDs). Right-sizing to `SMALLINT` reduces memory/cache footprint. | [Integer](https://neon.com/docs/data-types/integer) |
| **`tsvector`** | Sorted lexeme list with positions & A–D weights | Full-text search document representation queried via `@@`, `to_tsquery()`, and `ts_rank()`. | Use `to_tsvector('english', text)` for stemming & stop-word removal; index with **GIN**. Updating `tsvector` can be CPU-intensive—use triggers or async jobs for heavy writes. | [Tsvector](https://neon.com/docs/data-types/tsvector) |
| **UUID** | `UUID` (128-bit, 8-4-4-4-12 hex) | Globally unique, non-enumerable distributed primary keys. | Generate natively with `gen_random_uuid()` (no extension needed) or `uuid-ossp`'s `uuid_generate_v4()`. Random UUIDs can cause B-tree index fragmentation on large tables. | [UUID](https://neon.com/docs/data-types/uuid) |

---

## 2. Built-in Functions Overview

> Source Hub: [Postgres functions](https://neon.com/docs/functions/introduction) (updated 2026-10-02)

### Aggregate Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `array_agg()` | `array_agg(expression [ORDER BY ...]) -> anyarray` | Collects values across rows into a single Postgres array; supports `DISTINCT` and `FILTER`. | Holds all aggregated elements in memory—paginate large result sets. Alternatives: `string_agg()`, `json_agg()`. | [array_agg](https://neon.com/docs/functions/array_agg) |
| `avg()` | `avg(expression) -> numeric \| double precision` | Arithmetic mean; works as both aggregate and window function. | Silently skips `NULL` (returns `NULL` if all inputs are `NULL`). Returns `numeric` for int/numeric inputs and `double precision` for floats. | [avg](https://neon.com/docs/functions/avg) |
| `COUNT()` | `COUNT(*) \| COUNT(col) \| COUNT(DISTINCT col) -> bigint` | Counts rows, non-null values, or distinct non-null values. | `COUNT(*)` is faster than `COUNT(col)` or `COUNT(DISTINCT col)` because it skips null/uniqueness checks. For massive tables, estimate via `pg_class.reltuples` or `postgresql-hll`. | [count](https://neon.com/docs/functions/count) |
| `max()` | `max(expression) -> same as expression` | Returns largest value across rows (numeric, date, timestamp); works as window function. | Ignores `NULL` (returns `NULL` if all values are `NULL`). Benefits directly from a B-tree index on the target column. | [max](https://neon.com/docs/functions/max) |
| `sum()` | `sum([DISTINCT] expression) -> numeric type` | Totals numeric values; also works as a running-total window function. | Promotes output type to avoid overflow (`smallint`/`int` → `bigint`; `bigint`/`numeric` → `numeric`). Skips `NULL` and returns **`NULL` (not `0`)** when no rows match—wrap with `COALESCE(..., 0)` if needed. | [sum](https://neon.com/docs/functions/sum) |

### Array Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `array_length()` | `array_length(anyarray, dimension int) -> int` | Returns the number of elements along a given 1-based dimension. | Returns `NULL` if the array is `NULL` or the dimension does not exist. Use a functional index if filtering large tables by length. Compare with `cardinality()` (total elements across all dimensions) and `array_dims()`. | [array_length](https://neon.com/docs/functions/array_length) |

### Date & Time Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `age()` | `age(ts1, ts2) -> interval` / `age(ts) -> interval` | Symbolic difference in years-months-days between two timestamps (or between `ts` and today at midnight). | Can return **negative intervals** if the end timestamp precedes the start timestamp. Use `-` for exact elapsed time without symbolic calendar decomposition. | [age](https://neon.com/docs/functions/age) |
| `current_timestamp` | `current_timestamp [(precision 0..6)] -> timestamptz` | Current date/time fixed at **transaction start** (alias for `now()`). | Uses the session's timezone. Unlike `clock_timestamp()`, stays constant throughout a transaction (ideal for consistent multi-row audit timestamps). | [current_timestamp](https://neon.com/docs/functions/current_timestamp) |
| `date_trunc()` | `date_trunc(field, source [, time_zone]) -> timestamp \| interval` | Truncates a timestamp or interval to a named unit (`hour`, `day`, `week`, `month`, `quarter`, `year`, etc.). | Sensitive to session/explicit timezone. Create a functional index (e.g., `ON sales (date_trunc('month', sale_date))`) for frequent bucketing queries. Interval calendar truncation works only if the interval explicitly stores those components. | [date_trunc](https://neon.com/docs/functions/date_trunc) |
| `extract()` | `extract(field FROM source) -> numeric` | Extracts a single numeric component (`year`, `month`, `day`, `hour`, `quarter`, `epoch`, `isodow`, etc.). | For non-normalized intervals, returns the **remainder** after converting to the next higher unit (e.g., `EXTRACT(MONTH FROM INTERVAL '32 months')` returns `8`, not `32`). Use expression indexes for hot filters. | [extract](https://neon.com/docs/functions/extract) |
| `now()` | `now() -> timestamptz` | Current date/time fixed at **transaction start** (alias for `current_timestamp` / `transaction_timestamp()`). | Re-evaluates on every row insert when used in `DEFAULT now()`, unlike the bare `'now'` literal (which evaluates once at table creation). | [now](https://neon.com/docs/functions/now) |

### JSON & JSONB Functions

#### SQL/JSON Standard Functions (PostgreSQL 17+)

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `json()` | `json(expr [FORMAT JSON [ENCODING UTF8]] [{WITH \| WITHOUT} UNIQUE [KEYS]]) -> json` | Converts `text` or UTF-8 `bytea` into `json` with optional duplicate-key rejection. | Prefer over raw cast when you need parse-time validation or `WITH UNIQUE KEYS` enforcement. | [json](https://neon.com/docs/functions/json) |
| `JSON_EXISTS()` | `JSON_EXISTS(item, path [PASSING ...] [{TRUE \| FALSE \| UNKNOWN \| ERROR} ON ERROR]) -> boolean` | *(PG 17+)* Tests whether a SQL/JSON path matches any value in JSON/JSONB. | Great for `CHECK` constraints and filtering without extraction. Use `ERROR ON ERROR` for strict validation and **GIN indexes** on `jsonb`. | [json_exists](https://neon.com/docs/functions/json_exists) |
| `JSON_QUERY()` | `JSON_QUERY(item, path [PASSING ...] [RETURNING type] [{WITHOUT \| WITH [CONDITIONAL \| UNCONDITIONAL]} WRAPPER] [KEEP \| OMIT QUOTES] [ON EMPTY] [ON ERROR]) -> jsonb` | *(PG 17+)* Extracts JSON objects/arrays or multi-value matches using SQL/JSON path expressions. | Raises `SQLSTATE 22034` if multiple values match without a wrapper; prefer `WITH CONDITIONAL WRAPPER` or `RETURNING TEXT ... OMIT QUOTES` when appropriate. | [json_query](https://neon.com/docs/functions/json_query) |
| `JSON_VALUE()` | `JSON_VALUE(item, path [PASSING ...] [RETURNING type] [{ERROR \| NULL \| DEFAULT expr} ON EMPTY] [{ERROR \| NULL \| DEFAULT expr} ON ERROR])` | *(PG 17+)* Extracts a single typed scalar (text, number, date, boolean) from JSON/JSONB. | Always specify `RETURNING data_type` for type safety; use `DEFAULT ... ON EMPTY` / `ON ERROR` to avoid runtime exceptions on missing keys. | [json_value](https://neon.com/docs/functions/json_value) |
| `JSON_TABLE()` | `JSON_TABLE(doc, path COLUMNS (col_def [, ...])) AS alias` | *(PG 17+)* Projects nested JSON/JSONB documents into a queryable virtual relational table. | Supports per-column `ON EMPTY` / `ON ERROR`. Filter regular relational columns *before* `JSON_TABLE` and index `jsonb` columns with **GIN**. | [json_table](https://neon.com/docs/functions/json_table) |
| `json_scalar()` | `json_scalar(expression) -> json` | *(PG 17+)* Converts a single SQL scalar (int, float, bool, text, timestamp, NULL) to a properly formatted JSON scalar. | Safer than implicit casting when building JSON; timestamps format as ISO 8601 with timezone, SQL `NULL` returns SQL `NULL`. | [json_scalar](https://neon.com/docs/functions/json_scalar) |
| `json_serialize()` | `json_serialize(expr [FORMAT JSON [ENCODING UTF8]] [RETURNING type [FORMAT JSON [ENCODING UTF8]]]) -> text \| bytea` | *(PG 17+)* Serializes a JSON value to `text` (default) or `bytea`. | Inverse of `json()`; raises `SQLSTATE 22P02` on invalid JSON input. | [json_serialize](https://neon.com/docs/functions/json_serialize) |

#### Classic JSON & JSONB Construction, Extraction, Expansion & Record Mapping

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `array_to_json()` | `array_to_json(anyarray [, pretty_bool]) -> json` | Converts a Postgres array into a JSON array (preserves `NULL` as JSON `null`). | Set `pretty_bool = true` for line breaks; for custom key/value shaping use `json_build_object` / `json_build_array`. | [array_to_json](https://neon.com/docs/functions/array_to_json) |
| `json_agg()` | `json_agg(expression) -> json` | Aggregates rows into a single JSON array inside `GROUP BY`. | Memory grows linearly with row count—paginate large queries. Alternatives: `jsonb_agg()` (binary), `json_agg_strict()` (skips `NULL`). | [json_agg](https://neon.com/docs/functions/json_agg) |
| `json_build_object()` | `json_build_object(VARIADIC "any") -> json` | Builds a JSON object from alternating key-value arguments of any type. | Deep nesting increases build cost; prefer `jsonb_build_object()` for indexed/write-heavy workloads. | [json_build_object](https://neon.com/docs/functions/json_build_object) |
| `json_object()` | `json_object(keys text[], values text[]) -> json` (or single interleaved `text[]`) | Builds a `json` object from parallel or interleaved text arrays. | Parallel arrays must have equal length (or interleaved array must have an even count); all values are cast to text. | [json_object](https://neon.com/docs/functions/json_object) |
| `jsonb_object()` | `jsonb_object(keys text[], values text[]) -> jsonb` (or single interleaved `text[]`) | Binary `jsonb` counterpart to `json_object()`. | Same length/even-element requirement; non-text inputs require explicit cast to `TEXT`. | [jsonb_object](https://neon.com/docs/functions/jsonb_object) |
| `json_array_elements()` | `json_array_elements(json) -> SETOF json` | Unpacks a `json` array into one row per element (as `json`). | Prefer `jsonb_array_elements()` for `jsonb`, or `json_array_elements_text()` when plain text is needed. | [json_array_elements](https://neon.com/docs/functions/json_array_elements) |
| `jsonb_array_elements()` | `jsonb_array_elements(jsonb) -> SETOF jsonb` | Unpacks a `jsonb` array into one row per element (as `jsonb`). | Pair with `WITH ORDINALITY` to preserve element index; use `jsonb_array_elements_text()` for text output. | [jsonb_array_elements](https://neon.com/docs/functions/jsonb_array_elements) |
| `json_each()` | `json_each(json) -> SETOF record(key text, value json)` | Expands top-level key-value pairs of a `json` object into rows. | Row expansion has overhead on large objects; use `json_object_keys()` if you only need keys, or `json_each_text()` for text values. | [json_each](https://neon.com/docs/functions/json_each) |
| `jsonb_each()` | `jsonb_each(jsonb) -> SETOF record(key text, value jsonb)` | Expands top-level key-value pairs of a `jsonb` object into rows. | Same row-expansion overhead on large documents; use `jsonb_each_text()` when plain text values are needed. | [jsonb_each](https://neon.com/docs/functions/jsonb_each) |
| `json_extract_path()` | `json_extract_path(from_json json, VARIADIC path_elems text[]) -> json` | Extracts a nested sub-value from `json` as `json`. | Keeps parsing in Postgres rather than app code; prefer `jsonb_extract_path()` on `jsonb` columns. | [json_extract_path](https://neon.com/docs/functions/json_extract_path) |
| `json_extract_path_text()` | `json_extract_path_text(from_json json, VARIADIC path_elems text[]) -> text` | Extracts a nested value from `json` as plain `text`. | Avoids explicit cast for string comparisons/joins; prefer `jsonb_extract_path_text()` for `jsonb`. | [json_extract_path_text](https://neon.com/docs/functions/json_extract_path_text) |
| `jsonb_extract_path()` | `jsonb_extract_path(from_json jsonb, VARIADIC path_elems text[]) -> jsonb` | Extracts a nested sub-value from `jsonb` as `jsonb`. | Invalid paths return `NULL` (no error); pair with **GIN** or expression indexes for filtered queries. | [jsonb_extract_path](https://neon.com/docs/functions/jsonb_extract_path) |
| `jsonb_extract_path_text()` | `jsonb_extract_path_text(from_json jsonb, VARIADIC path_elems text[]) -> text` | Extracts a nested value from `jsonb` as plain `text` (accepts numeric string array indices). | Ideal for `WHERE`/`JOIN`/`LIKE` string predicates; index the `jsonb` column with GIN or an expression index. | [jsonb_extract_path_text](https://neon.com/docs/functions/jsonb_extract_path_text) |
| `json_populate_record()` | `json_populate_record(base anyelement, from_json json) -> anyelement` | Maps a `json` object onto a pre-defined table or composite type. | Missing JSON keys inherit defaults from `base` (instead of `NULL`). Use `json_populate_recordset()` for JSON arrays. | [json_populate_record](https://neon.com/docs/functions/json_populate_record) |
| `jsonb_populate_record()` | `jsonb_populate_record(base anyelement, from_json jsonb) -> anyelement` | Maps a `jsonb` object onto a pre-defined table or composite type. | Same base-record fallback semantics; use `jsonb_populate_recordset()` for JSONB arrays. | [jsonb_populate_record](https://neon.com/docs/functions/jsonb_populate_record) |
| `json_to_record()` | `json_to_record(json) AS (col type [, ...])` | Expands a `json` object into a typed row using an inline `AS (...)` definition. | No pre-defined composite type required; missing keys become `NULL`. | [json_to_record](https://neon.com/docs/functions/json_to_record) |
| `jsonb_to_record()` | `jsonb_to_record(jsonb) AS (col type [, ...])` | Expands a `jsonb` object into a typed row using an inline `AS (...)` definition. | Missing keys become `NULL`; use `jsonb_to_recordset()` for JSONB arrays. | [jsonb_to_record](https://neon.com/docs/functions/jsonb_to_record) |

### Window Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `dense_rank()` | `dense_rank() OVER ([PARTITION BY ...] ORDER BY ...)` | Assigns consecutive integer ranks within a partition without skipping numbers after ties (`1, 2, 2, 3`). | Use for contiguous top-N / leaderboard rankings (wrap in a CTE to filter by rank). | [dense_rank](https://neon.com/docs/functions/dense_rank) |
| `rank()` | `rank() OVER ([PARTITION BY ...] ORDER BY ...)` | Assigns integer ranks with gaps after ties (`1, 2, 2, 4`). | Compare with `dense_rank()` (no gaps) and `row_number()` (unique sequential integers ignoring ties). | [rank](https://neon.com/docs/functions/window-rank) |
| `lag()` | `lag(value [, offset [, default]]) OVER ([PARTITION BY ...] ORDER BY ...)` | Reads a value from a previous row in the ordered partition without a self-join. | Always specify `ORDER BY` (and `PARTITION BY` as needed) for deterministic results; supply `default` to avoid `NULL` on the first row. | [lag](https://neon.com/docs/functions/window-lag) |
| `lead()` | `lead(value [, offset [, default]]) OVER ([PARTITION BY ...] ORDER BY ...)` | Reads a value from a subsequent row in the ordered partition without a self-join. | Forward counterpart to `lag()`; index `PARTITION BY` / `ORDER BY` columns to speed up large window sorts. | [lead](https://neon.com/docs/functions/window-lead) |

### String Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `concat()` | `concat(str "any" [, ...]) -> text` / `concat(VARIADIC arr)` | Joins values into a single string, auto-casting non-strings. | Treats `NULL` arguments as **empty strings** (unlike `||`, which yields `NULL` if any operand is `NULL`). | [concat](https://neon.com/docs/functions/concat) |
| `substring()` | `substring(str FROM int [FOR int])` or `substring(str FROM pattern)` | Extracts a substring by 1-based position/length or POSIX regex. | Avoid unindexed `substring()` in `WHERE` on large tables—create a functional index. Alternatives: `left()`, `right()`, `split_part()`. | [substring](https://neon.com/docs/functions/substring) |
| `lower()` | `lower(string text) -> text` | Converts text to lowercase according to the database locale. | Using `lower(col)` in `WHERE`/`JOIN` bypasses a plain B-tree index—create a functional index `ON table (LOWER(col))`. | [lower](https://neon.com/docs/functions/lower) |
| `regexp_match()` | `regexp_match(str, pattern [, flags]) -> text[]` | Returns capture groups from the **first** POSIX regex match as `text[]` (or `NULL` if no match). | Expensive on large text columns—prefer `LIKE` for simple patterns. Use `regexp_matches()` when all matches are needed. | [regexp_match](https://neon.com/docs/functions/regexp_match) |
| `regexp_replace()` | `regexp_replace(src, pattern, repl [, start, N] [, flags]) -> text` | Substitutes regex matches with backreferences and flags (`g`, `i`). | Extended `start`/`N` occurrence form supported (modern Postgres). Use simpler `replace()` when regex is unnecessary. | [regexp_replace](https://neon.com/docs/functions/regexp_replace) |
| `trim()` | `trim([LEADING \| TRAILING \| BOTH] [chars] FROM str) -> text` | Strips leading, trailing, or both-end characters (defaults to spaces). | Related: `ltrim()`, `rtrim()`, `btrim()`. Add a functional index if frequently filtering or joining on `trim(col)`. | [trim](https://neon.com/docs/functions/trim) |

### Math Functions

| Function | Signature | Purpose | Key Gotchas & Best Practices | Source |
| --- | --- | --- | --- | --- |
| `abs()` | `abs(number) -> number` | Returns the non-negative magnitude of any numeric input. | `@` is a Postgres prefix alias for `abs()`. Add a functional index on `abs(col)` if filtering large tables by magnitude. | [abs](https://neon.com/docs/functions/math-abs) |
| `random()` | `random() -> double precision`; *(PG 17+)* `random(min, max) -> int \| bigint \| numeric` | Generates uniform random float in `[0.0, 1.0)`, or *(PG 17+)* inclusive range `[min, max]`. | Call `setseed(val)` (`0..1`) for reproducible per-session sequences. Avoid running per-row on huge tables when pre-generated or app-side randomness suffices. | [random](https://neon.com/docs/functions/math-random) |
| `round()` | `round(number [, decimal_places]) -> number` | Rounds numeric values to nearest integer or `decimal_places`. | Uses **half-round-up** (half-away-from-zero) tie-breaking—not banker's rounding. Alternatives: `ceil()`, `floor()`, `trunc()`. | [round](https://neon.com/docs/functions/math-round) |

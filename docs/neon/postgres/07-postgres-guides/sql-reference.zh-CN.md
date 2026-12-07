---
title: "Postgres SQL 速查参考（数据类型与内置函数）"
category: "Postgres Guides"
lang: zh-CN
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

# Postgres SQL 速查参考（数据类型与内置函数）

> 语言：[English](./sql-reference.md) | **简体中文**

本页汇总了 Neon 官方 60 篇 PostgreSQL 数据类型与内置函数指南的速查索引，涵盖语法签名、常见陷阱、索引与性能建议，以及版本要求（含 PostgreSQL 17 新增的 SQL/JSON 标准函数）。

---

## 1. 数据类型（Data Types）

> 来源总览：[Postgres data types](https://neon.com/docs/data-types/introduction)（更新于 2026-06-05）

| 数据类型 | 存储与变体 | 简介与典型场景 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| **Array** | `type[]`、`type[][]`（支持多维） | 单列存储有序、强类型集合（如标签、电话号码、序列），避免额外关联表。 | **下标从 1 开始**；支持切片、`ANY`、`unnest()`、`||` 拼接及 **GIN 索引**（`@>`、`&&`）。大规模复杂查询下性能与易用性不如规范化拆表。 | [Array](https://neon.com/docs/data-types/array) |
| **Boolean** | `BOOLEAN`（1 字节） | 三值逻辑（`TRUE`、`FALSE`、`NULL`）；兼容 `t/f`、`yes/no`、`on/off`、`1/0` 文本输入。 | `NULL` 表示*未知*，在条件判断中**不会**等价于 `FALSE`。聚合使用 `bool_and()` / `bool_or()`。 | [Boolean](https://neon.com/docs/data-types/boolean) |
| **Date & Time** | `DATE`、`TIME`、`TIMESTAMP`、`TIMESTAMPTZ`、`INTERVAL`（1 微秒精度） | 日期、时刻、带/不带时区时间戳与时间间隔；`TIMESTAMPTZ` 内部统一转换为 UTC 存储。 | 跨时区应用优先使用 `TIMESTAMPTZ`；为范围查询与排序列建索引；注意夏令时（DST）边界；支持 `OVERLAPS`、`EXTRACT`、`AGE`。 | [Date and time](https://neon.com/docs/data-types/date-and-time) |
| **Character** | `CHAR(n)`、`VARCHAR(n)`、`TEXT` | 定长（`CHAR`）、限长（`VARCHAR`）与不限长（`TEXT`）字符串。 | Postgres 中三者无显著性能差异；`CHAR(n)` 会用空格填充不足长度。仅在需要长度校验时使用 `VARCHAR(n)`，其余场景优先 `TEXT`。 | [Character](https://neon.com/docs/data-types/character) |
| **JSON / JSONB** | `JSON`（原样文本）、`JSONB`（解析后的二进制） | 半结构化文档存储，免去频繁变更 Schema；支持 `->`、`->>`、`@>`、`jsonb_set`。 | **绝大多数场景首选 `JSONB`**：支持 **GIN 索引**与高效包含查询；仅当必须严格保留输入空格与键顺序时才用 `JSON`。 | [JSON](https://neon.com/docs/data-types/json) |
| **Decimal / Numeric** | `DECIMAL(p, s)` / `NUMERIC(p, s)`（精确值） | 用户指定精度与标度的精确数值，适合金融、货币与科学计算。 | 绝不产生浮点近似误差，但计算速度慢于浮点类型。应按业务合理设定精度与标度，避免额外存储与 CPU 开销。 | [Decimal](https://neon.com/docs/data-types/decimal) |
| **Floating-Point** | `REAL`（4 字节，约 6 位有效数字）、`DOUBLE PRECISION`（8 字节，约 15 位） | 近似二进制浮点数，适合传感器、统计与科学计算；支持 `infinity`、`-infinity`、`NaN`。 | 存在舍入误差累积——**切勿用于货币金额**（请改用 `NUMERIC`/`DECIMAL`）。 | [Floating point](https://neon.com/docs/data-types/floating-point) |
| **Integer** | `SMALLINT`（2 B）、`INTEGER`（4 B）、`BIGINT`（8 B）；`SERIAL`/`BIGSERIAL` | 有符号整数（Postgres 不支持无符号整数）。 | 整数除法会截断小数部分；`INTEGER` 上限约 21 亿（更大 ID/计数用 `BIGINT`）。合理选用 `SMALLINT` 可降低内存与缓存占用。 | [Integer](https://neon.com/docs/data-types/integer) |
| **`tsvector`** | 带位置与 A–D 权重的有序词素列表 | 全文检索文档表示，配合 `@@`、`to_tsquery()` 与 `ts_rank()` 查询与相关性排序。 | 使用 `to_tsvector('english', text)` 进行词干提取与停用词过滤，并建立 **GIN 索引**。高频写入场景建议通过触发器或异步任务更新以降低 CPU 开销。 | [Tsvector](https://neon.com/docs/data-types/tsvector) |
| **UUID** | `UUID`（128 位，`8-4-4-4-12` 十六进制） | 全局唯一、不可枚举的分布式主键。 | 原生使用 `gen_random_uuid()`（无需扩展）或 `uuid-ossp` 的 `uuid_generate_v4()`。大表上随机 UUID 可能导致 B-tree 索引碎片化。 | [UUID](https://neon.com/docs/data-types/uuid) |

---

## 2. 内置函数总览（Built-in Functions）

> 来源总览：[Postgres functions](https://neon.com/docs/functions/introduction)（更新于 2026-10-02）

### 聚合函数（Aggregate Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `array_agg()` | `array_agg(expression [ORDER BY ...]) -> anyarray` | 将多行值聚合为单个 Postgres 数组；支持 `DISTINCT` 与 `FILTER`。 | 需在内存中暂存全部聚合元素，大结果集应分页。替代函数：`string_agg()`、`json_agg()`。 | [array_agg](https://neon.com/docs/functions/array_agg) |
| `avg()` | `avg(expression) -> numeric \| double precision` | 计算算术平均值；同时支持作为窗口函数使用。 | 自动跳过 `NULL`（全为 `NULL` 时返回 `NULL`）。整数/numeric 输入返回 `numeric`，浮点输入返回 `double precision`。 | [avg](https://neon.com/docs/functions/avg) |
| `COUNT()` | `COUNT(*) \| COUNT(col) \| COUNT(DISTINCT col) -> bigint` | 统计总行数、非空值数量或去重非空值数量。 | `COUNT(*)` 免去判空与去重检查，通常快于 `COUNT(col)` 和 `COUNT(DISTINCT col)`。超大表近似计数可查 `pg_class.reltuples` 或使用 `postgresql-hll`。 | [count](https://neon.com/docs/functions/count) |
| `max()` | `max(expression) -> same as expression` | 返回最大值（支持数值、日期、时间戳）；可用作窗口函数。 | 忽略 `NULL`（全为 `NULL` 时返回 `NULL`）。目标列上有 B-tree 索引时可直接通过索引扫描高效获取。 | [max](https://neon.com/docs/functions/max) |
| `sum()` | `sum([DISTINCT] expression) -> numeric type` | 汇总数值列；也可配合 `OVER` 计算累计和。 | 自动提升返回类型防溢出（`smallint`/`int` → `bigint`；`bigint`/`numeric` → `numeric`）。无匹配行时返回 **`NULL` 而非 `0`**，必要时用 `COALESCE(..., 0)` 兜底。 | [sum](https://neon.com/docs/functions/sum) |

### 数组函数（Array Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `array_length()` | `array_length(anyarray, dimension int) -> int` | 返回指定维度（1-based）上的数组元素个数。 | 数组为 `NULL` 或指定维度不存在时返回 `NULL`。高频按长度过滤大表可建函数索引。对比 `cardinality()`（统计全部维度总元素数）和 `array_dims()`。 | [array_length](https://neon.com/docs/functions/array_length) |

### 日期与时间函数（Date & Time Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `age()` | `age(ts1, ts2) -> interval` / `age(ts) -> interval` | 以“年-月-日”符号间隔形式计算两个时间戳之差（或 `ts` 距今日零点之差）。 | 结束时间早于开始时间时会返回**负间隔**。如需精确耗时而非日历符号差，直接使用 `-` 运算符。 | [age](https://neon.com/docs/functions/age) |
| `current_timestamp` | `current_timestamp [(precision 0..6)] -> timestamptz` | 返回**事务开始时刻**的当前日期时间（`now()` 的同义词）。 | 使用当前会话时区。与 `clock_timestamp()` 不同，在单个事务内保持恒定，适合保证多行审计时间戳一致。 | [current_timestamp](https://neon.com/docs/functions/current_timestamp) |
| `date_trunc()` | `date_trunc(field, source [, time_zone]) -> timestamp \| interval` | 将时间戳或间隔截断到指定粒度（`hour`、`day`、`week`、`month`、`quarter`、`year` 等）。 | 受会话或显式时区影响。高频分组查询建议建函数索引（如 `ON sales (date_trunc('month', sale_date))`）。对 `interval` 截断到月/年仅在该间隔显式包含对应分量时有效。 | [date_trunc](https://neon.com/docs/functions/date_trunc) |
| `extract()` | `extract(field FROM source) -> numeric` | 提取单个数值型时间分量（`year`、`month`、`day`、`hour`、`quarter`、`epoch`、`isodow` 等）。 | 对未归一化的 `interval` 返回换算到更高单位后的**余数**（例如 `EXTRACT(MONTH FROM INTERVAL '32 months')` 返回 `8` 而非 `32`）。热点过滤列可建表达式索引。 | [extract](https://neon.com/docs/functions/extract) |
| `now()` | `now() -> timestamptz` | 返回**事务开始时刻**的当前日期时间（`current_timestamp` / `transaction_timestamp()` 的别名）。 | 用作 `DEFAULT now()` 时每次插入都会重新求值；切勿误用裸字面量 `'now'`（仅在建表时求值一次）。 | [now](https://neon.com/docs/functions/now) |

### JSON 与 JSONB 函数（JSON & JSONB Functions）

#### SQL/JSON 标准函数（PostgreSQL 17+）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `json()` | `json(expr [FORMAT JSON [ENCODING UTF8]] [{WITH \| WITHOUT} UNIQUE [KEYS]]) -> json` | 将 `text` 或 UTF-8 `bytea` 转为 `json`，可选拒绝重复键。 | 相比直接强转，可在解析期校验格式并通过 `WITH UNIQUE KEYS` 禁止重复键。 | [json](https://neon.com/docs/functions/json) |
| `JSON_EXISTS()` | `JSON_EXISTS(item, path [PASSING ...] [{TRUE \| FALSE \| UNKNOWN \| ERROR} ON ERROR]) -> boolean` | *（PG 17+）*判断 SQL/JSON 路径表达式是否在 JSON/JSONB 中匹配任意值。 | 适合 `CHECK` 约束和无提取过滤。严格校验场景使用 `ERROR ON ERROR`，并在 `jsonb` 列上建 **GIN 索引**。 | [json_exists](https://neon.com/docs/functions/json_exists) |
| `JSON_QUERY()` | `JSON_QUERY(item, path [PASSING ...] [RETURNING type] [{WITHOUT \| WITH [CONDITIONAL \| UNCONDITIONAL]} WRAPPER] [KEEP \| OMIT QUOTES] [ON EMPTY] [ON ERROR]) -> jsonb` | *（PG 17+）*按 SQL/JSON 路径提取 JSON 对象、数组或多值匹配结果。 | 多值匹配且未指定 wrapper 时会报 `SQLSTATE 22034`；按需选用 `WITH CONDITIONAL WRAPPER` 或 `RETURNING TEXT ... OMIT QUOTES`。 | [json_query](https://neon.com/docs/functions/json_query) |
| `JSON_VALUE()` | `JSON_VALUE(item, path [PASSING ...] [RETURNING type] [{ERROR \| NULL \| DEFAULT expr} ON EMPTY] [{ERROR \| NULL \| DEFAULT expr} ON ERROR])` | *（PG 17+）*提取单个标量值并可转换为指定类型（文本、数值、日期、布尔）。 | 建议始终显式指定 `RETURNING data_type` 确保类型安全；用 `DEFAULT ... ON EMPTY` / `ON ERROR` 优雅处理缺键与转换异常。 | [json_value](https://neon.com/docs/functions/json_value) |
| `JSON_TABLE()` | `JSON_TABLE(doc, path COLUMNS (col_def [, ...])) AS alias` | *（PG 17+）*将嵌套 JSON/JSONB 文档展开为可查询的虚拟关系表。 | 支持列级 `ON EMPTY` / `ON ERROR`。先对常规关系列过滤再展开 JSON，并在 `jsonb` 列上建立 **GIN 索引**。 | [json_table](https://neon.com/docs/functions/json_table) |
| `json_scalar()` | `json_scalar(expression) -> json` | *（PG 17+）*将单个 SQL 标量（整数、浮点、布尔、文本、时间戳、NULL）安全转为对应 JSON 标量。 | 比隐式强转更安全；时间戳转为带时区的 ISO 8601 字符串，SQL `NULL` 保持返回 SQL `NULL`。 | [json_scalar](https://neon.com/docs/functions/json_scalar) |
| `json_serialize()` | `json_serialize(expr [FORMAT JSON [ENCODING UTF8]] [RETURNING type [FORMAT JSON [ENCODING UTF8]]]) -> text \| bytea` | *（PG 17+）*将 JSON 值序列化为 `text`（默认）或 `bytea`。 | 与 `json()` 互为逆操作；输入非法 JSON 时抛出 `SQLSTATE 22P02`。 | [json_serialize](https://neon.com/docs/functions/json_serialize) |

#### 经典 JSON 与 JSONB 构造、提取、展开与记录映射函数

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `array_to_json()` | `array_to_json(anyarray [, pretty_bool]) -> json` | 将 Postgres 数组转为 JSON 数组（`NULL` 转为 JSON `null`）。 | `pretty_bool = true` 可格式化换行；需精细控制结构时改用 `json_build_object` / `json_build_array`。 | [array_to_json](https://neon.com/docs/functions/array_to_json) |
| `json_agg()` | `json_agg(expression) -> json` | 在 `GROUP BY` 中将多行聚合为单个 JSON 数组。 | 内存占用随行数线性增长，大表需分页。替代：`jsonb_agg()`（二进制）、`json_agg_strict()`（跳过 `NULL`）。 | [json_agg](https://neon.com/docs/functions/json_agg) |
| `json_build_object()` | `json_build_object(VARIADIC "any") -> json` | 由交替传入的任意类型键值参数构造 JSON 对象。 | 深层嵌套会增加构造开销；写多或需索引的场景优先使用 `jsonb_build_object()`。 | [json_build_object](https://neon.com/docs/functions/json_build_object) |
| `json_object()` | `json_object(keys text[], values text[]) -> json`（或单个交替 `text[]`） | 从平行文本数组或单交替文本数组构造 `json` 对象。 | 平行数组长度必须一致（单数组必须为偶数长度）；所有值都会转为文本。 | [json_object](https://neon.com/docs/functions/json_object) |
| `jsonb_object()` | `jsonb_object(keys text[], values text[]) -> jsonb`（或单个交替 `text[]`） | `json_object()` 的二进制 `jsonb` 版本。 | 同样要求数组等长或偶数个元素；非文本列需显式转换为 `TEXT`。 | [jsonb_object](https://neon.com/docs/functions/jsonb_object) |
| `json_array_elements()` | `json_array_elements(json) -> SETOF json` | 将 `json` 数组展开为每元素一行（返回 `json` 类型）。 | `jsonb` 列优先用 `jsonb_array_elements()`；需纯文本输出用 `json_array_elements_text()`。 | [json_array_elements](https://neon.com/docs/functions/json_array_elements) |
| `jsonb_array_elements()` | `jsonb_array_elements(jsonb) -> SETOF jsonb` | 将 `jsonb` 数组展开为每元素一行（返回 `jsonb` 类型）。 | 配合 `WITH ORDINALITY` 保留元素序号；需纯文本输出用 `jsonb_array_elements_text()`。 | [jsonb_array_elements](https://neon.com/docs/functions/jsonb_array_elements) |
| `json_each()` | `json_each(json) -> SETOF record(key text, value json)` | 将 `json` 对象的顶层键值对展开为多行。 | 大对象逐行展开有性能开销；仅需键名时用 `json_object_keys()`，需文本值用 `json_each_text()`。 | [json_each](https://neon.com/docs/functions/json_each) |
| `jsonb_each()` | `jsonb_each(jsonb) -> SETOF record(key text, value jsonb)` | 将 `jsonb` 对象的顶层键值对展开为多行。 | 大文档展开同样存在开销；需纯文本值时用 `jsonb_each_text()`。 | [jsonb_each](https://neon.com/docs/functions/jsonb_each) |
| `json_extract_path()` | `json_extract_path(from_json json, VARIADIC path_elems text[]) -> json` | 按变长路径从 `json` 提取嵌套子对象（保持 `json` 类型）。 | 在库内提取可减少网络传输；`jsonb` 列优先用 `jsonb_extract_path()`。 | [json_extract_path](https://neon.com/docs/functions/json_extract_path) |
| `json_extract_path_text()` | `json_extract_path_text(from_json json, VARIADIC path_elems text[]) -> text` | 按变长路径从 `json` 提取嵌套值并返回纯 `text`。 | 省去字符串比较/连接时的显式类型转换；`jsonb` 列优先用 `jsonb_extract_path_text()`。 | [json_extract_path_text](https://neon.com/docs/functions/json_extract_path_text) |
| `jsonb_extract_path()` | `jsonb_extract_path(from_json jsonb, VARIADIC path_elems text[]) -> jsonb` | 按变长路径从 `jsonb` 提取嵌套子值（返回 `jsonb`）。 | 路径不存在时返回 `NULL` 而非报错；过滤查询可配合 **GIN** 或表达式索引优化。 | [jsonb_extract_path](https://neon.com/docs/functions/jsonb_extract_path) |
| `jsonb_extract_path_text()` | `jsonb_extract_path_text(from_json jsonb, VARIADIC path_elems text[]) -> text` | 按变长路径从 `jsonb` 提取值为纯 `text`（支持数字字符串下标遍历数组）。 | 适合直接用于 `WHERE`/`JOIN`/`LIKE` 字符串过滤；建议对 `jsonb` 列建 GIN 或表达式索引。 | [jsonb_extract_path_text](https://neon.com/docs/functions/jsonb_extract_path_text) |
| `json_populate_record()` | `json_populate_record(base anyelement, from_json json) -> anyelement` | 将 `json` 对象映射到预定义的表行类型或复合类型。 | JSON 缺失的键会回退使用 `base` 记录中的值（而非 `NULL`）。数组批量展开用 `json_populate_recordset()`。 | [json_populate_record](https://neon.com/docs/functions/json_populate_record) |
| `jsonb_populate_record()` | `jsonb_populate_record(base anyelement, from_json jsonb) -> anyelement` | 将 `jsonb` 对象映射到预定义的表行类型或复合类型。 | 同样具备 `base` 默认值回退特性；JSONB 数组展开用 `jsonb_populate_recordset()`。 | [jsonb_populate_record](https://neon.com/docs/functions/jsonb_populate_record) |
| `json_to_record()` | `json_to_record(json) AS (col type [, ...])` | 通过内联 `AS (...)` 列定义将 `json` 对象展开为强类型行。 | 无需预先 `CREATE TYPE`；缺失的键填为 `NULL`。 | [json_to_record](https://neon.com/docs/functions/json_to_record) |
| `jsonb_to_record()` | `jsonb_to_record(jsonb) AS (col type [, ...])` | 通过内联 `AS (...)` 列定义将 `jsonb` 对象展开为强类型行。 | 缺失键填为 `NULL`；JSONB 数组展开用 `jsonb_to_recordset()`。 | [jsonb_to_record](https://neon.com/docs/functions/jsonb_to_record) |

### 窗口函数（Window Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `dense_rank()` | `dense_rank() OVER ([PARTITION BY ...] ORDER BY ...)` | 在分区内分配连续整数排名，并列后**不跳号**（`1, 2, 2, 3`）。 | 适合连续排行榜或分组 Top-N（需套一层 CTE 后按排名过滤）。 | [dense_rank](https://neon.com/docs/functions/dense_rank) |
| `rank()` | `rank() OVER ([PARTITION BY ...] ORDER BY ...)` | 在分区内分配排名，并列后**跳号**（`1, 2, 2, 4`）。 | 对比 `dense_rank()`（不跳号）与 `row_number()`（忽略并列、每行唯一序号）。 | [rank](https://neon.com/docs/functions/window-rank) |
| `lag()` | `lag(value [, offset [, default]]) OVER ([PARTITION BY ...] ORDER BY ...)` | 无需自连接即可读取排序分区中前一行的值（如环比、间隔天数）。 | 务必指定 `ORDER BY`（及必要的 `PARTITION BY`）保证结果确定性；传入 `default` 避免首行返回 `NULL`。 | [lag](https://neon.com/docs/functions/window-lag) |
| `lead()` | `lead(value [, offset [, default]]) OVER ([PARTITION BY ...] ORDER BY ...)` | 无需自连接即可读取排序分区中后一行的值（如距下次事件时长）。 | `lag()` 的前瞻对称函数；为 `PARTITION BY` / `ORDER BY` 列建索引可加速大窗口排序。 | [lead](https://neon.com/docs/functions/window-lead) |

### 字符串函数（String Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `concat()` | `concat(str "any" [, ...]) -> text` / `concat(VARIADIC arr)` | 拼接多个字符串或任意类型值（自动转文本）。 | 将 `NULL` 参数视作**空字符串**（不同于 `||` 运算符遇 `NULL` 整体变 `NULL`）。 | [concat](https://neon.com/docs/functions/concat) |
| `substring()` | `substring(str FROM int [FOR int])` 或 `substring(str FROM pattern)` | 按 1-based 位置/长度或 POSIX 正则提取子串。 | 大表 `WHERE` 中使用需建函数索引避免全表扫描。替代：`left()`、`right()`、`split_part()`。 | [substring](https://neon.com/docs/functions/substring) |
| `lower()` | `lower(string text) -> text` | 按数据库 locale 将文本转为小写。 | 在 `WHERE`/`JOIN` 中调用 `lower(col)` 无法命中普通 B-tree 索引，需建函数索引 `ON table (LOWER(col))`。 | [lower](https://neon.com/docs/functions/lower) |
| `regexp_match()` | `regexp_match(str, pattern [, flags]) -> text[]` | 返回**首次** POSIX 正则匹配的捕获组 `text[]`（无匹配返回 `NULL`）。 | 大文本列上计算开销较高，简单模式优先用 `LIKE`。提取全部匹配请用 `regexp_matches()`。 | [regexp_match](https://neon.com/docs/functions/regexp_match) |
| `regexp_replace()` | `regexp_replace(src, pattern, repl [, start, N] [, flags]) -> text` | 使用正则与反向引用替换文本，支持 `g`（全局）、`i`（忽略大小写）等标志。 | 支持扩展的 `start`/`N` 参数指定起始位置与第 N 次出现；无需正则时优先用 `replace()`。 | [regexp_replace](https://neon.com/docs/functions/regexp_replace) |
| `trim()` | `trim([LEADING \| TRAILING \| BOTH] [chars] FROM str) -> text` | 去除首部、尾部或两端指定字符（默认为空格）。 | 相关函数：`ltrim()`、`rtrim()`、`btrim()`。高频按 `trim(col)` 过滤或连接时建议建函数索引。 | [trim](https://neon.com/docs/functions/trim) |

### 数学函数（Math Functions）

| 函数 | 语法签名 | 用途 | 关键陷阱与最佳实践 | 来源 |
| --- | --- | --- | --- | --- |
| `abs()` | `abs(number) -> number` | 返回任意数值的非负绝对值。 | `@` 是 Postgres 中 `abs()` 的前缀别名。大表按绝对值过滤时可建函数索引 `ON table (abs(col))`。 | [abs](https://neon.com/docs/functions/math-abs) |
| `random()` | `random() -> double precision`；*（PG 17+）*`random(min, max) -> int \| bigint \| numeric` | 生成 `[0.0, 1.0)` 均匀随机浮点数，或 *（PG 17+）* 闭区间 `[min, max]` 内随机数。 | 可通过 `setseed(val)`（`0..1`）在会话内复现随机序列；超大表高频随机场景建议在应用层或物化视图预生成。 | [random](https://neon.com/docs/functions/math-random) |
| `round()` | `round(number [, decimal_places]) -> number` | 将数值四舍五入至最近整数或指定小数位。 | 采用 **half-round-up**（远离零的半入法），**并非**银行家舍入（banker's rounding）。替代：`ceil()`、`floor()`、`trunc()`。 | [round](https://neon.com/docs/functions/math-round) |

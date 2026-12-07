---
title: "AI & Vector Search on Neon Postgres"
category: "Extensions & AI"
lang: "en"
canonical: "ai-and-vector-search.md"
fetched_at: "2026-12-06"
sources:
  - title: "AI App Starter Kit"
    url: "https://neon.com/docs/ai/ai-intro"
    last_updated: "2026-12-02"
  - title: "Embeddings"
    url: "https://neon.com/docs/ai/ai-concepts"
    last_updated: "2026-10-23"
  - title: "LangChain"
    url: "https://neon.com/docs/ai/langchain"
    last_updated: "2026-12-02"
  - title: "LlamaIndex"
    url: "https://neon.com/docs/ai/llamaindex"
    last_updated: "2026-12-02"
  - title: "Semantic Kernel"
    url: "https://neon.com/docs/ai/semantic-kernel"
    last_updated: "2026-12-02"
  - title: "Inngest"
    url: "https://neon.com/docs/ai/inngest"
    last_updated: "2026-07-31"
  - title: "Optimize vector search"
    url: "https://neon.com/docs/ai/ai-vector-search-optimization"
    last_updated: "2026-11-13"
  - title: "Scale with Neon"
    url: "https://neon.com/docs/ai/ai-scale-with-neon"
    last_updated: "2026-10-01"
  - title: "Google Colab"
    url: "https://neon.com/docs/ai/ai-google-colab"
    last_updated: "2026-10-09"
---

# AI & Vector Search on Neon Postgres

> Languages: **English** | [简体中文](./ai-and-vector-search.zh-CN.md)

This guide covers building, optimizing, and scaling AI and vector search applications on Lakebase Postgres on Neon—from embedding fundamentals and `pgvector` index tuning to vertical/horizontal scaling, framework integrations (LangChain, LlamaIndex, Semantic Kernel, Inngest), and prototyping in Google Colab.

---

## 1. AI App Starter Kit Overview

> Source: [AI App Starter Kit](https://neon.com/docs/ai/ai-intro) (updated 2026-12-02)

Neon's AI Starter Kit collects the building blocks for RAG chatbots, semantic search, hybrid search, reverse image search, and text-to-SQL applications directly on Lakebase Postgres:

- **Core stack:** `pgvector` for vector storage and similarity operators, **Neon AI Gateway** (OpenAI-compatible `/v1` endpoint authenticated with your Neon project credential) for embeddings and chat completions, and **Lakebase Search** (`lakebase_vector` + `lakebase_text`) for billion-scale ANN and BM25 hybrid search.
- **Official starter templates (`neondatabase/examples`):** Next.js starter apps for AI chatbots, RAG chatbots, semantic search, and Chat with PDF (available in both **LlamaIndex** and **LangChain** variants), plus Next.js **Hybrid Search (OpenAI)** and **Reverse Image Search (OpenAI + LlamaIndex)**.
- **Featured architectures & tools:** Multi-tenant vector DB per tenant (`ai-vector-db-per-tenant`), Ask Neon chatbot, Vercel Postgres pgvector starter, YCombinator Semantic Search app, Web-based AI SQL Playground, Mistral + LangChain Text-to-SQL notebook, Jupyter notebooks (`neon-vector-search-openai-notebooks`), Google Colab, and Azure Data Studio Notebooks.

---

## 2. Embeddings & Vector Similarity Search Concepts

> Source: [Embeddings](https://neon.com/docs/ai/ai-concepts) (updated 2026-10-23)

### 2.1 How Embeddings & Distance Metrics Work

Embeddings convert unstructured data (text, images, etc.) into dense arrays of floating-point numbers representing semantic features. Similarity search computes the distance between vectors—smaller distance means higher semantic similarity—powering information retrieval, NLP classification, recommendation systems, and anomaly detection.

`pgvector` supports the following distance metrics:
- **Euclidean (L2, `<->`):** Straight-line distance between two vectors.
- **Manhattan (L1, `<+>`):** Taxicab / city-block distance.
- **Cosine (`<=>`):** Cosine of the angle between vectors (widely used for text embeddings).
- **Inner product (`<#>`):** Negative inner product (for `ASC` index scans; multiply by `-1` for inner product).
- **Hamming (`<~>`) & Jaccard (`<%>`):** Distance metrics for binary (`bit`) vectors.

### 2.2 Generating Embeddings (Neon AI Gateway vs. OpenAI)

Size your Postgres `vector(N)` column to match your embedding model's output dimensionality:

| Provider | Example Models | Default Dimensions | Authentication |
| :--- | :--- | :--- | :--- |
| **Neon AI Gateway** | `qwen3-embedding-0-6b`, `bge-large-en`, `gte-large-en` | `1024` (`qwen3-embedding-0-6b` supports custom `dimensions`) | `$NEON_AI_GATEWAY_TOKEN` + `$NEON_AI_GATEWAY_BASE_URL/v1/embeddings` |
| **OpenAI** | `text-embedding-3-small`, `text-embedding-3-large` | `1536`, `3072` | `$OPENAI_API_KEY` (`https://api.openai.com/v1/embeddings`) |

```bash
curl "$NEON_AI_GATEWAY_BASE_URL/v1/embeddings" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $NEON_AI_GATEWAY_TOKEN" \
  -d '{
    "input": "Your text string goes here",
    "model": "qwen3-embedding-0-6b",
    "encoding_format": "float"
  }'
```

### 2.3 Storing Vectors & Scaling Beyond `pgvector` with Lakebase Search

Enable `pgvector` per database and create a table with a `VECTOR` column:

```sql
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TABLE items (id BIGSERIAL PRIMARY KEY, embedding VECTOR(1536));
INSERT INTO items (embedding) VALUES ('[-0.0069, -0.0053, ...]');
```

For billion-scale approximate nearest-neighbor (ANN) and hybrid search, Neon provides **[Lakebase Search](https://neon.com/docs/ai/lakebase-search)**:
- **`lakebase_vector`** adds the `lakebase_ann` index directly on existing `pgvector` columns with no schema or query changes, scaling to **over a billion vectors** on a single index.
- **`lakebase_text`** adds BM25 keyword search to pair with `lakebase_vector` for hybrid search.

---

## 3. Optimizing `pgvector` Search Performance

> Source: [Optimize vector search](https://neon.com/docs/ai/ai-vector-search-optimization) (updated 2026-11-13)

### 3.1 Profiling & When to Use Sequential Scans

Without an index, `pgvector` runs a `Seq Scan`, computing exact distances against every row (**100% recall**). Profile queries with `EXPLAIN ANALYZE`:

```sql
EXPLAIN ANALYZE
SELECT * FROM items
ORDER BY embedding <-> '[0.0117, ..., 0.0087]'
LIMIT 100;
```

In Neon benchmarks on the **GIST-960** dataset (4 CU / 16 GB RAM), sequential scans perform well at **10k rows (~36 ms)** but become costly starting at **50k rows**. Keep sequential scans when your dataset is small and won't scale, you require **100% exact recall**, or QPS is low. Otherwise, add an approximate nearest-neighbor (ANN) index (`hnsw` or `ivfflat`).

### 3.2 HNSW vs. IVFFlat Comparison

| Dimension | HNSW (`USING hnsw`) | IVFFlat (`USING ivfflat`) |
| :--- | :--- | :--- |
| **Algorithm** | Multi-layered proximity graph | K-means clustering into inverted lists |
| **Query speed / recall tradeoff** | **Better** query performance & recall | Lower speed-recall performance |
| **Build time & memory** | Slower builds, higher memory usage | Faster builds, lower memory usage |
| **Empty table creation** | **Yes** (no training step required) | **No** (create after loading data) |
| **Build parameters** | `m` (default `16`, range `2`–`100`, start `12`–`48`), `ef_construction` (default `64`, ≥ `2 * m`) | `lists` (≤ 1M rows: `rows / 1000`; > 1M rows: `sqrt(rows)`) |
| **Query-time parameter** | `hnsw.ef_search` (default `40`, must be ≥ `LIMIT k`) | `ivfflat.probes` (default `1`; ≤ 1M rows: `lists / 10`; > 1M rows: `sqrt(lists)`) |

### 3.3 Creating & Tuning HNSW Indexes

Match the operator class to your distance operator (`vector_l2_ops`, `vector_cosine_ops`, `vector_ip_ops`, `vector_l1_ops`, `bit_hamming_ops`, `bit_jaccard_ops`):

```sql
CREATE INDEX ON items USING hnsw (embedding vector_l2_ops)
WITH (m = 16, ef_construction = 64);
```

- Higher `m` and `ef_search` improve recall at the cost of memory/speed; lower values prioritize speed.
- Higher `ef_construction` improves graph quality at the cost of build time (start with `ef_construction = ef_search` and increase if recall < 0.9).
- Set `ef_search` per session or per transaction:

```sql
BEGIN;
SET LOCAL hnsw.ef_search = 100;
SELECT * FROM items ORDER BY embedding <-> '[...]' LIMIT 50;
COMMIT;
```

### 3.4 Creating & Tuning IVFFlat Indexes

Create IVFFlat indexes **after** loading representative data into the table:

```sql
CREATE INDEX items_embedding_idx ON items
USING ivfflat (embedding vector_l2_ops)
WITH (lists = 1000);
```

Configure `ivfflat.probes` on the same connection as the query (higher `probes` increases recall until it plateaus with diminishing returns):

```sql
SET ivfflat.probes = 100;
SET enable_seqscan = off; -- Forces index scan during testing
SELECT * FROM items ORDER BY embedding <-> '[...]' LIMIT 100;
```

---

## 4. Scaling AI Workloads on Neon

> Source: [Scale with Neon](https://neon.com/docs/ai/ai-scale-with-neon) (updated 2026-10-01)

### 4.1 Vertical Scaling & `maintenance_work_mem` Sizing

Neon supports compute sizes from **0.25 CU (1 GB RAM)** up to **56 CU (224 GB RAM)**. **Autoscaling** is supported up to **16 CU (64 GB RAM)**; computes from **18 CU to 56 CU** are fixed-size (no autoscaling).

Representative compute tiers and default `maintenance_work_mem`:

| Compute Units (CU) | RAM | Default `maintenance_work_mem` | Autoscaling Supported |
| :-: | :-: | :-: | :-: |
| 0.25 | 1 GB | 64 MB | Yes |
| 0.50 | 2 GB | 64 MB | Yes |
| 1 | 4 GB | 67 MB | Yes |
| 2 | 8 GB | 134 MB | Yes |
| 4 | 16 GB | 268 MB | Yes |
| 7 | 28 GB | 470 MB | Yes |
| 8 | 32 GB | 537 MB | Yes |
| 12 | 48 GB | 805 MB | Yes |
| 16 | 64 GB | 1074 MB | Yes |
| 24 | 96 GB | 1610 MB | Fixed-size only |
| 32 | 128 GB | 2146 MB | Fixed-size only |
| 48 | 192 GB | 3218 MB | Fixed-size only |
| 56 | 224 GB | 3754 MB | Fixed-size only |

**Speeding up `pgvector` index builds:** Temporarily raise session-level `maintenance_work_mem` to your vector working set size, **without exceeding 50–60% of the compute's available RAM** (for example, `SET maintenance_work_mem = '10 GB';` on a 7 CU / 28 GB RAM compute):

```sql
SET maintenance_work_mem = '10 GB';
```

### 4.2 Autoscaling, Storage, & Read Replicas

- **Autoscaling:** Automatically scales CPU/RAM up during peak traffic, initial bulk data loads, and memory-intensive index builds, and scales down to zero when idle.
- **Storage:** The Free plan includes **1 GB** of Postgres storage per project; paid plans use usage-based storage.
- **Horizontal Scaling with Read Replicas:** Because vector similarity search is read-only, offload vector queries to dedicated **Neon Read Replicas**. Read replicas share the same underlying storage as the primary compute—meaning **instant creation and zero extra storage cost**—and support the same compute sizes (0.25–56 CU) and autoscaling. Simply swap the application's connection string to the read replica endpoint for search traffic.

---

## 5. AI Framework Integrations

### 5.1 LangChain (TypeScript / JavaScript)

> Source: [LangChain](https://neon.com/docs/ai/langchain) (updated 2026-12-02)

LangChain integrates with Neon via `NeonPostgres` (`@langchain/community/vectorstores/neon`) and `OpenAIEmbeddings` / `ChatOpenAI` (`@langchain/openai`), targeting either **Neon AI Gateway** (`$NEON_AI_GATEWAY_BASE_URL/v1` with `$NEON_AI_GATEWAY_TOKEN`) or OpenAI directly.

```ts
import { NeonPostgres } from '@langchain/community/vectorstores/neon';
import { OpenAIEmbeddings } from '@langchain/openai';

const embeddings = new OpenAIEmbeddings({
  model: 'qwen3-embedding-0-6b', // 1024-dim; supports custom `dimensions`
  dimensions: 512,
  apiKey: process.env.NEON_AI_GATEWAY_TOKEN,
  configuration: {
    baseURL: `${process.env.NEON_AI_GATEWAY_BASE_URL}/v1`,
  },
});

export async function loadVectorStore() {
  return await NeonPostgres.initialize(embeddings, {
    connectionString: process.env.DATABASE_URL as string,
  });
}
```

- **SDK caveat:** On the `openai` JS SDK v6, embedding calls against Neon AI Gateway require `encoding_format: 'float'` (or upgrade to v7+). Pull env vars via `neon env pull` or the Console **Connect** panel.
- **Streaming RAG:** Combine `vectorStore.asRetriever({ k: topK, searchType: 'similarity' })` with `createStuffDocumentsChain` and `createRetrievalChain` (`@langchain/classic/chains/...`) using `ChatOpenAI` (`model: 'gpt-5-mini'`) and `retrievalChain.stream(...)`.
- **Starter apps:** Next.js AI chatbot, RAG chatbot, semantic search chatbot, and Chat with PDF (`github.com/neondatabase/examples/tree/main/ai/langchain`).

### 5.2 LlamaIndex (TypeScript / JavaScript)

> Source: [LlamaIndex](https://neon.com/docs/ai/llamaindex) (updated 2026-12-02)

LlamaIndex connects to Neon using `PGVectorStore` (`@llamaindex/postgres`) and `OpenAIEmbedding` / `OpenAI` (`@llamaindex/openai`) with `ContextChatEngine` for streaming RAG responses.

```ts
import OpenAI from 'openai';
import { OpenAIEmbedding } from '@llamaindex/openai';
import { PGVectorStore } from '@llamaindex/postgres';
import { Settings, VectorStoreIndex } from 'llamaindex';

const gatewayClient = new OpenAI({
  apiKey: process.env.NEON_AI_GATEWAY_TOKEN,
  baseURL: `${process.env.NEON_AI_GATEWAY_BASE_URL}/v1`,
});

Settings.embedModel = new OpenAIEmbedding({
  model: 'qwen3-embedding-0-6b',
  dimensions: 512,
  session: gatewayClient as any,
});

const vectorStore = new PGVectorStore({
  dimensions: 512, // Must stay in sync with embedding model output size
  clientConfig: { connectionString: process.env.DATABASE_URL as string },
});

const index = await VectorStoreIndex.fromVectorStore(vectorStore);
```

- **Streaming RAG:** Configure `Settings.llm = new OpenAI({ model: 'gpt-5-mini', temperature: 1, apiKey: process.env.NEON_AI_GATEWAY_TOKEN, baseURL: `${process.env.NEON_AI_GATEWAY_BASE_URL}/v1` })` and stream via `new ContextChatEngine({ retriever: index.asRetriever() }).chat({ message, chatHistory, stream: true })`.
- **Starter apps:** Next.js AI chatbot, RAG chatbot, semantic search, reverse image search, and Chat with PDF (`github.com/neondatabase/examples/tree/main/ai/llamaindex`).

### 5.3 Semantic Kernel (.NET / C#)

> Source: [Semantic Kernel](https://neon.com/docs/ai/semantic-kernel) (updated 2026-12-02)

Microsoft's Semantic Kernel integrates with Neon in .NET using `CommunityToolkit.VectorData.PgVector` (`1.0.2`), `Microsoft.SemanticKernel.Connectors.OpenAI` (`1.82.0`), and `Npgsql` (`10.0.3`):

1. Enable `CREATE EXTENSION IF NOT EXISTS vector;` in Neon and create an AI Gateway credential with the `ai_gateway:invoke` scope (`NEON_AI_GATEWAY_TOKEN`, `NEON_AI_GATEWAY_BASE_URL`).
2. Build an `NpgsqlDataSource` with `.UseVector()` and instantiate `new PostgresVectorStore(dataSource, ownsDataSource: false)`.
3. Generate embeddings using `OpenAITextEmbeddingGenerationService(modelId: "qwen3-embedding-0-6b", openAIClient: ...)` pointed at `${NEON_AI_GATEWAY_BASE_URL}/v1`.
4. Run chat completions via `Kernel.CreateBuilder().AddOpenAIChatCompletion(modelId: "gpt-5-mini", endpoint: gatewayEndpoint, apiKey: gatewayToken).Build()`.
- **Example repo:** `github.com/neondatabase-labs/neon-semantic-kernel-examples`.

### 5.4 Inngest (Durable Event-Driven AI Workflows)

> Source: [Inngest](https://neon.com/docs/ai/inngest) (updated 2026-07-31)

Inngest orchestrates reliable RAG and agentic workflows on Neon with automatic retries, per-step result caching, concurrency/throttling controls, and database-change triggers:

- **`step.run()`:** Splits pipelines into cacheable, retryable steps (e.g., if a vector store lookup fails due to a transient network error, Inngest retries only that step without re-invoking the prior LLM call). Supports single-line `concurrency` and throttling limits to respect LLM rate limits.
- **`step.ai.infer()`:** Offloads slow LLM inference requests so serverless compute pauses while waiting for model responses—pairing cleanly with Neon's **Scale-to-zero** to avoid idle compute charges.
- **Database change triggers:** Inngest's Neon integration triggers workflows directly on database changes (e.g., auto-generating embeddings whenever a new row is inserted).
- **Starter apps:** Next.js RAG starter, multi-tenant RAG (`multi-tenant-rag-example`), and auto-embeddings (`auto-embeddings-nextjs`).

---

## 6. Prototyping with Google Colab

> Source: [Google Colab](https://neon.com/docs/ai/ai-google-colab) (updated 2026-10-09)

Google Colab provides a zero-setup browser Jupyter environment (with optional free GPUs/TPUs) for prototyping `pgvector` workflows against Neon:

- **One-click notebook:** [neon_pgvector_quickstart.ipynb](https://colab.research.google.com/github/neondatabase/neon-google-colab-notebooks/blob/main/neon_pgvector_quickstart.ipynb)
- **Quick workflow:** Retrieve your branch connection string from the Neon Console **Connect** modal, connect via `psycopg2`, enable `vector`, insert embeddings, and query with `<->`:

```python
import psycopg2

conn = psycopg2.connect("postgresql://[user]:[password]@[neon_hostname]/[dbname]")
cur = conn.cursor()

cur.execute("CREATE EXTENSION IF NOT EXISTS vector;")
cur.execute("CREATE TABLE items (id BIGSERIAL PRIMARY KEY, embedding VECTOR(3));")
cur.execute("INSERT INTO items (embedding) VALUES ('[1,2,3]'), ('[4,5,6]'), ('[7,8,9]');")
conn.commit()

cur.execute("SELECT * FROM items ORDER BY embedding <-> '[3,1,2]' LIMIT 3;")
print(cur.fetchall())
```

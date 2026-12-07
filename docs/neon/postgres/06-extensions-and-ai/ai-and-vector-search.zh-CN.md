---
title: "Neon Postgres AI 与向量搜索指南"
category: "Extensions & AI"
lang: "zh-CN"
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

# Neon Postgres AI 与向量搜索指南

> Languages: [English](./ai-and-vector-search.md) | **简体中文**

本指南系统介绍如何在 Neon Lakebase Postgres 上构建、优化与扩展 AI 及向量搜索应用，涵盖 Embeddings 基础原理、`pgvector` 索引调优、垂直与水平扩展、主流 AI 框架集成（LangChain、LlamaIndex、Semantic Kernel、Inngest）以及 Google Colab 快速原型开发。

---

## 1. AI App Starter Kit 概览

> 来源：[AI App Starter Kit](https://neon.com/docs/ai/ai-intro)（更新于 2026-12-02）

Neon AI Starter Kit 汇聚了在 Lakebase Postgres 上构建 RAG 聊天机器人、语义搜索、混合搜索、以图搜图与 Text-to-SQL 应用的核心组件：

- **核心技术栈：** 使用 `pgvector` 进行向量存储与相似度查询；使用 **Neon AI Gateway**（兼容 OpenAI 的 `/v1` 接口，复用项目统一的 Neon 凭据）生成 Embeddings 与调用对话模型；使用 **Lakebase Search**（`lakebase_vector` + `lakebase_text`）支持十亿级 ANN 向量检索与 BM25 混合检索。
- **官方起手模板（`neondatabase/examples`）：** 提供 Next.js 版 AI 聊天机器人、RAG 聊天机器人、语义搜索与 Chat with PDF 模板（均含 **LlamaIndex** 与 **LangChain** 双版本），以及 Next.js **混合搜索（OpenAI）** 与 **以图搜图（OpenAI + LlamaIndex）**。
- **精选架构与工具：** 多租户单库向量架构（`ai-vector-db-per-tenant`）、Ask Neon 机器人、Vercel Postgres pgvector 模板、YCombinator 语义搜索、Web AI SQL Playground、Mistral + LangChain Text-to-SQL Notebook、Jupyter Notebooks（`neon-vector-search-openai-notebooks`）、Google Colab 及 Azure Data Studio Notebooks。

---

## 2. Embeddings 与向量相似度搜索基础

> 来源：[Embeddings](https://neon.com/docs/ai/ai-concepts)（更新于 2026-10-23）

### 2.1 Embeddings 与距离度量

Embeddings 将文本、图像等非结构化数据映射为表示语义特征的浮点数数组（向量）。向量搜索通过计算向量间距离衡量语义相似度——距离越小越相似，广泛用于信息检索、NLP 分类、推荐系统与异常检测。

`pgvector` 支持以下距离度量运算符：
- **欧氏距离（L2，`<->`）：** 两向量间的直线距离。
- **曼哈顿距离（L1，`<+>`）：** 街区/出租车距离。
- **余弦距离（`<=>`）：** 向量夹角余弦距离（常用于文本语义分析）。
- **内积（`<#>`）：** 返回负内积（适配 Postgres 升序索引扫描，取内积需乘 `-1`）。
- **汉明距离（`<~>`）与 Jaccard 距离（`<%>`）：** 适用于二值（`bit`）向量。

### 2.2 生成 Embeddings（Neon AI Gateway 与 OpenAI）

定义 Postgres `vector(N)` 列维度时须与所选嵌入模型输出维度一致：

| 服务提供方 | 示例模型 | 默认维度 | 认证与端点 |
| :--- | :--- | :--- | :--- |
| **Neon AI Gateway** | `qwen3-embedding-0-6b`、`bge-large-en`、`gte-large-en` | `1024`（`qwen3-embedding-0-6b` 支持自定义 `dimensions`） | `$NEON_AI_GATEWAY_TOKEN` + `$NEON_AI_GATEWAY_BASE_URL/v1/embeddings` |
| **OpenAI** | `text-embedding-3-small`、`text-embedding-3-large` | `1536`、`3072` | `$OPENAI_API_KEY`（`https://api.openai.com/v1/embeddings`） |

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

### 2.3 存储向量与通过 Lakebase Search 突破规模瓶颈

在目标数据库中启用 `pgvector` 并创建 `VECTOR` 列：

```sql
CREATE EXTENSION IF NOT EXISTS vector;
CREATE TABLE items (id BIGSERIAL PRIMARY KEY, embedding VECTOR(1536));
INSERT INTO items (embedding) VALUES ('[-0.0069, -0.0053, ...]');
```

面对超大规模近似近邻（ANN）与混合搜索场景，Neon 提供 **[Lakebase Search](https://neon.com/docs/ai/lakebase-search)**：
- **`lakebase_vector`** 在现有 `pgvector` 列上提供 `lakebase_ann` 索引，无需修改表结构或查询语句，单索引可扩展至**超过十亿条向量**。
- **`lakebase_text`** 提供 BM25 关键词全文检索，可与 `lakebase_vector` 组合实现混合搜索。

---

## 3. 优化 `pgvector` 向量搜索性能

> 来源：[Optimize vector search](https://neon.com/docs/ai/ai-vector-search-optimization)（更新于 2026-11-13）

### 3.1 性能剖析与顺序扫描的适用场景

未建索引时，`pgvector` 执行全表顺序扫描（`Seq Scan`），精确计算所有向量的距离（**100% 召回率 / recall**）。可使用 `EXPLAIN ANALYZE` 剖析查询：

```sql
EXPLAIN ANALYZE
SELECT * FROM items
ORDER BY embedding <-> '[0.0117, ..., 0.0087]'
LIMIT 100;
```

在 Neon 基于 **GIST-960** 数据集（4 CU / 16 GB RAM）的基准测试中，顺序扫描在 **1 万行时表现良好（~36 ms）**，但在 **5 万行起开销显著攀升**。仅当数据规模小且无扩张预期、必须保证 **100% 精确召回**、或 QPS 较低时保留顺序扫描；否则应建立近似近邻（ANN）索引（`hnsw` 或 `ivfflat`）。

### 3.2 HNSW 与 IVFFlat 索引对比

| 对比维度 | HNSW (`USING hnsw`) | IVFFlat (`USING ivfflat`) |
| :--- | :--- | :--- |
| **算法原理** | 多层近邻导航图 | K-means 聚类划分为倒排列表 |
| **速度-召回权衡** | **更优**的查询速度与召回率 | 速度-召回综合表现略低 |
| **构建耗时与内存** | 构建较慢、内存占用更高 | 构建更快、内存占用更低 |
| **空表建索引** | **支持**（无需训练步骤） | **不支持**（须先灌入数据再建索引） |
| **构建参数** | `m`（默认 `16`，范围 `2`–`100`，建议从 `12`–`48` 起步）、`ef_construction`（默认 `64`，≥ `2 * m`） | `lists`（≤ 100 万行：`rows / 1000`；> 100 万行：`sqrt(rows)`） |
| **查询期参数** | `hnsw.ef_search`（默认 `40`，应 ≥ `LIMIT k`） | `ivfflat.probes`（默认 `1`；≤ 100 万行：`lists / 10`；> 100 万行：`sqrt(lists)`） |

### 3.3 创建与调优 HNSW 索引

索引运算符类必须与查询距离运算符匹配（`vector_l2_ops`、`vector_cosine_ops`、`vector_ip_ops`、`vector_l1_ops`、`bit_hamming_ops`、`bit_jaccard_ops`）：

```sql
CREATE INDEX ON items USING hnsw (embedding vector_l2_ops)
WITH (m = 16, ef_construction = 64);
```

- 调高 `m` 和 `ef_search` 可提升召回率，但会增加内存占用或查询延迟；调低则优先保证查询速度。
- 调高 `ef_construction` 可提升图质量但延长构建时间（可从 `ef_construction = ef_search` 开始，若召回率低于 `0.9` 则逐步调高）。
- 在会话或单个事务中配置 `ef_search`：

```sql
BEGIN;
SET LOCAL hnsw.ef_search = 100;
SELECT * FROM items ORDER BY embedding <-> '[...]' LIMIT 50;
COMMIT;
```

### 3.4 创建与调优 IVFFlat 索引

请务必在表中**加载具有代表性的数据之后**再创建 IVFFlat 索引：

```sql
CREATE INDEX items_embedding_idx ON items
USING ivfflat (embedding vector_l2_ops)
WITH (lists = 1000);
```

在与查询相同的连接中设置 `ivfflat.probes`（增大 `probes` 可提升召回率，但在达到平台期后会出现边际收益递减与耗时上升）：

```sql
SET ivfflat.probes = 100;
SET enable_seqscan = off; -- 测试时强制走索引扫描
SELECT * FROM items ORDER BY embedding <-> '[...]' LIMIT 100;
```

---

## 4. 在 Neon 上扩展 AI 负载

> 来源：[Scale with Neon](https://neon.com/docs/ai/ai-scale-with-neon)（更新于 2026-10-01）

### 4.1 垂直扩展与 `maintenance_work_mem` 配置

Neon 支持从 **0.25 CU（1 GB RAM）** 到 **56 CU（224 GB RAM）** 的计算规格。**Autoscaling（自动扩缩容）最高支持 16 CU（64 GB RAM）**；**18 CU 至 56 CU** 为固定规格计算节点（不支持自动扩缩容）。

代表性计算规格与默认 `maintenance_work_mem`：

| Compute Units (CU) | 内存 (RAM) | 默认 `maintenance_work_mem` | 是否支持 Autoscaling |
| :-: | :-: | :-: | :-: |
| 0.25 | 1 GB | 64 MB | 支持 |
| 0.50 | 2 GB | 64 MB | 支持 |
| 1 | 4 GB | 67 MB | 支持 |
| 2 | 8 GB | 134 MB | 支持 |
| 4 | 16 GB | 268 MB | 支持 |
| 7 | 28 GB | 470 MB | 支持 |
| 8 | 32 GB | 537 MB | 支持 |
| 12 | 48 GB | 805 MB | 支持 |
| 16 | 64 GB | 1074 MB | 支持 |
| 24 | 96 GB | 1610 MB | 仅固定规格 |
| 32 | 128 GB | 2146 MB | 仅固定规格 |
| 48 | 192 GB | 3218 MB | 仅固定规格 |
| 56 | 224 GB | 3754 MB | 仅固定规格 |

**加速 `pgvector` 索引构建：** 可在当前会话中临时调高 `maintenance_work_mem` 至向量工作集大小，但**不应超过计算节点可用内存的 50%–60%**（例如在 7 CU / 28 GB RAM 节点上设为 `10 GB`）：

```sql
SET maintenance_work_mem = '10 GB';
```

### 4.2 自动扩缩容、存储与只读副本

- **Autoscaling：** 在流量高峰、初始大批量灌数以及内存密集型索引构建阶段自动向上扩容 CPU/内存，空闲时自动缩容至零（scale-to-zero）。
- **存储：** Free 套餐每项目包含 **1 GB** Postgres 存储；付费套餐按实际用量计费。
- **使用 Read Replicas 水平扩展：** 向量相似度搜索属于只读负载，可将其分流到独立的 **Neon Read Replicas**。只读副本与主计算节点共享同一份底层存储——因此**瞬间创建且无额外存储成本**，并支持同等计算规格（0.25–56 CU）与自动扩缩容。只需将检索流量的连接串切换为只读副本端点即可。

---

## 5. AI 框架集成

### 5.1 LangChain（TypeScript / JavaScript）

> 来源：[LangChain](https://neon.com/docs/ai/langchain)（更新于 2026-12-02）

LangChain 通过 `NeonPostgres`（`@langchain/community/vectorstores/neon`）与 `OpenAIEmbeddings` / `ChatOpenAI`（`@langchain/openai`）接入 Neon，可对接 **Neon AI Gateway**（`$NEON_AI_GATEWAY_BASE_URL/v1` + `$NEON_AI_GATEWAY_TOKEN`）或直连 OpenAI。

```ts
import { NeonPostgres } from '@langchain/community/vectorstores/neon';
import { OpenAIEmbeddings } from '@langchain/openai';

const embeddings = new OpenAIEmbeddings({
  model: 'qwen3-embedding-0-6b', // 1024 维；支持自定义 `dimensions`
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

- **SDK 注意事项：** 使用 `openai` JS SDK v6 调用 Neon AI Gateway Embeddings 时需显式传入 `encoding_format: 'float'`（或升级至 v7+）。可通过 `neon env pull` 或控制台 **Connect** 面板获取环境变量。
- **流式 RAG：** 将 `vectorStore.asRetriever({ k: topK, searchType: 'similarity' })` 与 `createStuffDocumentsChain`、`createRetrievalChain`（`@langchain/classic/chains/...`）结合，配合 `ChatOpenAI`（`model: 'gpt-5-mini'`）和 `retrievalChain.stream(...)` 输出流式响应。
- **起手应用：** Next.js AI 聊天机器人、RAG 聊天机器人、语义搜索与 Chat with PDF（`github.com/neondatabase/examples/tree/main/ai/langchain`）。

### 5.2 LlamaIndex（TypeScript / JavaScript）

> 来源：[LlamaIndex](https://neon.com/docs/ai/llamaindex)（更新于 2026-12-02）

LlamaIndex 通过 `PGVectorStore`（`@llamaindex/postgres`）与 `OpenAIEmbedding` / `OpenAI`（`@llamaindex/openai`）接入 Neon，并结合 `ContextChatEngine` 实现流式 RAG。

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
  dimensions: 512, // 必须与嵌入模型输出维度保持一致
  clientConfig: { connectionString: process.env.DATABASE_URL as string },
});

const index = await VectorStoreIndex.fromVectorStore(vectorStore);
```

- **流式 RAG：** 配置 `Settings.llm = new OpenAI({ model: 'gpt-5-mini', temperature: 1, apiKey: process.env.NEON_AI_GATEWAY_TOKEN, baseURL: `${process.env.NEON_AI_GATEWAY_BASE_URL}/v1` })`，通过 `new ContextChatEngine({ retriever: index.asRetriever() }).chat({ message, chatHistory, stream: true })` 返回流式对话。
- **起手应用：** Next.js AI 聊天机器人、RAG 聊天机器人、语义搜索、以图搜图与 Chat with PDF（`github.com/neondatabase/examples/tree/main/ai/llamaindex`）。

### 5.3 Semantic Kernel（.NET / C#）

> 来源：[Semantic Kernel](https://neon.com/docs/ai/semantic-kernel)（更新于 2026-12-02）

微软 Semantic Kernel 在 .NET 中通过 `CommunityToolkit.VectorData.PgVector`（`1.0.2`）、`Microsoft.SemanticKernel.Connectors.OpenAI`（`1.82.0`）与 `Npgsql`（`10.0.3`）集成 Neon：

1. 在 Neon 中启用 `CREATE EXTENSION IF NOT EXISTS vector;`，并创建具备 `ai_gateway:invoke` 权限的 AI Gateway 凭据（`NEON_AI_GATEWAY_TOKEN`、`NEON_AI_GATEWAY_BASE_URL`）。
2. 使用 `NpgsqlDataSourceBuilder` 调用 `.UseVector()` 构建数据源，实例化 `new PostgresVectorStore(dataSource, ownsDataSource: false)`。
3. 使用指向 `${NEON_AI_GATEWAY_BASE_URL}/v1` 的 `OpenAITextEmbeddingGenerationService(modelId: "qwen3-embedding-0-6b", openAIClient: ...)` 生成 Embeddings。
4. 通过 `Kernel.CreateBuilder().AddOpenAIChatCompletion(modelId: "gpt-5-mini", endpoint: gatewayEndpoint, apiKey: gatewayToken).Build()` 调用对话补全。
- **示例仓库：** `github.com/neondatabase-labs/neon-semantic-kernel-examples`。

### 5.4 Inngest（事件驱动的可靠 AI 工作流）

> 来源：[Inngest](https://neon.com/docs/ai/inngest)（更新于 2026-07-31）

Inngest 为 Neon 上的 RAG 与 Agent 工作流提供自动重试、单步结果缓存、并发/限流控制以及数据库变更触发器：

- **`step.run()`：** 将流水线拆分为可缓存、可重试的步骤（例如向量检索因瞬时网络故障失败时，仅重试该步骤并复用上一步缓存结果，避免重复调用 LLM）；一行配置 `concurrency` / throttling 即可匹配大模型速率限制。
- **`step.ai.infer()`：** 将耗时的 LLM 推理请求卸载（offload），在等待模型响应期间暂停 Serverless 计算资源，与 Neon **Scale-to-zero** 结合可有效避免空闲计算计费。
- **数据库变更触发：** Inngest 的 Neon 集成可监听数据库变更事件自动触发 AI 工作流（例如新插入一行数据时自动生成 Embedding）。
- **起手应用：** Next.js RAG 起手模板、多租户 RAG（`multi-tenant-rag-example`）与自动 Embedding（`auto-embeddings-nextjs`）。

---

## 6. 使用 Google Colab 快速原型验证

> 来源：[Google Colab](https://neon.com/docs/ai/ai-google-colab)（更新于 2026-10-09）

Google Colab 提供免本地配置的浏览器 Jupyter 环境（含免费 GPU/TPU），适合快速验证 Neon + `pgvector` 向量搜索原型：

- **一键打开官方 Notebook：** [neon_pgvector_quickstart.ipynb](https://colab.research.google.com/github/neondatabase/neon-google-colab-notebooks/blob/main/neon_pgvector_quickstart.ipynb)
- **核心流程：** 从 Neon Console 的 **Connect** 弹窗获取分支连接串，使用 `psycopg2` 连接，启用 `vector` 扩展，插入向量并使用 `<->` 执行最近邻查询：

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

# PG 19 WAL 格式评审与 C 组设计

> [English](pg19-wal-format.md) | **简体中文**

> 相关文档：[PG 19 数据面开发计划](pg19-dev-plan.zh-CN.md) · [PostgreSQL 内核分支与修改工作流](postgres-fork.zh-CN.md) · [架构蓝图](architecture.zh-CN.md)

本文档同时承担两件事：

- **N4 评审记录**（[pg19-dev-plan](pg19-dev-plan.zh-CN.md) §3.2）：列出 PostgreSQL 17 到 19 之间 WAL 记录、控制文件、磁盘数据目录布局的全部变化，`neon` 代码（decoder、pageserver、basebackup、`pgxn/` C 代码）都必须跟进。
- **台账 C 组**（WAL 格式）的设计，对象是 `../neon-postgres`：每个 Neon WAL 格式补丁如何落到 PG 19 上，以及 pageserver 如何处理新增的可见性映射（VM）块引用。

状态：§3 和 §4.3 已于 2026-12-07 由两位评审人基于 `ca50b3f` **签核**（§9）。§4.3 的签核针对设计；逐字节一致由实现和 Q2 验证。C 组在 `../neon-postgres` 一侧的改动（§5）已于 2026-12-07 前移，评审没有要求返工；`../neon` 一侧（§6）正在 `wal/v19` 上进行：`pg_control`、64 位 multixact 偏移、16 字节的 `xl_xact_stats_item`、`XLOG_LOGICAL_DECODING_STATUS_CHANGE`、`neon_rmgr` 的 VM redo（§5.1）以及 §4.3 的混合 VM 路由已于 2026-12-07 落地（`455eb7927`、`42da8f53a`、`65a308800`、`86103e8f7`、`fc1f2da75`；pg19-dev-plan §7）。

## 1. 范围与来源

核对日期 2026-12-07：

| 项目 | 值 |
| :--- | :--- |
| PG 17 基线 | `5e2f3df49d4`（"Stamp 17.5"），是 `../neon` `fa504217c` 中 Neon v17 pin `1e01fcea2a6` 的上游基础 |
| PG 19 目标 | `../neon-postgres` 中的 tag `REL_19_0`；Neon 补丁在 `REL_19_STABLE_neon` 上（A、B 组已移植） |
| Neon 代码 | `../neon` 分支 `trim/v17-only`（`7c57ffd25`，N1） |
| C 组 | `REL_19_STABLE_neon` 上 `PATCHES.md` 中标为 `C WAL format` 的 11 个提交 |

方法分三步：
- 对比 `src/include/access/*xlog*.h`、`xlogrecord.h`、`xlog_internal.h`、`rmgrlist.h`、`catalog/pg_control.h`、`storage/bufpage.h`、standby/lock 头文件和 `c.h` 中的类型定义，以及读取这些结构的 redo 例程。
- 把每处变化对应到 `../neon` 中解析它的 Rust 和 C 代码。
- 把 C 组每个提交试应用到 `REL_19_STABLE_neon`（`git cherry-pick --no-commit`）。

下文行号都以上述版本为准。

## 2. 决策摘要

1. **可见性映射采用混合路由**（§4.3）。v19 上，pageserver 按 PG 19 新登记的 VM 块引用来路由 VM 更新：
   - 不带待应用页镜像的 VM 块引用，存为开销很小的 `NeonWalRecord::ClearVisibilityMapFlags`，而不是整条 heap 记录。
   - 带页镜像的 VM 块引用：页镜像未压缩且非空时存为页镜像，否则存 WAL 记录交给 walredo。
   - 基于标志位合成 `ClearVmBits` 的做法保留给 v17；v19 上只用于没有 VM 块引用覆盖的已清除标志（§4.3 第 4 项，2026-12-07 修订）。
2. **Neon `t_cid` 记录**（`554334aa3e7`）按 PG 19 的 heap 记录重写：块引用布局相同（含 `HEAP_*_BLKREF_VM`），支持 `XLH_DELETE_NO_LOGICAL`，redo 采用 `heap_xlog_vm_clear` 模式。`RM_NEON_ID` 的 info 码和结构体布局与 v17 保持一致，所以 decoder 不需要新的记录解析器。
3. **设置 VM 位时打 heap 页 LSN**（`89dd2766e15`）：PG 19 的 `visibilitymap_set` 不再写 WAL，所以要按原意图在 `log_heap_prune_and_freeze` 及其 redo 中重新实现。
4. **v19 关闭数据校验和**（`initdb --no-data-checksums`），与 Neon 在 v17 上的做法相同。PG 18 起 `initdb` 默认开启校验和，而 Neon 的 `e2b9b66f581` 和 pageserver 都不支持（§5、§8）。
5. **PG 19 的 multixact offset 改为 64 位**。受影响的有 `create`/`truncate` 记录、offsets SLRU 页、members 段文件名和 `CheckPoint`。新的 `NeonWalRecord` 变体属于 pageserver 存储格式变更，要新增枚举变体，不能改动旧变体。pageserver 对同一 key 和 LSN 只保留一个值，所以 walingest 把一次 create 的两个 offset 项按目标页各写一条记录（§3.2）。
6. **丢弃 `beb7b53c59b`**（FPI 削减钩子）：`../neon` 中没有任何代码使用它。**`78d4f7bde7b`** 也丢弃：它是 `REL_19_0` 已包含的上游回移植。
7. **发现一个潜在缺陷**：`libs/postgres_ffi` 的 WAL 生成器在每个页上都设置 `XLP_BKP_REMOVABLE`（0x0004），而这个位在 PG 19 中表示 `XLP_FIRST_IS_OVERWRITE_CONTRECORD`。随 v19 绑定一起修复（§3.3）。

## 3. WAL 格式变化 17 → 19

"影响"一栏写 `../neon` 中需要改什么。"无"表示已核对过，不需要改动。

### 3.1 Heap 与可见性映射

PG 19 重做了可见性映射的 WAL 记录方式（`REL_19_0` 的 `heapam_xlog.h`、`heapam.c`、`pruneheap.c`、`heapam_xlog.c`）。

| 变化 | 细节 | 影响 |
| :--- | :--- | :--- |
| 移除 `XLOG_HEAP2_VISIBLE` | info `0x40` 和 `xl_heap_visible` 都已删除。`visibilitymap_set(heapBlk, vmBuf, flags, rlocator)` 不再写 WAL，由调用方自行记录 VM 变化 | Decoder：v19 不会再出现 `XLOG_HEAP2_VISIBLE`。`walrecord.rs` 中该结构只保留给 v17 |
| VM 置位并入 `XLOG_HEAP2_PRUNE_*` | `xl_heap_prune` 去掉 `reason` 字节，`flags` 改为 `uint16`（`SizeOfHeapPrune` = 2）。新增标志 `XLHP_VM_ALL_VISIBLE`（1<<8）和 `XLHP_VM_ALL_FROZEN`（1<<9）。VM buffer 作为块引用 1 登记，flags 为 0，因此可以带 FPI。redo 设置 VM 位和 VM 页 LSN | Decoder：v19 解析新的头部。通用块引用路径本来就会把这条记录路由到 VM 页做 walredo，与过去 `XLOG_HEAP2_VISIBLE` 的路由方式相同 |
| VM 置位后的 heap 页 LSN | 如果只改了 `PD_ALL_VISIBLE` 且 `!XLogHintBitIsNeeded()`，`log_heap_prune_and_freeze`（`pruneheap.c` ~2640–2795）用 `REGBUF_NO_IMAGE` 登记 heap 页，并且**不**打它的 LSN。redo（`heapam_xlog.c` ~212–224）行为一致 | C 组 `89dd2766e15`（§5） |
| VM 清位改为块引用 | INSERT、MULTI_INSERT、DELETE、LOCK、LOCK_UPDATED 把 VM 页登记为块引用 1（`HEAP_*_BLKREF_VM`）。设置了 `XLH_INSERT_ALL_FROZEN_SET`（COPY FREEZE）时，MULTI_INSERT 也借这个引用来*置* all-visible 和 all-frozen 位；PG 17 中这一步由单独的 `XLOG_HEAP2_VISIBLE` 完成。UPDATE 的编号是 `HEAP_UPDATE_BLKREF_HEAP_NEW` 0、`HEAP_OLD` 1、`VM_NEW` 2、`VM_OLD` 3。清位用的引用只有真的清掉了位才登记，flags 为 0。MULTI_INSERT 在 `all_frozen_set || vmbuffer_modified` 时登记 VM 引用（`heapam.c:2618`），所以 COPY FREEZE 即使没有清掉任何位也会带这个引用。如果新旧是两个不同的 heap 页，原先都标记了 `PD_ALL_VISIBLE`，VM 位在同一个 VM 页上，且至少一侧实际清了 VM 位，就只登记 `VM_NEW`，redo 在这一页上清两个位（`heapam.c:4241-4258`；`heapam_xlog.c` ~805–870）。如果只有旧 heap 页需要清位，即使新旧块映射到同一个 VM 页，也登记 `VM_OLD`。新元组留在旧页上时（所有 HOT_UPDATE 和同页 UPDATE），`clear_all_visible_new` 为 false，所以登记的是 `VM_OLD`（3）；新旧 heap 页是同一个 buffer，所以没有引用 1，`heap_xlog_update` 此时从引用 0 取旧 heap 块（`heapam.c:4124-4125`、`4242-4258`；`heapam_xlog.c` ~795–802）。redo **先**清 VM 位（先调 `heap_xlog_vm_clear`）再重放 heap 块，保证不会出现 VM 位为 1 而 `PD_ALL_VISIBLE` 已清的状态 | Decoder、walingest、`neon_rmgr`（§4、§6） |
| `heap_xlog_vm_clear()` | 公共 redo 辅助函数：`XLogReadBufferForRedo(VM)` → `visibilitymap_clear` + `PageSetLSN`；没有块引用时不做任何事 | Neon `t_cid` 的 redo 照搬它（§5） |
| `XLH_DELETE_NO_LOGICAL` | DELETE 新增标志（1<<5），逻辑解码会跳过这类删除 | `neon_rmgr_decode.c` 处理 `XLOG_NEON_HEAP_DELETE` 时要遵守它 |
| `xl_heap_inplace` | 新增 `dbId`、`tsId`、`relcacheInitFileInval`、`nmsgs`、`msgs[]`（`MinSizeOfHeapInplace`） | Decoder 不解析它，只按块引用路由。无 |
| `VISIBILITYMAP_XLOG_CATALOG_REL` | 已删除 | `walrecord.rs` 在 v19 上不再使用 |

### 3.2 事务、Multixact 与 Standby

| 变化 | 细节 | 影响 |
| :--- | :--- | :--- |
| `MultiXactOffset` 改为 `uint64` | `c.h:754`。`xl_multixact_create` 布局变为 `mid`@0、4 字节填充、`moff`@8（u64）、`nmembers`@16；`SizeOfMultiXactCreate` 从 12 变为 20 | 改 `XlMultiXactCreate::decode`（`walrecord.rs:29`）。新增使用 u64 `moff` 的 `NeonWalRecord` 变体，旧变体已序列化在 layer 文件里。`walingest.rs:1037-1073` 和 `apply_neon.rs:212-245` 的 offset 计算改为 u64。SLRU 页号是 64 位：`decoder.rs:570` 解析 `XLOG_MULTIXACT_ZERO_*_PAGE` 时用 `get_u64_le() as u32`，在按 `SLRU_PAGES_PER_SEGMENT` 拆分之前就截断了。v19 先在 u64 上算 `segno = pageno / 32` 和 `rpageno = pageno % 32`。key 中的 SLRU `segno`（`Key.field4`）仍是 u32，可容纳约 2.25 × 10^14 个 member；转换时用 `u32::try_from` 并显式报错，不用 `as u32` |
| 重新定义 `xl_multixact_truncate` | 原为 `{oldestMultiDB, startTruncOff, endTruncOff, startTruncMemb, endTruncMemb}`（20 B），现为 `{oldestMultiDB, oldestMulti, oldestOffset}`（16 B）。记录中不再有截断范围的起点 | 新增 v19 结构体。`ingest_multixact_truncate`（`walingest.rs:1117`）枚举现有 members 段，删除截断点之前的段；offsets 截断按 page-precedes 规则。两个截断点都和 PG 19 一样回退一项：members 在 `oldestOffset <= 1` 时不截断，否则截到 `MXOffsetToMemberPage(oldestOffset - 1)`；offsets 截到 `MultiXactIdToOffsetPage(PreviousMultiXactId(oldestMulti))`（`multixact.c` 的 `PerformMembersTruncation` / `PerformOffsetsTruncation`）。不回退的话，`oldestOffset` 恰在段首时会删掉仍需要的段 |
| Offsets SLRU 页 | `MULTIXACT_OFFSETS_PER_PAGE` = `BLCKSZ / 8`（1024 × u64，原为 2048 × u32）。`RecordNewMultiXact` 还会写*下一个* multixid 的 offset 项（`next_offset`，值为 0 时改成 1），这一项可能在下一页上；`ExtendMultiXactOffset(NextMultiXactId(result))` 会先把该页清零 | `pg_constants.rs:120` 按版本区分。两个项是 `(mid, moff)` 和 `(next_mid, next_offset)`，其中 `next_mid = NextMultiXactId(mid)`（`u32::MAX` 回绕到 1），`next_offset = moff + nmembers`（0 改成 1）。新的 `MultixactOffsetCreateV2 { entries: Vec<(u32, u64)> }` 携带显式的 `(multixid, offset)` 对，walingest 按目标页分组：两项在同一页时发**一条**含两项的记录，否则每页一条单项记录（`next_mid` 回绕到 1 时也一样）。同一页的两条记录 key 和 LSN 都相同，而 in-memory layer 的索引只保留最后一条（`inmemory_layer.rs:625` 的 `append_or_update_last`，只打一条警告），`mid` 的项会丢失。这种丢失不易发现：前一次 create 通常已经写过 `mid` 的项，但多个 backend 并发创建 multixid 时，PG 允许当前 create 先执行（`multixact.c` 的 `RecordNewMultiXact`） |
| Members SLRU | `long_segment_names = true`（`"%015" PRIX64`）；`MultiXactMemberPagePrecedes` 改为直接用 `<` 比较（不再回绕）；删除 `MaxMultiXactOffset`。组布局（4 个标志字节 + 4 个 xid）不变 | v19 上 `basebackup.rs:303` 用 15 位十六进制给 members 段命名。`nonrelfile_utils.rs:58-82` 改收 u64。删除 `MAX_MULTIXACT_OFFSET` |
| `CheckPoint.nextMultiOffset` 改为 u64 | `PG_CONTROL_VERSION` 从 1700 变为 1905 | `update_next_multixid`（`xlog_utils.rs:412`）改收 u64，比较时不考虑回绕。布局由 v19 bindgen 自动生成 |
| `xl_xact_stats_item` | `{kind, dboid, objoid}`（12 B）变为 `{kind, dboid, objid_lo, objid_hi}`（16 B）。任何删除统计信息的提交（如 `DROP TABLE`）都带这个结构 | `sizeof_xl_xact_stats_item`（`walrecord.rs:951`）按版本取值；`XlXactParsedRecord::decode` 增加 `pg_version` 参数。不改的话，其后所有字段（invals、twophase xid、origin）都会读错。`xl_xact_prepare` 中被删除的统计信息也用同样的项；Neon 目前不解析 prepare 记录的这一部分，将来的解析器也要用 16 字节 |
| `RepOriginId` 改名为 `ReplOriginId` | 仅类型改名；`xl_replorigin_*` 不变。`xl_commit_ts_set` 已删除（早已不用） | 改 `postgres_ffi/build.rs:129` 的 allowlist 和 `lib.rs` 的再导出 |
| 两阶段回调改收 `FullTransactionId` | 文件名格式（`%08X%08X`）和 `TWOPHASE_MAGIC` 不变 | 无 |
| 已核对、无变化 | `clog.h` 记录、`commit_ts` 项大小、`standbydefs.h`（`xl_running_xacts`、`xl_standby_locks`、`xl_invalidations`）、`lockdefs.h`、`relmapper.h`、`dbcommands_xlog.h`、`storage_xlog.h`、`message.h`、`rmgrlist.h`（没有新增或重新编号的 rmgr）、`SharedInvalidationMessage`（新增 `SHAREDINVALRELSYNC_ID`（-6），但 union 仍是 16 字节，`walrecord.rs` 跳过 invalidation 数组的步长仍然成立）、`XLOG_XACT_*` 与 `XACT_XINFO_*`、multixact info 码、`SLRU_PAGES_PER_SEGMENT`（仍为 32，但定义从 `access/slru.h` 移到了 `pg_config_manual.h`） | 无 |

### 3.3 XLOG 核心、控制文件与页布局

| 变化 | 细节 | 影响 |
| :--- | :--- | :--- |
| `XLOG_PAGE_MAGIC` | `0xD116` → `0xD122`（`xlog_internal.h:35`） | bindgen 自动生成。所有已提交的 v17 WAL fixture 都要补一份 v19 版本（`short_v17_redo`、`sk_wal_segment_from_pgbench`） |
| XLP 标志位重新编号 | 删除 `XLP_BKP_REMOVABLE`（0x0004）；`XLP_FIRST_IS_OVERWRITE_CONTRECORD` 从 0x0008 改为 **0x0004**；`XLP_ALL_FLAGS` 从 0x000F 改为 0x0007 | **v19 上的缺陷**：`xlog_utils.rs:40` 定义了 `XLP_BKP_REMOVABLE = 0x0004`，`wal_generator.rs:144` 在每个页上都设置它，PG 19 的 `xlogreader.c` 会把它读成 overwrite-contrecord。v19 改为 `xlp_info = 0`，并在校验页头时检查 `xlp_info & !XLP_ALL_FLAGS == 0`。受影响的使用方：safekeeper 测试工具、benches、`walproposer_sim` |
| `CheckPoint` 布局 | `wal_level` 之后新增 `bool logicalDecodingEnabled`；`nextMultiOffset` 改为 u64（§3.2）。大小从 88 变为 96 字节 | `SIZEOF_CHECKPOINT`、`CheckPoint::decode` 由 bindgen 生成。需要手改的有：`update_next_multixid`（§3.2），以及 `postgres_ffi/src/lib.rs:212-218` 中当作版本无关再导出的类型（`CheckPoint`、`ControlFileData`、`MultiXactOffset`、`RepOriginId`，都来自 v17） |
| 新增 `RM_XLOG` info 码 | `XLOG_ASSIGN_LSN` 0xC0（空操作，取代 gist 已退役的 0x70）；`XLOG_LOGICAL_DECODING_STATUS_CHANGE` 0xF0（载荷是一个 `bool`，见 `logicalctl.c:310`）。启动时读取 `checkPoint.logicalDecodingEnabled`（`xlog.c:5724`） | compute 从 pageserver 保存的 checkpoint 副本启动，所以 `ingest_raw_xlog_record`（`walingest.rs:1212`）遇到 0xF0 时要设置 `cp.logicalDecodingEnabled`。0xC0 不用处理。在 `describe_wal_record` 中补上名称，并新增 `pg_constants_v19.rs` |
| `xl_checkpoint_redo` | 正式定义为 `{int wal_level}` 结构体；字节与 PG 17 相同 | 无 |
| `ControlFileData` | `PG_CONTROL_VERSION` 从 1700 变为 1905。新增 `slru_pages_per_segment`（启动时检查必须为 32）、`data_checksum_version_init`、`default_char_signedness`。`CATALOG_VERSION_NO` 从 202406281 变为 202610061 | `generate_pg_control` 复制 initdb 生成的文件，不受影响。必须修改：`import_pgdata/importbucket_client.rs:254-283`（它用 v17 绑定解码，并且只认 catversion 202406281，要先读字节 12..16 判断版本），以及 `pageserver/ctl/src/main.rs:32` |
| `PageXLogRecPtr` | 改为单个 `uint64`；在小端机器上高低两半交换存放，所以字节与 `{xlogid, xrecoff}` 一致。`PageHeaderData`、`pd_flags`、`PG_PAGE_LAYOUT_VERSION` 4 不变 | 无（`page_get_lsn` / `page_set_lsn` 仍然正确） |
| `initdb` 默认开启校验和 | `initdb.c:167` `data_checksums = true`；`PG_DATA_CHECKSUM_VERSION` 被 `ChecksumStateType` 取代 | 决策见 §5.3：在 `libs/postgres_initdb` 中传 `--no-data-checksums` |
| `wal_compression` 默认方法 | `on` 现在优先选 zstd | 压缩的 `XLOG_FPI` 页镜像本来就会退回 walredo 处理（`serialized_batch.rs:317`）。VM 块引用上的压缩页镜像也必须走同样的退路（§4.3） |
| 已核对、无变化 | `xlogrecord.h`（记录头、`BKPBLOCK_*`、`BKPIMAGE_*`）、`DecodeXLogRecord` 的块解码、`XLogPageHeaderData` / `XLogLongPageHeaderData`、`xl_parameter_change`、`xl_end_of_recovery`、`xl_overwrite_contrecord`、`htup_details.h` 的 infomask 位 | 无 |

### 3.4 其他访问方法与数据目录布局

| 变化 | 细节 | 影响 |
| :--- | :--- | :--- |
| Sequence WAL 头文件 | `xl_seq_rec`、`XLOG_SEQ_LOG`、`SEQ_MAGIC` 移到新的 `commands/sequence_xlog.h`；内容不变 | `pgxn/` 中从 `commands/sequence.h` 取 `xl_seq_rec` 的 C 代码改为包含新头文件 |
| GiST | `XLOG_GIST_ASSIGN_LSN`（0x70）退役，改用 `XLOG_ASSIGN_LSN` | `../neon` 未引用。无 |
| BRIN、nbtree、SP-GiST、GIN、hash、generic | 只有版权、注释和块编号注释（`hash_xlog.h`）的变化；`hashovfl.c` 登记的块 id 不变 | 无 |
| `initdb` 的 `subdirs[]` | 与 PG 17 相同 | `PGDATA_SUBDIRS`（`pg_constants_v17.rs:20-44`）原样复制到 v19 |
| SLRU 段文件名 | `pg_multixact/members` 用 15 位十六进制名（§3.2）。其他 SLRU 用短名：`%04X` 只是最小宽度，`slru.c` 的 `SlruCorrectSegmentFilenameLength` 接受 4、5、6 位。每页 1024 个 offset 时，`pg_multixact/offsets` 的最大段号是 `1FFFF`（5 位；v17 是 `FFFF`） | 改 `basebackup.rs:303`（members 用 15 位；offsets 用的 `{segno:>04X}` 已经会写出 5 位），以及导入解析器 `import_datadir.rs:220` 和 `import_pgdata/flow.rs:365`。用 5 位的 offsets 段测试导入和 basebackup（§7） |
| `rmgrlist.h` | 没有新增或重新编号的 rmgr；`RM_NEON_ID` 134 仍可作自定义用途 | 无 |

## 4. Pageserver 中的可见性映射处理

### 4.1 现状（v17）

PG 17 的 heap 记录不引用 VM 页，只带 `XLH_*_ALL_VISIBLE_CLEARED` / `XLH_LOCK_ALL_FROZEN_CLEARED` 标志，redo 通过 `visibilitymap_pin` 清 VM 位。Neon 的对应做法：

- `decode_heapam_record` 和 `decode_neonmgr_record`（`libs/wal_decoder/src/decoder.rs` ~193–390）根据标志合成 `ClearVmBits{new_heap_blkno, old_heap_blkno, flags, vm_rel}`。由于记录里没有 VM 的 key，它们手工按分片过滤（~135–166）。
- `ingest_clear_vm_bits`（`pageserver/src/walingest.rs` ~402–500）在 VM key 上存 `NeonWalRecord::ClearVisibilityMapFlags`。
- `apply_neon.rs:71–117` 在 Rust 中应用：清位；页不是新页时设置页 LSN。不需要 walredo 进程。
- `XLOG_HEAP2_VISIBLE` 把 VM 页作为块引用，所以 `serialized_batch.rs` 的通用路径（`from_decoded_filtered`，~153）把这条记录存到 VM key 上，由 walredo 重放。
- `pgxn/neon_rmgr/neon_rmgr.c` 的 redo（~237–860）和 PG 17 一样，通过 `visibilitymap_pin`/`visibilitymap_clear` 清 VM 位。

### 4.2 方案

PG 19 中 compute 做的每次 VM 变化都有块引用（但见 §4.3 第 4 项的修订：已清除标志可能不带块引用）。如果 v17 的路径原样保留，清位会**执行两次**：一次来自合成的 `ClearVmBits`，一次来自通用块引用路径（把 heap 记录存到 VM key 上）。两者必须去掉一个。

| 方案 | 做法 | 优点 | 缺点 |
| :--- | :--- | :--- | :--- |
| **A：照搬上游** | v19 不再合成 `ClearVmBits`。通用块引用路径把整条 heap 记录存到 VM key 上；walredo 重放时，Neon 的 `redo_block_filter`（`pgxn/neon_walredo/walredoproc.c:955`）跳过 heap 块 | Neon 代码最少；语义与 PG 完全一致；分片路由自然正确 | VM key 上要存整条 heap 记录（含元组数据），每次清 VM 位都要走一次 walredo。VM 页是热点：一个 VM 页覆盖 32 Ki 个 heap 页 |
| **混合（采用）** | 按 VM 块引用路由，但在 `from_decoded_filtered` 中，把来自 `RM_HEAP_ID` / `RM_NEON_ID` 的、*不带*页镜像的 VM 块引用转成 `ClearVisibilityMapFlags`。*带*页镜像的 VM 块引用存为页镜像；无法提取页镜像时存 WAL 记录。v19 不再合成 `ClearVmBits`。设置 VM 位的 PRUNE 记录仍走通用路径（walredo） | 保留开销小的 Rust apply；分片路由由 key 决定；只在 PG 真正清位时才清；VM 的 FPI 生效 | decoder 中按版本分两条代码路径；对 UPDATE，`ClearVisibilityMapFlags` 要能判断哪些 heap 块对应哪个 VM 块引用 |
| **B：忽略块引用** | 保留 v17 的合成方式；通用路径跳过 heap 记录的 VM 块引用 | 改动最小 | 会丢掉 checkpoint 之后的 VM FPI，破坏防撕裂页保护和"checkpoint 后先有页镜像"的不变式。否决 |

### 4.3 决策：混合方案

适用范围：v19 上 rmgr 为 `RM_HEAP_ID`（INSERT、DELETE、UPDATE、HOT_UPDATE、LOCK）、`RM_HEAP2_ID`（MULTI_INSERT、LOCK_UPDATED）或 `RM_NEON_ID` 的记录。例外是带 `XLH_INSERT_ALL_FROZEN_SET` 的 MULTI_INSERT（COPY FREEZE），无论来自 `RM_HEAP2_ID`（`XLOG_HEAP2_MULTI_INSERT`）还是 `RM_NEON_ID`（`XLOG_NEON_HEAP_MULTI_INSERT`，Neon 的 `heap_multi_insert` 写的就是它）：它的 VM 块引用是用来*置位*的，和 PRUNE 一样走通用 walredo 路径。`flags` 是 `xl_heap_multi_insert` 和 `xl_neon_heap_multi_insert` 的第一个字节；Neon 的结构体只是在 `ntuples` 之后多了 `t_cid`。其余记录中每个 `forknum == VISIBILITYMAP_FORKNUM` 的块引用按下列规则处理。

decoder 需要知道每个块的 `block_id`，因为 PG 19 的 UPDATE 块引用编号不连续（同页 UPDATE 是引用 0 和 3；跨页 UPDATE 是 0、1，再加 2 或 3 或两者）。`DecodedBkpBlock`（`libs/postgres_ffi/src/walrecord.rs:147`）目前没有这个字段，`decoded.blocks` 只按出现顺序排列：新增 `pub block_id: u8`。

1. 该块带有要应用的页镜像（`apply_image && has_image`），未压缩且非空（`bimg_len != 0`）：用现有的页镜像逻辑提取页镜像，存 `Value::Image`；这套逻辑还会把记录结束 LSN 写进已初始化的页。PG 在 `visibilitymap_clear` 之后才取页镜像，所以镜像中的位已经清掉。目前 `block_is_image()`（`serialized_batch.rs:307-321`）只认 `RM_XLOG_ID` 的 `XLOG_FPI` / `XLOG_FPI_FOR_HINT`，v19 要把它扩展到这些 VM 块引用。
2. 该块带有要应用的页镜像，但已压缩（`bkpimage_is_compressed`；PG 19 中 `wal_compression=on` 用 zstd）或为空（`bimg_len == 0`）：和通用路径一样，把记录存为 `NeonWalRecord::Postgres { will_init: true, rec }` 交给 walredo。**不能**落到第 3 种情况，那样会丢掉页镜像，损坏 VM 页。
3. 没有要应用的页镜像（包括 `wal_consistency_checking` 只用于校验的页镜像）：存 `NeonWalRecord::ClearVisibilityMapFlags`：
   - UPDATE 的 `VM_NEW`（引用 2）：`new_heap_blkno` 取引用 0 的 heap 块。如果设置了 `XLH_UPDATE_OLD_ALL_VISIBLE_CLEARED`，且旧 heap 块的 VM 位也在这个 VM 页上，同时带上 `old_heap_blkno`。这对应 `heap_xlog_update` 中的 `visibilitymap_pin_ok` 检查。
   - UPDATE 的 `VM_OLD`（引用 3）：只带 `old_heap_blkno`。旧 heap 块有引用 1 时取引用 1，否则取引用 0（同页 UPDATE 和所有 HOT_UPDATE），与 `heap_xlog_update` 一致。
   - 其他记录：取引用 0 的 heap 块。
   - `flags`：一般是 `VISIBILITYMAP_VALID_BITS`；LOCK / LOCK_UPDATED 只清 `VISIBILITYMAP_ALL_FROZEN`。
4. 对于已有 VM 块引用覆盖的 v19 VM 位，`decode_heapam_record` / `decode_neonmgr_record` 不合成 `ClearVmBits`。
   - **2026-12-07 修订（N8，`../neon` `ea90ba87f`）。** PG 19 只在 `visibilitymap_clear()` 改动了 compute 内存中的 VM 页时才登记该页，所以记录可能带有 `*_ALL_VISIBLE_CLEARED` 或 `ALL_FROZEN_CLEARED` 标志，却没有 VM 块引用。在 Neon 中，compute 的 VM 页和 pageserver 的可能不一致。例如，`CREATE DATABASE` 用 `log_newpage_buffer(..., page_std = true)` 记录复制的 VM 页，页镜像中不含位图。于是 pageserver 永远不会清掉该位：`test_pg_regress` 在 `pg_namespace` 上报出 `page is not marked all-visible but visibility map bit is set`。
   - 因此在 v19 上，对每个带标志、且其 VM 页未被本记录任何 VM 块引用覆盖的 heap 块，decoder 合成 `ClearVmBits`。只有当旧 heap 块位于同一 VM 页时，`VM_NEW` 才覆盖它。`walingest` 把结果存为 `ClearVisibilityMapFlagsV2`。被覆盖的位不会清两次，而清 VM 位总是安全的。

PRUNE 记录（`XLHP_VM_*`）不在此列：它的 VM 块走通用 walredo 路径，与 v17 的 `XLOG_HEAP2_VISIBLE` 相同。

`ClearVisibilityMapFlags` 已经会设置页 LSN，但总是设；PG 的 `heap_xlog_vm_clear` 只在确实有位翻转时才设。决策（§8 第 4 项，评审人 2 同意）：v19 的 apply 先处理完两个 heap 块，只要任一掩码确实清掉了位就设 LSN；都没变化时保留原 LSN。这样 Q2 可以逐字节比较 VM 页，包括 LSN。

实现（`../neon` `fc1f2da75`，2026-12-07）：情况 3 写入新变体 `NeonWalRecord::ClearVisibilityMapFlagsV2 { new_heap_blkno, old_heap_blkno, flags }`，采用上述 LSN 规则。v17 仍用 `ClearVisibilityMapFlags`，LSN 照旧总是设置，因此 v17 timeline 已有的 layer 回放结果不变。分类时还会检查所依赖的块布局：VM 引用编号（1，UPDATE 为 2 / 3）、同一关系在引用 0 上有 heap 块、每个 heap 块都映射到这个 VM 页。任一项不满足的记录走 walredo（与情况 2 相同的路径），绝不按猜测去清位。PRUNE 不需要改 decoder：通用路径已经能重放它的 VM 引用，因为 redo 从块标签中取 heap 块号。

## 5. C 组在 PG 19 上的处置

试 cherry-pick 到 `REL_19_STABLE_neon` 的结果（2026-12-07）：

| 提交 | 主题 | 试应用 | PG 19 处置 |
| :--- | :--- | :--- | :--- |
| `c8ee40f60f9` | BRIN redo 从记录中取块号 | 干净 | 原样移植 |
| `554334aa3e7` | 带 `t_cid` 的自定义 heap 记录（`RM_NEON_ID`） | 冲突：`heapam.c`、`heapam_xlog.c` | **重写**（§5.1） |
| `df84fa8fc8b` | `SEQ_LOG_VALS` 从 32 改为 0 | 干净 | 原样移植 |
| `89dd2766e15` | 设置 VM 位时总是打 heap 页 LSN | 冲突：`visibilitymap.c` | 在 `pruneheap.c` / `heapam_xlog.c` 中**按原意图重新实现**（§5.2） |
| `e43d163e3a4` | 全零页 FPI 记为长度 `BLCKSZ` 的空洞 | 冲突：`xloginsert.c` | 移植，手工解决冲突。它依赖 `85c677f72e2`（D 组）中 `xlogreader.c` 对 `BKPIMAGE_HAS_HOLE` 检查的"空页"例外，所以这段改动挪到 C 组。v17 decoder 已经能读这种页镜像。写端的判断是 `REGBUF_STANDARD && PageIsNew(page)`，而 `PageIsNew` 只检查 `pd_upper == 0`：这样的页按全零记录和重放。读端要求 `bimg_len == 0` 是 C 组合并 `69b0783bcd3` 之后的事，在 `29233a459e8`（合并提交 `a0ad41b9417`） |
| `26f4663916f` | WAL 记录逻辑复制相关文件的状态 | 干净 | 移植；在回归测试中检查 PG 19 的 slot 同步和 `pg_logical/` 相关变化 |
| `a9b92820c5d` | 通过 FPI 记录 nbtree vacuum cycle id | 冲突：`nbtinsert.c`（局部变量 `recptr` 位置变了） | 移植，机械修改 |
| `e2b9b66f581` | `XLogHintBitIsNeeded()` 忽略校验和 | 冲突：`xlog.h` | 移植，见 §5.3 |
| `78d4f7bde7b` | 出 ERROR 时 btree 分裂更稳定 | 干净 | **丢弃**：它是上游 `85e0ff62b68` 的回移植，`REL_19_0` 已包含。cherry-pick 之所以干净，是因为只剩一个 `../neon` 里没人用的注入点 `bt-split` |
| `beb7b53c59b` | 可选的 FPI 削减钩子（Databricks LKB-5974） | 冲突：`xlog.c`、`xloginsert.c` | **丢弃**：`../neon` 中没有调用方（`grep suppress_fpi pgxn` 无结果）。有使用方时再加回 |
| `a027103a4bf` | 修复 `log_newpage_range` 越界 | 冲突：`xloginsert.c` | 移植。它删掉了 `BM_PERMANENT` 标记代码，这段代码是 B 组从 PG 18 大杂烩提交 `3750bd51f7a` 带进来的，P3 期间修过的差一错误也在其中。Neon 于 2026-01-24 删除了这段代码，我们跟进 |

### 5.1 Neon `t_cid` 记录

`554334aa3e7` 用 `RM_NEON_ID`（134）记录替换 heap 的 INSERT/DELETE/UPDATE/HOT_UPDATE/LOCK/MULTI_INSERT 记录。新记录额外携带 `t_cid`，pageserver 据此用正确的 command id 重建元组。在 PG 19 上：

- **保留** `neon_xlog.h` 中的 info 码（`0x00`–`0x50`，`INIT_PAGE` `0x80`）和结构体布局。`libs/postgres_ffi/src/walrecord.rs` 的 decoder 照 v17 的方式解析。
- **照搬对应 PG 19 heap 记录的块引用布局**：按 `heapam.c` 相同的条件把 VM 页登记为块引用 1（UPDATE 为引用 2/3），flags 为 0，使用 PG 的 `HEAP_*_BLKREF_*` 常量。
- **redo**：`pgxn/neon_rmgr/neon_rmgr.c` 照搬 PG 19 的结构和顺序：先调 `heap_xlog_vm_clear`，再处理 heap 块，保证不会出现 VM 位为 1 而 `PD_ALL_VISIBLE` 已清的状态。UPDATE 采用 `VM_NEW` / `VM_OLD` 逻辑，包括 `visibilitymap_pin_ok` 检查，以及旧 heap 块退回引用 0 的处理。redo 中不再调用 `visibilitymap_pin`。
- **redo 中的 `pd_prune_xid`**：PG 19 的 heap redo 会维护页的剪枝提示，而按 v17 写的 `neon_rmgr` 不会。INSERT 在 xid 为普通 xid 且元组未冻结时调 `PageSetPrunable`；UPDATE 除了旧页也给新页设置；MULTI_INSERT 把整页置为 all-frozen 时调 `PageClearPrunable`，否则只要插入的元组未冻结就调 `PageSetPrunable`（`heapam_xlog.c` ~489–496、~655–669、~1050）。每一处都要照搬，否则 heap 页头与 PG 19 不同。
- **COPY FREEZE 的 redo**：Neon 的 `heap_multi_insert` 写出带 `XLH_INSERT_ALL_FROZEN_SET` 的 `XLOG_NEON_HEAP_MULTI_INSERT`，§4.3 把它的 VM 块引用交给 walredo。所以 `redo_neon_heap_multi_insert` 必须照搬 PG 19 `heap_xlog_multi_insert` 中设置 VM 位的分支：`XLogReadBufferForRedoExtended(..., RBM_ZERO_ON_ERROR, ...)`、`PageIsNew` 时 `PageInit`、`visibilitymap_set`、`PageSetLSN`。否则 pageserver 会丢掉 COPY FREEZE 设置的 VM 位。
- **DELETE** 在 `flags` 中携带 `XLH_DELETE_NO_LOGICAL`；`neon_rmgr_decode.c` 像 `heap_decode` 一样跳过这类删除。
- 在 `neon_rmgr_decode.c` 中新增 `PG_MAJORVERSION_NUM == 19` 分支（现有 `== 16` 和 `== 17` 两个分支），并对照 PG 19 的 `heapam_decode` 核对。

### 5.2 设置 VM 位时打 heap 页 LSN

即使没有开 `wal_log_hints`，Neon 也会在设置 `PD_ALL_VISIBLE` 时打 heap 页的 LSN。原因是 pageserver 只能从 WAL 重建页。如果页被修改却没有对应的 LSN，可能出现两种问题：pageserver 返回的页上没有这个位；或者 compute 写出的页 LSN 比页内容更旧。

PG 19 中对应的位置是 `log_heap_prune_and_freeze`：
- 即使 `heap_fpi_allowed` 为 false，也打 heap 页 LSN（`pruneheap.c:2791`）。
- redo 中在相同条件下同样打 LSN（`heapam_xlog.c` ~212–224）。
- heap 块仍用 `REGBUF_NO_IMAGE`，只改 LSN 的处理。

compute 和 walredo 两边必须一致，否则 Q2 会报 heap 页 LSN 差异。

### 5.3 Hint 位与校验和

PG 18 起 `initdb` 默认开启数据校验和。原生 PG 在开启校验和时 `XLogHintBitIsNeeded()` 为真，会为 hint 位强制写 FPI。`e2b9b66f581` 把它改为只看 `wal_log_hints`。Neon 运行时 `wal_log_hints=off`，见 `compute/manifest.yaml:64`、`control_plane/src/endpoint.rs:464`。

在 PG 19 上这还不够，原因有二：
- `XLogHintBitIsNeeded()` 现在还决定 `log_heap_prune_and_freeze` 中 heap 页的 FPI 和 LSN。
- pageserver 不计算页校验和（`basebackup.rs:336` 有 "TODO include checksum"；walredo 生成的页镜像也不带校验和）。

决策：v19 的 `initdb` 加 `--no-data-checksums`（`libs/postgres_initdb`），与 v17 保持一致。`e2b9b66f581` 照样移植，这样即使集群开了校验和，FPI 也不会翻倍。验收检查：从 compute 实际收到的 basebackup 中读取 `pg_control`，确认 `data_checksum_version_init` 和 `data_checksum_version` 都是关闭状态。这样能发现遗漏的 `initdb` 调用点，也能发现导入了开启校验和的数据目录。

## 6. Neon 工作清单（N4）

以下每一项都在 N2/N3 加入 v19 构建之后，落到 `../neon` 的 `<topic>/v19` 分支上（pg19-dev-plan §3.2）。各版本相同的代码保持共用；版本相关的代码放在 `if pg_version >= PG19` 下，或拆到按版本划分的模块中，做法与现在的 v17 相同。

| 领域 | 文件 | 修改 |
| :--- | :--- | :--- |
| 绑定 | `libs/postgres_ffi/build.rs`、`src/lib.rs`、新增 `pg_constants_v19.rs` | `ReplOriginId`；不再把 v17 的 `CheckPoint` / `ControlFileData` / `MultiXactOffset` 当作版本无关类型再导出；新增 v19 常量（`MULTIXACT_OFFSETS_PER_PAGE`、RM_XLOG 码、`XLHP_VM_*`、`XLH_DELETE_NO_LOGICAL`） |
| WAL 生成器 | `xlog_utils.rs`、`wal_generator.rs` | v19 不设 `XLP_BKP_REMOVABLE`；校验页头标志位 |
| 记录解析 | `libs/postgres_ffi/src/walrecord.rs` | v19 的 `xl_heap_prune`；multixact create/truncate；16 B 的 `xl_xact_stats_item`（`XlXactParsedRecord::decode` 增加 `pg_version` 参数）；`DecodedBkpBlock.block_id` |
| Decoder | `libs/wal_decoder/src/decoder.rs`、`serialized_batch.rs`、`models/record.rs` | §4.3 的 VM 路由及其三种页镜像情况；v19 上只对没有 VM 块引用的已清除标志合成 `ClearVmBits`；新增 u64 offset 的 `NeonWalRecord` multixact 变体；SLRU 页号用 u64，`segno` 做带检查的转换 |
| 摄取 | `pageserver/src/walingest.rs` | multixact create（offset 项按目标页分组，同一页绝不发两条记录）、truncate（枚举段，回退一项）、`update_next_multixid` 改 u64；处理 `XLOG_LOGICAL_DECODING_STATUS_CHANGE` |
| Rust apply | `pageserver/src/walredo/apply_neon.rs` | `ClearVisibilityMapFlagsV2` 只在有位变化时设 LSN（v19；§4.3）；multixact offsets / members 改 u64 |
| Basebackup 与导入 | `basebackup.rs`、`import_datadir.rs`、`import_pgdata/*`、`pageserver/ctl` | members 段名改为 15 位；offsets 段名可为 5 位；支持 PG 19 的 `ControlFileData` 和 catversion |
| initdb | `libs/postgres_initdb/src/lib.rs`，以及其他所有生成 pageserver 数据的 `initdb` 调用 | v19 加 `--no-data-checksums`。还要检查 `compute_tools/src/compute.rs`、`libs/postgres_ffi/wal_craft` 和测试 fixture（`neon_fixtures.py`、`test_wal_acceptor.py`） |
| C 扩展 | `pgxn/neon_rmgr/*.c`、`pgxn/neon_walredo` | v19 的 redo（先清 VM 位、`pd_prune_xid`、COPY FREEZE 设置 VM 位）与解码（§5.1）；`ReplOriginId`；`sequence_xlog.h` |
| Fixture | `pageserver/test_data/` | 按 N1 的方法生成 v19 的 walredo 短记录和 pgbench WAL 段 |

## 7. 测试计划

- **Decoder 单元测试**（`libs/wal_decoder`、`libs/postgres_ffi`）：每种变化的记录一个测试。输入用两种来源：手工构造的字节，以及从 v19 compute 抓取的 WAL。覆盖：
  - heap INSERT / DELETE / LOCK，分别带和不带 VM 块引用。
  - UPDATE 的三种情况：只有 `VM_NEW`（同一 VM 页）、`VM_NEW` + `VM_OLD`、只有 `VM_OLD`；其中包括 HOT_UPDATE（引用 0 和 3，没有引用 1）。
  - VM 块引用分别带未压缩 FPI、压缩 FPI（必须交给 walredo）和只用于校验的 FPI。
  - 来自 `RM_HEAP2_ID` 和 `RM_NEON_ID` 的 COPY FREEZE（VM 引用交给 walredo）。
  - 带 `XLHP_VM_ALL_VISIBLE` / `ALL_FROZEN` 的 PRUNE。
  - multixact：create（u64 `moff`）、truncate（16 B，`oldestOffset` 恰在段首）、跨页的 offset 项、页号超过 `u32::MAX` 的 `ZERO_*_PAGE`。
  - 删除了统计信息的 commit（16 字节项），后面跟 twophase xid 和 origin。
  - §3.3–§3.4 中的核心记录和 AM 记录。
- **Apply 测试**（`apply_neon.rs`）：
  - 同一 VM 页上两个 heap 块的 `ClearVisibilityMapFlagsV2`。
  - 只有位变化时才设 LSN；两个掩码都没清掉位时保留原 LSN。
  - `MultixactOffsetCreateV2` 分别带一项和两项。
- **Multixact 摄取测试**（pageserver，走真实的摄取、layer 写入和页重建；覆盖发生在 layer 索引中，只测 `apply_neon.rs` 会绕过它）：从 `mid` 和 `next_mid` 两项都为零的 offsets 页开始，摄取一个两项都在这一页上的 create，检查两项；再覆盖跨页，以及 `mid = u32::MAX` 回绕到 1。
- **SLRU 段名测试**：带 5 位 `pg_multixact/offsets` 段的数据目录经过导入和 basebackup 后，段名和内容不变。
- **回归测试**（v19 上的 `test_runner/regress`）：检查 compute 的 basebackup 中的 `pg_control`（§5.3）；新增一个 COPY FREEZE 测试，重启 compute 后经 pageserver 检查 VM；`test_vm_bits.py`、`test_multixact.py`、`test_logical_replication.py`、`test_subxacts.py`、`test_twophase.py`。另新增一个测试：执行会删除统计信息的 `DROP TABLE`，然后重启 compute 并从 pageserver 读取。
- **Q2 页比对**（pg19-dev-plan §3.6）：同一段 WAL 分别用 PG 19 参考实现和 pageserver 重放，逐字节比较页内容。原生 PG 无法重放 `RM_NEON_ID` 记录，所以参考实现是加载了 v19 `neon_rmgr` 的 PG 19。完成 §4.3、§5.1 和 §5.2 后，预期没有差异。

## 8. 待决问题

1. **数据校验和。** 将来要开启的话：walredo 和 basebackup 生成的页镜像都要计算校验和，`e2b9b66f581` 也要重新评估。不在 M2 范围内，记录在此跟踪。
2. **`NeonWalRecord` 版本化。** u64 的 multixact 变体是 fork 以来首批新增的变体。需要商定命名（`…V2`），以及旧 layer 如何继续解码。`MultixactOffsetCreateV2` 的结构已确定（§3.2）。
3. **Multixact next-offset 的回移植。** 17.5 之后的 PG 17 小版本可能回移植了 `next_offset` 写入（§3.2）。把更新的 17.x 合入 `REL_17_STABLE_neon` 之前要核对，因为那样 v17 的 apply 也需要支持。
4. **清位无变化时的 VM LSN**（§4.3）。2026-12-07 已决定：v19 上 `apply_neon.rs` 只在位变化时设 LSN。接受这个差异只能支持忽略 LSN 的比较。
5. 签核：§3 和 §4.3 需要两位评审人签核（pg19-dev-plan §6）。已于 2026-12-07 完成（§9）。

## 9. 评审记录

| 轮次 | 日期 | 评审人 | 结论 | 后续 |
| :--- | :--- | :--- | :--- | :--- |
| 1 | 2026-12-07 | 评审人 1 | §3 未签核（1 项阻塞）；§4.3 未签核（4 项阻塞） | 已在 `d3e817b` 中处理 |
| 1 | 2026-12-07 | 评审人 2（阅读 `d3e817b`） | §3 未签核（1 项阻塞）；§4.3 **签核**（针对设计；逐字节一致留给实现和 Q2 验证）；§6 同意 | 已在 `ca50b3f` 中处理 |
| 2 | 2026-12-07 | 评审人 1（阅读 `ca50b3f`） | §3 **签核**；§4.3 **签核**；无剩余阻塞项 | 无 |
| 2 | 2026-12-07 | 评审人 2（阅读 `ca50b3f`） | §3 **签核**（§7 的 multixact 摄取测试只复核了设计，尚未执行）；§3.1 有一处非阻塞措辞建议 | 签核后已修正 §3.1 措辞，不改变实质内容 |

评审人 1 的意见及对应修改。每一条都在修改前对照 `REL_19_0` 和 `../neon` `7c57ffd25` 核实过。

- §3.2，阻塞：multixact offset create 的 apply 写两项，与下一页的第二条记录冲突。记录改为单项的 `MultixactOffsetCreateV2`，walingest 总是生成两条。另外补充：两个截断点都回退一项；SLRU 页号为 64 位（`7c57ffd25` 中是 `decoder.rs:570`；评审引用的第 855 行来自另一个版本）。
- §4.3，阻塞：页镜像分三种情况而不是两种，压缩或为空的 VM 页镜像交给 walredo，绝不用清位代替；`block_is_image()` 目前只认 `XLOG_FPI`；`DecodedBkpBlock` 增加 `block_id`；没有引用 1 时 `VM_OLD` 从引用 0 取旧 heap 块；COPY FREEZE 例外覆盖 `RM_NEON_ID`。
- §5.1，`neon_rmgr` 的阻塞项：redo 顺序是先清 VM 位再处理 heap 块；`redo_neon_heap_multi_insert` 必须重放 COPY FREEZE 的 VM 置位。
- §3，非阻塞：`SLRU_PAGES_PER_SEGMENT` 移到了 `pg_config_manual.h`；`xl_xact_prepare` 也带 16 字节的统计项。
- §5，非阻塞：`xlogreader.c` 的空页例外现在还要求 `bimg_len == 0`（`../neon-postgres` `29233a459e8`，合并提交 `a0ad41b9417`）。它只会拒绝声称整页都是空洞的压缩页镜像，而 `XLogRecordAssemble` 从不生成这种页镜像。
- §6（校验和）：同意。`initdb` 一行现在列出了所有生成 pageserver 数据的调用点。

评审人 2 的意见及对应修改。每一条都在修改前对照 `REL_19_0`、C 组合并 `69b0783bcd3` 和 `../neon` `7c57ffd25` 核实过。

- §3.2，阻塞：同一 offsets 页上的两条单项记录 key 和 LSN 相同，layer 索引只保留最后一条。offset 项改为按目标页分组，带显式的 `(multixid, offset)` 对；验收测试走真实的摄取和 layer。
- §3.4：其他 SLRU 并不固定为 4 位；v19 的 `pg_multixact/offsets` 可达 `1FFFF`。新增往返测试。
- §3.2：补记 `SHAREDINVALRELSYNC_ID`；16 字节的 invalidation 步长不变。
- §3.1："只有清掉了位才登记"限定为清位用的引用；MULTI_INSERT 的登记条件是 `all_frozen_set || vmbuffer_modified`。
- §4.3 和 §8 第 4 项：决定 v19 的 apply 只在位变化时设 VM 页 LSN，使 Q2 可以逐字节比较；提取页镜像沿用现有逻辑。
- §5.1：`neon_rmgr` 的 redo 必须像 PG 19 一样维护 `pd_prune_xid`。redo 函数名是 `redo_neon_heap_multi_insert`（上一版写错了）。
- §5：整页空洞的 `PageIsNew`（`pd_upper == 0`）边界，以及读端修正在 `69b0783bcd3` 之后。
- §5.3 和 §7：检查 compute 收到的 basebackup 中的 `pg_control`；Q2 使用加载了 `neon_rmgr` 的 PG 19 参考实现。

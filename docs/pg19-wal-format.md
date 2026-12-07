# PG 19 WAL-Format Review & Group C Design

> **English** | [简体中文](pg19-wal-format.zh-CN.md)

> Related: [PG 19 Data Plane Development Plan](pg19-dev-plan.md) · [PostgreSQL Fork & Modification Workflow](postgres-fork.md) · [Architecture Blueprint](architecture.md)

This document is two things at once:

- The **N4 review note** ([pg19-dev-plan](pg19-dev-plan.md) §3.2): every change to WAL records, the control file, and on-disk data-directory layout between PostgreSQL 17 and 19 that the `neon` code (decoder, pageserver, basebackup, `pgxn/` C code) must follow.
- The **design for ledger group C** (WAL format) of `../neon-postgres`: how each Neon WAL-format patch lands on PG 19, and how the pageserver handles the new visibility-map block references.

Status: **signed off** on 2026-12-07 by two reviewers for §3 and §4.3, at `ca50b3f` (§9). The §4.3 sign-off covers the design; byte-for-byte equality is shown by the implementation and Q2. The `../neon-postgres` side of group C (§5) was ported on 2026-12-07 and needs no rework from the review; the `../neon` side (§6) is in progress on `wal/v19`: `pg_control`, 64-bit multixact offsets, the 16-byte `xl_xact_stats_item`, `XLOG_LOGICAL_DECODING_STATUS_CHANGE`, the `neon_rmgr` VM redo (§5.1), and the §4.3 hybrid VM routing landed on 2026-12-07 (`455eb7927`, `42da8f53a`, `65a308800`, `86103e8f7`, `fc1f2da75`; pg19-dev-plan §7).

## 1. Scope & Sources

Checked on 2026-12-07:

| Item | Value |
| :--- | :--- |
| PG 17 baseline | `5e2f3df49d4` ("Stamp 17.5"), the upstream base of Neon's v17 pin `1e01fcea2a6` in `../neon` `fa504217c` |
| PG 19 target | tag `REL_19_0` in `../neon-postgres`; Neon patches on `REL_19_STABLE_neon` (groups A and B ported) |
| Neon code | `../neon` branch `trim/v17-only` (`7c57ffd25`, N1) |
| Group C | the 11 commits marked `C WAL format` in `PATCHES.md` on `REL_19_STABLE_neon` |

Method: diff `src/include/access/*xlog*.h`, `xlogrecord.h`, `xlog_internal.h`, `rmgrlist.h`, `catalog/pg_control.h`, `storage/bufpage.h`, the standby/lock headers, `c.h` typedefs, and the redo routines that read them. Map each change to the Rust and C code in `../neon` that parses it. Then trial-apply every group C commit onto `REL_19_STABLE_neon` (`git cherry-pick --no-commit`).

Line numbers below refer to these revisions.

## 2. Summary of Decisions

1. **Visibility map: hybrid routing** (§4.3). For v19, the pageserver routes VM updates by the VM block reference that PG 19 now registers. A VM block reference without an image to apply is stored as the cheap `NeonWalRecord::ClearVisibilityMapFlags`, not as the heap record. A VM block reference with an image is stored as an image if the image is uncompressed and not empty, and otherwise as the WAL record for walredo. The flag-based `ClearVmBits` synthesis stays for v17; on v19 it covers only a cleared flag that no VM block reference covers (§4.3 item 4, amended 2026-12-07).
2. **Neon `t_cid` records** (`554334aa3e7`) are rewritten to mirror PG 19's heap records: same block-reference layout (including `HEAP_*_BLKREF_VM`), `XLH_DELETE_NO_LOGICAL`, and the `heap_xlog_vm_clear` redo pattern. Their `RM_NEON_ID` info codes and struct layouts stay as in v17, so the decoder needs no new record parser.
3. **Heap page LSN on VM set** (`89dd2766e15`) is re-applied by intent in `log_heap_prune_and_freeze` and its redo, because `visibilitymap_set` no longer writes WAL in PG 19.
4. **Data checksums: off** for v19 (`initdb --no-data-checksums`), the same as Neon on v17. PG 18 made checksums the `initdb` default. Neon's `e2b9b66f581` and the pageserver do not support them (§5, §8).
5. **Multixact offsets are 64-bit** in PG 19. This changes the `create`/`truncate` records, the offsets SLRU page, the members segment names, and `CheckPoint`. The new `NeonWalRecord` variants are a pageserver storage-format change and get new enum variants, not edited old ones. walingest writes the two offset entries of a create as one record per target page, because the pageserver keeps only one value per key and LSN (§3.2).
6. **`beb7b53c59b`** (FPI-reduction hook) is **dropped**: nothing in `../neon` uses it. **`78d4f7bde7b`** is dropped too: it is an upstream backport already in `REL_19_0`.
7. **Latent bug found**: `libs/postgres_ffi`'s WAL generator sets `XLP_BKP_REMOVABLE` (0x0004) on every page. In PG 19 that bit means `XLP_FIRST_IS_OVERWRITE_CONTRECORD`. It is fixed with the v19 bindings (§3.3).

## 3. WAL-Format Changes 17 → 19

"Impact" says what in `../neon` must change. "None" means the change was checked and needs no work.

### 3.1 Heap & Visibility Map

PG 19 reworked how the visibility map is WAL-logged (`heapam_xlog.h`, `heapam.c`, `pruneheap.c`, `heapam_xlog.c` at `REL_19_0`).

| Change | Detail | Impact |
| :--- | :--- | :--- |
| `XLOG_HEAP2_VISIBLE` removed | Info `0x40` and `xl_heap_visible` are gone. `visibilitymap_set(heapBlk, vmBuf, flags, rlocator)` no longer writes WAL; callers log the VM change themselves | Decoder: v19 must not expect `XLOG_HEAP2_VISIBLE`. `walrecord.rs` keeps the v17 struct only |
| VM set moves into `XLOG_HEAP2_PRUNE_*` | `xl_heap_prune` loses its `reason` byte; `flags` becomes `uint16` (`SizeOfHeapPrune` = 2). New flags `XLHP_VM_ALL_VISIBLE` (1<<8) and `XLHP_VM_ALL_FROZEN` (1<<9). The VM buffer is block ref 1, registered with flags 0, so it can carry an FPI. Redo sets the bits and the VM page LSN | Decoder: parse the new header for v19. The generic block-ref path already routes the record to the VM page for walredo, as `XLOG_HEAP2_VISIBLE` was routed before |
| Heap page LSN after VM set | `log_heap_prune_and_freeze` (`pruneheap.c` ~2640–2795) registers the heap page with `REGBUF_NO_IMAGE` and does **not** stamp its LSN when only `PD_ALL_VISIBLE` changed and `!XLogHintBitIsNeeded()`. Redo (`heapam_xlog.c` ~212–224) mirrors this | Group C `89dd2766e15` (§5) |
| VM clear becomes a block ref | INSERT, MULTI_INSERT, DELETE, LOCK and LOCK_UPDATED register the VM page as block ref 1 (`HEAP_*_BLKREF_VM`). MULTI_INSERT also uses that ref to *set* all-visible and all-frozen when `XLH_INSERT_ALL_FROZEN_SET` (COPY FREEZE) is set; in PG 17 that took a separate `XLOG_HEAP2_VISIBLE`. UPDATE uses `HEAP_UPDATE_BLKREF_HEAP_NEW` 0, `HEAP_OLD` 1, `VM_NEW` 2, `VM_OLD` 3. A clearing ref is registered only when bits were actually cleared, with flags 0. MULTI_INSERT registers its VM ref when `all_frozen_set || vmbuffer_modified` (`heapam.c:2618`), so for COPY FREEZE it is there even when nothing was cleared. If the old and new heap pages are different, both were `PD_ALL_VISIBLE`, their VM bits are on the same VM page, and at least one bit was actually cleared, only `VM_NEW` is registered and redo clears both bits on it (`heapam.c:4241-4258`; `heapam_xlog.c` ~805–870). If only the old heap page needed clearing, `VM_OLD` is registered, even when both heap pages map to the same VM page. When the new tuple stays on the old page (every HOT_UPDATE and a same-page UPDATE), `clear_all_visible_new` is false, so the ref is `VM_OLD` (3), and ref 1 is absent because the old and new heap page are one buffer. `heap_xlog_update` then takes the old heap block from ref 0 (`heapam.c:4124-4125`, `4242-4258`; `heapam_xlog.c` ~795–802). Redo clears the VM bits **before** it replays the heap block (`heap_xlog_vm_clear` first), so a VM bit is never set while `PD_ALL_VISIBLE` is clear | Decoder, walingest, `neon_rmgr` (§4, §6) |
| `heap_xlog_vm_clear()` | Shared redo helper: `XLogReadBufferForRedo(VM)` → `visibilitymap_clear` + `PageSetLSN`; nothing if no block ref | Neon `t_cid` redo copies it (§5) |
| `XLH_DELETE_NO_LOGICAL` | New DELETE flag (1<<5): logical decoding skips the delete | `neon_rmgr_decode.c` must honour it for `XLOG_NEON_HEAP_DELETE` |
| `xl_heap_inplace` | Gains `dbId`, `tsId`, `relcacheInitFileInval`, `nmsgs`, `msgs[]` (`MinSizeOfHeapInplace`) | Decoder does not parse it (block-ref routing only). None |
| `VISIBILITYMAP_XLOG_CATALOG_REL` | Removed | `walrecord.rs` stops using it for v19 |

### 3.2 Transactions, Multixact & Standby

| Change | Detail | Impact |
| :--- | :--- | :--- |
| `MultiXactOffset` is `uint64` | `c.h:754`. `xl_multixact_create` becomes `mid`@0, 4 pad, `moff`@8 (u64), `nmembers`@16; `SizeOfMultiXactCreate` 12 → 20 | `XlMultiXactCreate::decode` (`walrecord.rs:29`). New `NeonWalRecord` variants with u64 `moff` (the old ones are serialized in layer files). `walingest.rs:1037-1073` and `apply_neon.rs:212-245` offset math to u64. SLRU page numbers are 64-bit: `decoder.rs:570` decodes `XLOG_MULTIXACT_ZERO_*_PAGE` as `get_u64_le() as u32`, which truncates before the `/ SLRU_PAGES_PER_SEGMENT` split. For v19, compute `segno = pageno / 32` and `rpageno = pageno % 32` in u64 first. The key's SLRU `segno` (`Key.field4`) stays u32, which allows about 2.25 × 10^14 members; convert with `u32::try_from` and fail loudly instead of `as u32` |
| `xl_multixact_truncate` redefined | Was `{oldestMultiDB, startTruncOff, endTruncOff, startTruncMemb, endTruncMemb}` (20 B); now `{oldestMultiDB, oldestMulti, oldestOffset}` (16 B). The start of the range is no longer in the record | New v19 struct. `ingest_multixact_truncate` (`walingest.rs:1117`) enumerates existing members segments and drops those before the cutoff; offsets truncation uses the page-precedes rule. Both cutoffs step back one entry, as PG 19 does: members do nothing when `oldestOffset <= 1` and otherwise cut at `MXOffsetToMemberPage(oldestOffset - 1)`; offsets cut at `MultiXactIdToOffsetPage(PreviousMultiXactId(oldestMulti))` (`multixact.c` `PerformMembersTruncation` / `PerformOffsetsTruncation`). Without the step back, an `oldestOffset` at the start of a segment would drop a segment that is still needed |
| Offsets SLRU page | `MULTIXACT_OFFSETS_PER_PAGE` = `BLCKSZ / 8` (1024 × u64; was 2048 × u32). `RecordNewMultiXact` also writes the *next* multixid's offset entry (`next_offset`, 0 skipped to 1), possibly on the next page; `ExtendMultiXactOffset(NextMultiXactId(result))` zeroes that page first | `pg_constants.rs:120` per version. The two entries are `(mid, moff)` and `(next_mid, next_offset)`, where `next_mid = NextMultiXactId(mid)` (`u32::MAX` wraps to 1) and `next_offset = moff + nmembers` (0 becomes 1). The new `MultixactOffsetCreateV2 { entries: Vec<(u32, u64)> }` carries explicit `(multixid, offset)` pairs, and walingest groups them by target page: **one** record with both entries when they are on the same page, one single-entry record per page otherwise (also when `next_mid` wraps to 1). Two records for the same page would have the same key and LSN, and the in-memory layer index keeps only the last one (`inmemory_layer.rs:625` `append_or_update_last`, which only logs a warning), so the entry for `mid` would be lost. The loss is easy to miss: the previous create has usually written the entry for `mid` already, but PG allows the current create to run first when backends create multixids concurrently (`multixact.c` `RecordNewMultiXact`) |
| Members SLRU | `long_segment_names = true` (`"%015" PRIX64`); `MultiXactMemberPagePrecedes` is plain `<` (no wraparound); `MaxMultiXactOffset` removed. Group layout (4 flag bytes + 4 xids) unchanged | `basebackup.rs:303` names members segments with 15 hex digits on v19. `nonrelfile_utils.rs:58-82` takes u64. Remove `MAX_MULTIXACT_OFFSET` |
| `CheckPoint.nextMultiOffset` u64 | `PG_CONTROL_VERSION` 1700 → 1905 | `update_next_multixid` (`xlog_utils.rs:412`) takes u64 and compares without wraparound. The v19 bindgen picks up the layout |
| `xl_xact_stats_item` | `{kind, dboid, objoid}` (12 B) → `{kind, dboid, objid_lo, objid_hi}` (16 B). Any commit that drops stats (`DROP TABLE`) carries it | `sizeof_xl_xact_stats_item` (`walrecord.rs:951`) by version; `XlXactParsedRecord::decode` takes `pg_version`. Otherwise every later field (invals, twophase xid, origin) is misread. `xl_xact_prepare` carries the same items for its dropped stats; Neon does not parse that part of a prepare record today, and a future parser must use the 16-byte size too |
| `RepOriginId` → `ReplOriginId` | Type rename only; `xl_replorigin_*` unchanged. `xl_commit_ts_set` removed (already dead) | `postgres_ffi/build.rs:129` allowlist and the re-export in `lib.rs` |
| Two-phase callbacks take `FullTransactionId` | File name format (`%08X%08X`) and `TWOPHASE_MAGIC` unchanged | None |
| Checked, unchanged | `clog.h` records, `commit_ts` entry size, `standbydefs.h` (`xl_running_xacts`, `xl_standby_locks`, `xl_invalidations`), `lockdefs.h`, `relmapper.h`, `dbcommands_xlog.h`, `storage_xlog.h`, `message.h`, `rmgrlist.h` (no rmgr added or renumbered), `SharedInvalidationMessage` (new `SHAREDINVALRELSYNC_ID` (-6), but the union is still 16 bytes, so the stride with which `walrecord.rs` skips invalidation arrays still holds), `XLOG_XACT_*` and `XACT_XINFO_*`, multixact info codes, `SLRU_PAGES_PER_SEGMENT` (still 32, but defined in `pg_config_manual.h` instead of `access/slru.h`) | None |

### 3.3 XLOG Core, Control File & Page Layout

| Change | Detail | Impact |
| :--- | :--- | :--- |
| `XLOG_PAGE_MAGIC` | `0xD116` → `0xD122` (`xlog_internal.h:35`) | bindgen picks it up. Every checked-in v17 WAL fixture needs a v19 twin (`short_v17_redo`, `sk_wal_segment_from_pgbench`) |
| XLP flag bits renumbered | `XLP_BKP_REMOVABLE` (0x0004) removed; `XLP_FIRST_IS_OVERWRITE_CONTRECORD` moves 0x0008 → **0x0004**; `XLP_ALL_FLAGS` 0x000F → 0x0007 | **Bug on v19**: `xlog_utils.rs:40` defines `XLP_BKP_REMOVABLE = 0x0004` and `wal_generator.rs:144` stamps it on every page, which PG 19's `xlogreader.c` reads as an overwrite-contrecord. Stamp `xlp_info = 0` for v19 and check `xlp_info & !XLP_ALL_FLAGS == 0` when validating page headers. Users: safekeeper test utils, benches, `walproposer_sim` |
| `CheckPoint` layout | New `bool logicalDecodingEnabled` after `wal_level`; `nextMultiOffset` is u64 (§3.2). Size 88 → 96 bytes | `SIZEOF_CHECKPOINT`, `CheckPoint::decode` follow bindgen. The hand-written parts change: `update_next_multixid` (§3.2) and the version-neutral re-exports in `postgres_ffi/src/lib.rs:212-218` (`CheckPoint`, `ControlFileData`, `MultiXactOffset`, `RepOriginId` from v17) |
| New `RM_XLOG` info codes | `XLOG_ASSIGN_LSN` 0xC0 (no-op; replaces gist's retired 0x70) and `XLOG_LOGICAL_DECODING_STATUS_CHANGE` 0xF0 (payload: one `bool`, `logicalctl.c:310`). Startup reads `checkPoint.logicalDecodingEnabled` (`xlog.c:5724`) | `ingest_raw_xlog_record` (`walingest.rs:1212`) sets `cp.logicalDecodingEnabled` on 0xF0, because compute starts from the pageserver's checkpoint copy. 0xC0 needs nothing. Add names in `describe_wal_record` and a `pg_constants_v19.rs` |
| `xl_checkpoint_redo` | `{int wal_level}` struct formalized; bytes identical to PG 17 | None |
| `ControlFileData` | `PG_CONTROL_VERSION` 1700 → 1905. New `slru_pages_per_segment` (startup checks it is 32), `data_checksum_version_init`, `default_char_signedness`. `CATALOG_VERSION_NO` 202406281 → 202610061 | `generate_pg_control` copies initdb's file, so fine. Must change: `import_pgdata/importbucket_client.rs:254-283` (decodes with v17 bindings and knows only catversion 202406281; sniff bytes 12..16 first) and `pageserver/ctl/src/main.rs:32` |
| `PageXLogRecPtr` | Now one `uint64`, halves swapped on little-endian hosts, so the bytes match `{xlogid, xrecoff}`. `PageHeaderData`, `pd_flags`, `PG_PAGE_LAYOUT_VERSION` 4 unchanged | None (`page_get_lsn` / `page_set_lsn` still correct) |
| `initdb` checksums default on | `initdb.c:167` `data_checksums = true`; `PG_DATA_CHECKSUM_VERSION` replaced by `ChecksumStateType` | Decision §5.3: pass `--no-data-checksums` in `libs/postgres_initdb` |
| `wal_compression` default method | `on` now prefers zstd | Compressed `XLOG_FPI` images already fall back to walredo (`serialized_batch.rs:317`). A compressed image on a VM block ref must take the same fallback (§4.3) |
| Checked, unchanged | `xlogrecord.h` (record header, `BKPBLOCK_*`, `BKPIMAGE_*`), `DecodeXLogRecord` block decoding, `XLogPageHeaderData` / `XLogLongPageHeaderData`, `xl_parameter_change`, `xl_end_of_recovery`, `xl_overwrite_contrecord`, `htup_details.h` infomask bits | None |

### 3.4 Other Access Methods & Data-Directory Layout

| Change | Detail | Impact |
| :--- | :--- | :--- |
| Sequence WAL header | `xl_seq_rec`, `XLOG_SEQ_LOG` and `SEQ_MAGIC` moved to the new `commands/sequence_xlog.h`; contents unchanged | `pgxn/` C code that takes `xl_seq_rec` from `commands/sequence.h` includes the new header |
| GiST | `XLOG_GIST_ASSIGN_LSN` (0x70) retired in favour of `XLOG_ASSIGN_LSN` | Not referenced in `../neon`. None |
| BRIN, nbtree, SP-GiST, GIN, hash, generic | Copyright, comments, and block-number comments only (`hash_xlog.h`); `hashovfl.c` registers the same block ids | None |
| `initdb` `subdirs[]` | Identical to PG 17 | `PGDATA_SUBDIRS` (`pg_constants_v17.rs:20-44`) copies to v19 unchanged |
| SLRU segment names | `pg_multixact/members` uses 15-hex-digit names (§3.2). Other SLRUs use short names: `%04X` is a minimum width, and `SlruCorrectSegmentFilenameLength` (`slru.c`) accepts 4, 5 or 6 digits. With 1024 offsets per page, the highest `pg_multixact/offsets` segment is `1FFFF` (5 digits; on v17 it was `FFFF`) | `basebackup.rs:303` (15 digits for members; `{segno:>04X}` already writes 5 digits for offsets); import parsers `import_datadir.rs:220` and `import_pgdata/flow.rs:365`. Test a 5-digit offsets segment through import and basebackup (§7) |
| `rmgrlist.h` | No rmgr added or renumbered; `RM_NEON_ID` 134 is still free for custom use | None |

## 4. Visibility-Map Handling in the Pageserver

### 4.1 Today (v17)

In PG 17 the heap records do not reference the VM page. They only carry `XLH_*_ALL_VISIBLE_CLEARED` / `XLH_LOCK_ALL_FROZEN_CLEARED` flags, and redo clears the VM bits through `visibilitymap_pin`. Neon reproduces that:

- `decode_heapam_record` and `decode_neonmgr_record` (`libs/wal_decoder/src/decoder.rs` ~193–390) synthesize `ClearVmBits{new_heap_blkno, old_heap_blkno, flags, vm_rel}` from the flags. They filter by shard by hand (~135–166), because the VM key is not in the record.
- `ingest_clear_vm_bits` (`pageserver/src/walingest.rs` ~402–500) stores `NeonWalRecord::ClearVisibilityMapFlags` on the VM key(s).
- `apply_neon.rs:71–117` applies it in Rust: clear the bits, and set the page LSN unless the page is new. No walredo process is needed.
- `XLOG_HEAP2_VISIBLE` has the VM page as a block ref, so the generic path in `serialized_batch.rs` (`from_decoded_filtered`, ~153) stores the record on the VM key for walredo.
- `pgxn/neon_rmgr/neon_rmgr.c` redo (~237–860) clears VM bits via `visibilitymap_pin`/`visibilitymap_clear`, as PG 17 does.

### 4.2 Options

In PG 19 every VM change the compute makes has a block ref (but see the amendment to §4.3 item 4: a cleared flag can come without one). Keeping the v17 path unchanged would **apply the clear twice**: once from the synthesized `ClearVmBits`, once from the generic block-ref path storing the heap record on the VM key. One of the two must go.

| Option | How | Pros | Cons |
| :--- | :--- | :--- | :--- |
| **A — mirror upstream** | Drop `ClearVmBits` synthesis for v19. The generic block-ref path stores the full heap record on the VM key; walredo replays it with Neon's `redo_block_filter` (`pgxn/neon_walredo/walredoproc.c:955`) skipping the heap block | Least Neon code; exactly PG's semantics; shard routing for free | The VM key stores whole heap records (tuple data) and needs a walredo round trip for every VM clear. VM pages are hot: one VM page covers 32 Ki heap pages |
| **Hybrid (chosen)** | Route by the VM block ref, but in `from_decoded_filtered` turn a VM block ref *without* an image from `RM_HEAP_ID` / `RM_NEON_ID` into `ClearVisibilityMapFlags`. A VM block ref *with* an image is stored as an image, or as the WAL record if the image cannot be extracted. Drop `ClearVmBits` synthesis for v19. PRUNE records that set VM bits keep the generic path (walredo) | Keeps the cheap Rust apply. Shard routing comes from the key. Clears only when PG actually cleared bits. Honors VM FPIs | Two code paths in the decoder by version. `ClearVisibilityMapFlags` must learn which heap blocks map to which VM block ref (UPDATE) |
| **B — ignore the block ref** | Keep v17 synthesis; skip VM block refs of heap records in the generic path | Smallest diff | Loses VM FPIs taken after a checkpoint, so torn-page protection and the "image after checkpoint" invariant break. Rejected |

### 4.3 Decision: Hybrid

For a v19 record whose rmgr is `RM_HEAP_ID` (INSERT, DELETE, UPDATE, HOT_UPDATE, LOCK), `RM_HEAP2_ID` (MULTI_INSERT, LOCK_UPDATED) or `RM_NEON_ID`, and for each block ref with `forknum == VISIBILITYMAP_FORKNUM`. The exception is a MULTI_INSERT with `XLH_INSERT_ALL_FROZEN_SET` (COPY FREEZE), from either `RM_HEAP2_ID` (`XLOG_HEAP2_MULTI_INSERT`) or `RM_NEON_ID` (`XLOG_NEON_HEAP_MULTI_INSERT`, which Neon's `heap_multi_insert` emits): that VM block ref *sets* bits and goes through the generic walredo path, like PRUNE. `flags` is the first byte of both `xl_heap_multi_insert` and `xl_neon_heap_multi_insert`; the Neon struct only adds `t_cid` after `ntuples`.

The decoder needs each block's `block_id`, because PG 19's UPDATE block refs are sparse (a same-page UPDATE has refs 0 and 3; a cross-page UPDATE has 0, 1 and 2 or 3, or both). `DecodedBkpBlock` (`libs/postgres_ffi/src/walrecord.rs:147`) has no such field today and `decoded.blocks` is in arrival order: add `pub block_id: u8`.

1. The block has an image to apply (`apply_image && has_image`), uncompressed and not empty (`bimg_len != 0`): extract it and store `Value::Image`, with the existing image logic, which also writes the record's end LSN into an initialized page. PG takes the image after `visibilitymap_clear`, so it already has the bits cleared. Today `block_is_image()` (`serialized_batch.rs:307-321`) accepts only `RM_XLOG_ID` `XLOG_FPI` / `XLOG_FPI_FOR_HINT`, so v19 extends it to these VM block refs.
2. The block has an image to apply, but it is compressed (`bkpimage_is_compressed`; `wal_compression=on` uses zstd in PG 19) or empty (`bimg_len == 0`): store the record as `NeonWalRecord::Postgres { will_init: true, rec }` for walredo, as the generic path does. It must **not** fall to case 3: that would drop the image and corrupt the VM page.
3. No image to apply (including a verify-only image from `wal_consistency_checking`): store `NeonWalRecord::ClearVisibilityMapFlags`:
   - UPDATE `VM_NEW` (ref 2): `new_heap_blkno` = heap block of ref 0. If `XLH_UPDATE_OLD_ALL_VISIBLE_CLEARED` is set and the old heap block's VM bits are on this VM page, also `old_heap_blkno`. This is the `visibilitymap_pin_ok` check in `heap_xlog_update`.
   - UPDATE `VM_OLD` (ref 3): `old_heap_blkno` only. The old heap block is ref 1 if present, otherwise ref 0 (same-page UPDATE and every HOT_UPDATE), as `heap_xlog_update` does.
   - Other records: the heap block of ref 0.
   - `flags`: `VISIBILITYMAP_VALID_BITS`, except LOCK / LOCK_UPDATED, which clear only `VISIBILITYMAP_ALL_FROZEN`.
4. `decode_heapam_record` / `decode_neonmgr_record` do not synthesize `ClearVmBits` for a v19 VM bit that a VM block ref covers.
   - **Amended on 2026-12-07 (N8, `../neon` `ea90ba87f`).** PG 19 registers the VM page only when `visibilitymap_clear()` changed the compute's copy, so a record can carry `*_ALL_VISIBLE_CLEARED` or `ALL_FROZEN_CLEARED` without a VM ref. In Neon, the compute's VM page and the pageserver's can differ. For example, `CREATE DATABASE` logs the copied VM page with `log_newpage_buffer(..., page_std = true)`, which leaves the map out of the image. The pageserver then never clears the bit: `test_pg_regress` warned `page is not marked all-visible but visibility map bit is set` on `pg_namespace`.
   - So for v19 the decoder synthesizes `ClearVmBits` for each flagged heap block whose VM page no VM ref of the record covers. `VM_NEW` covers the old heap block only when it is on the same VM page. `walingest` stores the result as `ClearVisibilityMapFlagsV2`. A covered bit is never cleared twice, and clearing a VM bit is always safe.

PRUNE records (`XLHP_VM_*`) are not touched: the VM block goes through the generic walredo path, like v17's `XLOG_HEAP2_VISIBLE`.

`ClearVisibilityMapFlags` already sets the page LSN, but always; PG's `heap_xlog_vm_clear` sets it only if a bit actually flipped. Decision (§8 item 4, with reviewer 2): for v19 the apply handles both heap blocks first and sets the LSN if either mask cleared a bit; if nothing changed, the page keeps its LSN. Then Q2 can compare the VM page byte for byte, LSN included.

Implementation (`../neon` `fc1f2da75`, 2026-12-07): case 3 writes a new variant, `NeonWalRecord::ClearVisibilityMapFlagsV2 { new_heap_blkno, old_heap_blkno, flags }`, with the LSN rule above. v17 keeps `ClearVisibilityMapFlags` and its always-set LSN unchanged, so layers that v17 timelines already hold replay as before. The classifier also checks the block layout it relies on: the VM ref id (1, or 2 / 3 for UPDATE), a heap block on ref 0 of the same relation, and that each heap block maps to this VM page. A record that fails any of these goes to walredo (case 2's path), never to a guessed clear. PRUNE needs no decoder change: the generic path already replays its VM ref, because redo takes the heap block number from the block tag.

## 5. Group C Disposition on PG 19

Trial cherry-pick onto `REL_19_STABLE_neon` (2026-12-07):

| Commit | Subject | Trial | PG 19 disposition |
| :--- | :--- | :--- | :--- |
| `c8ee40f60f9` | BRIN redo takes the block number from the record | clean | Port as is |
| `554334aa3e7` | Custom heap records with `t_cid` (`RM_NEON_ID`) | conflict: `heapam.c`, `heapam_xlog.c` | **Rewrite** (§5.1) |
| `df84fa8fc8b` | `SEQ_LOG_VALS` 32 → 0 | clean | Port as is |
| `89dd2766e15` | Always stamp the heap LSN when setting VM bits | conflict: `visibilitymap.c` | **Re-apply by intent** in `pruneheap.c` / `heapam_xlog.c` (§5.2) |
| `e43d163e3a4` | All-zero page FPI as a `BLCKSZ` hole | conflict: `xloginsert.c` | Port; resolve the conflict by hand. It needs the `xlogreader.c` "null page" exception to the `BKPIMAGE_HAS_HOLE` check from `85c677f72e2` (group D), so that hunk moves to group C. The v17 decoder already reads such images. The writer's test is `REGBUF_STANDARD && PageIsNew(page)`, and `PageIsNew` checks only `pd_upper == 0`: such a page is logged and replayed as all zeros. The reader's `bimg_len == 0` requirement came after the group C merge `69b0783bcd3`, in `29233a459e8` (merged `a0ad41b9417`) |
| `26f4663916f` | WAL-log logical-replication file state | clean | Port; check the PG 19 slot-sync and `pg_logical/` changes in the regression suite |
| `a9b92820c5d` | nbtree vacuum cycle id via FPIs | conflict: `nbtinsert.c` (local `recptr` moved) | Port; mechanical |
| `e2b9b66f581` | `XLogHintBitIsNeeded()` ignores checksums | conflict: `xlog.h` | Port; see §5.3 |
| `78d4f7bde7b` | btree split stability on ERROR | clean | **Drop**: a backport of upstream `85e0ff62b68`, which is in `REL_19_0`. The clean pick only adds an injection point `bt-split` that nothing in `../neon` uses |
| `beb7b53c59b` | Optional FPI-reduction hook (Databricks LKB-5974) | conflict: `xlog.c`, `xloginsert.c` | **Drop**: no caller in `../neon` (`grep suppress_fpi pgxn` is empty). Re-add only with a consumer |
| `a027103a4bf` | Fix OOB in `log_newpage_range` | conflict: `xloginsert.c` | Port. It deletes the `BM_PERMANENT` marking that group B carried in from the PG 18 catch-all `3750bd51f7a`, including the off-by-one fixed during P3. Neon removed that code on 2026-01-24, so the port follows |

### 5.1 Neon `t_cid` Records

`554334aa3e7` replaces the heap INSERT/DELETE/UPDATE/HOT_UPDATE/LOCK/MULTI_INSERT records with `RM_NEON_ID` (134) records that also carry `t_cid`, so the pageserver can rebuild tuples with the right command id. On PG 19:

- **Keep** the info codes (`0x00`–`0x50`, `INIT_PAGE` `0x80`) and struct layouts in `neon_xlog.h`. The decoder in `libs/postgres_ffi/src/walrecord.rs` keeps parsing them as on v17.
- **Mirror the block-ref layout** of the matching PG 19 heap record: register the VM page as block ref 1 (UPDATE: refs 2/3) under the same conditions as `heapam.c`, with flags 0. Use PG's `HEAP_*_BLKREF_*` constants.
- **Redo** in `pgxn/neon_rmgr/neon_rmgr.c` copies PG 19's structure and order: `heap_xlog_vm_clear` first, then the heap block, so a VM bit is never set while `PD_ALL_VISIBLE` is clear. For UPDATE it copies the `VM_NEW` / `VM_OLD` logic, including the `visibilitymap_pin_ok` check and the fallback of the old heap block to ref 0. Do not call `visibilitymap_pin` during redo any more.
- **`pd_prune_xid` in redo**: PG 19's heap redo maintains the page's prune hint, and `neon_rmgr` (written for v17) does not. INSERT calls `PageSetPrunable` when the xid is normal and the tuple is not frozen; UPDATE sets it on the new page as well as the old one; MULTI_INSERT calls `PageClearPrunable` when it sets the page all-frozen, and otherwise `PageSetPrunable` unless the inserted tuples are frozen (`heapam_xlog.c` ~489–496, ~655–669, ~1050). Copy each of these, or the heap page header differs from PG 19.
- **COPY FREEZE redo**: Neon's `heap_multi_insert` emits `XLOG_NEON_HEAP_MULTI_INSERT` with `XLH_INSERT_ALL_FROZEN_SET`, and §4.3 sends that VM block ref to walredo. `redo_neon_heap_multi_insert` must therefore copy the VM-set branch of PG 19's `heap_xlog_multi_insert`: `XLogReadBufferForRedoExtended(..., RBM_ZERO_ON_ERROR, ...)`, `PageInit` if `PageIsNew`, `visibilitymap_set`, `PageSetLSN`. Without it, the pageserver loses the VM bits that COPY FREEZE set.
- **DELETE** carries `XLH_DELETE_NO_LOGICAL` in `flags`; `neon_rmgr_decode.c` skips such deletes, as `heap_decode` does.
- Add a `PG_MAJORVERSION_NUM == 19` branch in `neon_rmgr_decode.c` (it has `== 16` and `== 17` branches today), checked against PG 19's `heapam_decode`.

### 5.2 Heap Page LSN on VM Set

Neon stamps the heap page LSN whenever it sets `PD_ALL_VISIBLE`, even without `wal_log_hints`. The pageserver reconstructs pages only from WAL; a page that changed without an LSN would come back from the pageserver without the bit, or could be written by compute with an older LSN than its content.

In PG 19 the place is `log_heap_prune_and_freeze`: stamp the heap page LSN even when `heap_fpi_allowed` is false (`pruneheap.c:2791`), and stamp it in redo under the same condition (`heapam_xlog.c` ~212–224). The heap block stays `REGBUF_NO_IMAGE`; only the LSN changes. Compute and walredo must agree, or Q2 shows heap-page LSN diffs.

### 5.3 Hint Bits & Checksums

PG 18 made data checksums the `initdb` default. With checksums on, `XLogHintBitIsNeeded()` is true in vanilla PG, which forces FPIs for hint bits. `e2b9b66f581` makes it depend on `wal_log_hints` only (Neon runs `wal_log_hints=off`: `compute/manifest.yaml:64`, `control_plane/src/endpoint.rs:464`).

On PG 19 that is not enough. `XLogHintBitIsNeeded()` now also decides the heap FPI and LSN in `log_heap_prune_and_freeze`, and the pageserver does not compute page checksums (`basebackup.rs:336` "TODO include checksum"; walredo images are not checksummed). Decision: run `initdb` with `--no-data-checksums` for v19 (`libs/postgres_initdb`), the same as v17. Port `e2b9b66f581` anyway, so a cluster with checksums does not double its FPIs. Acceptance check: read `pg_control` from the basebackup that compute actually receives, and check that both `data_checksum_version_init` and `data_checksum_version` are off. That catches an `initdb` call site that was missed, and an imported data directory that has checksums on.

## 6. Neon Work List (N4)

Each item lands in `../neon` on a `<topic>/v19` branch after N2/N3 add the v19 build (pg19-dev-plan §3.2). Code that is the same for every version stays shared; version-specific code goes under `if pg_version >= PG19` or into per-version modules, as for v17 today.

| Area | Files | Change |
| :--- | :--- | :--- |
| Bindings | `libs/postgres_ffi/build.rs`, `src/lib.rs`, new `pg_constants_v19.rs` | `ReplOriginId`; stop re-exporting `CheckPoint` / `ControlFileData` / `MultiXactOffset` from v17 as version-neutral; v19 constants (`MULTIXACT_OFFSETS_PER_PAGE`, RM_XLOG codes, `XLHP_VM_*`, `XLH_DELETE_NO_LOGICAL`) |
| WAL generator | `xlog_utils.rs`, `wal_generator.rs` | No `XLP_BKP_REMOVABLE` on v19; page-header flag validation |
| Record parsers | `libs/postgres_ffi/src/walrecord.rs` | v19 `xl_heap_prune`; multixact create/truncate; `xl_xact_stats_item` 16 B (`XlXactParsedRecord::decode` takes `pg_version`); `DecodedBkpBlock.block_id` |
| Decoder | `libs/wal_decoder/src/decoder.rs`, `serialized_batch.rs`, `models/record.rs` | §4.3 VM routing with its three image cases; on v19, `ClearVmBits` only for cleared flags without a VM ref; new `NeonWalRecord` multixact variants with u64 offsets; u64 SLRU page numbers with checked `segno` conversion |
| Ingest | `pageserver/src/walingest.rs` | Multixact create (offset entries grouped by target page, never two records for one page), truncate (enumerate segments, step back one entry), `update_next_multixid` u64; `XLOG_LOGICAL_DECODING_STATUS_CHANGE` |
| Rust apply | `pageserver/src/walredo/apply_neon.rs` | `ClearVisibilityMapFlagsV2` sets the LSN only when a bit changes (v19; §4.3); u64 multixact offsets / members |
| Basebackup & import | `basebackup.rs`, `import_datadir.rs`, `import_pgdata/*`, `pageserver/ctl` | 15-digit members segment names; 5-digit offsets segment names; PG 19 `ControlFileData` and catversion |
| initdb | `libs/postgres_initdb/src/lib.rs` and every other `initdb` call that creates data the pageserver serves | `--no-data-checksums` for v19. Check `compute_tools/src/compute.rs`, `libs/postgres_ffi/wal_craft`, and the test fixtures (`neon_fixtures.py`, `test_wal_acceptor.py`) too |
| C extensions | `pgxn/neon_rmgr/*.c`, `pgxn/neon_walredo` | v19 redo (VM clear first, `pd_prune_xid`, COPY FREEZE VM set) and decode (§5.1); `ReplOriginId`; `sequence_xlog.h` |
| Fixtures | `pageserver/test_data/` | v19 walredo short records and the pgbench WAL segment, generated as in N1 |

## 7. Test Plan

- **Decoder unit tests** (`libs/wal_decoder`, `libs/postgres_ffi`), one per changed record, from byte buffers built by hand and from WAL captured on a v19 compute:
  - heap INSERT / DELETE / LOCK with and without a VM block ref; UPDATE with `VM_NEW` only (same VM page), `VM_NEW` + `VM_OLD`, and `VM_OLD` only, including a HOT_UPDATE (refs 0 and 3, no ref 1); a VM block ref with an uncompressed FPI, a compressed FPI (must go to walredo), and a verify-only FPI.
  - COPY FREEZE from both `RM_HEAP2_ID` and `RM_NEON_ID` (VM ref goes to walredo).
  - PRUNE with `XLHP_VM_ALL_VISIBLE` / `ALL_FROZEN`.
  - multixact create (u64 `moff`), truncate (16 B, `oldestOffset` at the start of a segment), offset entry across a page boundary, `ZERO_*_PAGE` with a page number above `u32::MAX`.
  - commit with dropped stats (16-byte items) followed by twophase xid and origin.
  - the core and AM records in §3.3–§3.4.
- **Apply tests** (`apply_neon.rs`): `ClearVisibilityMapFlagsV2` for two heap blocks on one VM page; LSN set only when a bit changed, and kept when neither mask cleared a bit; `MultixactOffsetCreateV2` with one and with two entries.
- **Multixact ingest test** (pageserver, through real ingest, layer writes and page reconstruction, because the overwrite happens in the layer index, which an `apply_neon.rs` test bypasses): start from an offsets page where the entries for `mid` and `next_mid` are both zero, ingest a create whose two entries are on that page, and check both entries; then the cross-page case and `mid = u32::MAX` wrapping to 1.
- **SLRU name test**: a data directory with a 5-digit `pg_multixact/offsets` segment survives import and basebackup with the same name and content.
- **Regression** (`test_runner/regress` on v19): a check of `pg_control` in compute's basebackup (§5.3); a COPY FREEZE test that restarts compute and checks the VM through the pageserver; `test_vm_bits.py`, `test_multixact.py`, `test_logical_replication.py`, `test_subxacts.py`, `test_twophase.py`; plus a new test that runs `DROP TABLE` with stats, then restarts compute and reads from the pageserver.
- **Q2 page comparison** (pg19-dev-plan §3.6): replay the same WAL with a PG 19 reference and with the pageserver, and compare pages byte for byte. Vanilla PG cannot replay `RM_NEON_ID` records, so the reference is PG 19 with the v19 `neon_rmgr` loaded. Expected differences: none, after §4.3, §5.1 and §5.2.

## 8. Open Questions

1. **Data checksums.** Turning them on later needs checksums computed in walredo and in basebackup images, and `e2b9b66f581` revisited. Out of scope for M2; tracked here.
2. **`NeonWalRecord` versioning.** The u64 multixact variants are the first new variants since the fork. Agree on naming (`…V2`) and on how old layers keep decoding. The shape of `MultixactOffsetCreateV2` is decided (§3.2).
3. **Multixact next-offset backport.** PG 17 minors after 17.5 may have backported the `next_offset` write (§3.2). Check before merging a later 17.x into `REL_17_STABLE_neon`, because the v17 apply would then need it too.
4. **VM LSN on no-op clear** (§4.3). Decided 2026-12-07: for v19, `apply_neon.rs` sets the LSN only when a bit changes. Accepting the difference would only support a comparison that ignores the LSN.
5. Sign-off: two reviewers (pg19-dev-plan §6) for §3 and §4.3. Done on 2026-12-07 (§9).

## 9. Review Record

| Round | Date | Reviewer | Result | Follow-up |
| :--- | :--- | :--- | :--- | :--- |
| 1 | 2026-12-07 | Reviewer 1 | §3 not signed (1 blocking item); §4.3 not signed (4 blocking items) | Addressed in `d3e817b` |
| 1 | 2026-12-07 | Reviewer 2 (read `d3e817b`) | §3 not signed (1 blocking item); §4.3 **signed** (the design; byte-for-byte equality is left to the implementation and Q2); §6 agreed | Addressed in `ca50b3f` |
| 2 | 2026-12-07 | Reviewer 1 (read `ca50b3f`) | §3 **signed**; §4.3 **signed**; no blocking items left | None |
| 2 | 2026-12-07 | Reviewer 2 (read `ca50b3f`) | §3 **signed** (the §7 multixact ingest test was reviewed as a design, not run); one non-blocking wording note on §3.1 | §3.1 wording fixed after sign-off; no change in substance |

Reviewer 1's findings and what changed. Each was checked against `REL_19_0` and `../neon` `7c57ffd25` before the edit.

- §3.2, blocking: the multixact offset-create apply wrote two entries, which conflicts with the second record for the next page. The record is now single-entry `MultixactOffsetCreateV2`, and walingest always emits two. Also added: the one-entry step back of both truncation cutoffs, and the 64-bit SLRU page number (`decoder.rs:570` at `7c57ffd25`; the review cited line 855 of a different revision).
- §4.3, blocking: three image cases instead of two, so a compressed or empty VM image goes to walredo and is never replaced by a clear; `block_is_image()` today accepts only `XLOG_FPI`; `DecodedBkpBlock` gets `block_id`; `VM_OLD` takes the old heap block from ref 0 when ref 1 is absent; the COPY FREEZE exception covers `RM_NEON_ID`.
- §5.1, blocking for `neon_rmgr`: redo order is VM clear first, then the heap block; `redo_neon_heap_multi_insert` must replay the COPY FREEZE VM set.
- §3, non-blocking: `SLRU_PAGES_PER_SEGMENT` moved to `pg_config_manual.h`; `xl_xact_prepare` carries 16-byte stats items too.
- §5, non-blocking: the `xlogreader.c` null-page exception now also requires `bimg_len == 0` (`../neon-postgres` `29233a459e8`, merged `a0ad41b9417`). It rejects only compressed images that claim a full-page hole, which `XLogRecordAssemble` never writes.
- §6 (checksums): agreed. The `initdb` row now lists every call site that creates pageserver data.

Reviewer 2's findings and what changed. Each was checked against `REL_19_0`, the group C merge `69b0783bcd3` and `../neon` `7c57ffd25` before the edit.

- §3.2, blocking: two single-entry records for the same offsets page have the same key and LSN, and the layer index keeps only the last one. Offset entries are now grouped by target page, with explicit `(multixid, offset)` pairs, and the acceptance test goes through real ingest and layers.
- §3.4: other SLRUs are not fixed at 4 digits; `pg_multixact/offsets` reaches `1FFFF` on v19. Added a round-trip test.
- §3.2: recorded `SHAREDINVALRELSYNC_ID`; the 16-byte invalidation stride is unchanged.
- §3.1: "registered only when bits were cleared" now applies to clearing refs; MULTI_INSERT registers on `all_frozen_set || vmbuffer_modified`.
- §4.3 and §8 item 4: decided that the v19 apply sets the VM page LSN only when a bit changed, so Q2 can compare it byte for byte; image extraction reuses the existing logic.
- §5.1: `neon_rmgr` redo must maintain `pd_prune_xid` as PG 19 does. The redo function is `redo_neon_heap_multi_insert` (the previous revision named it wrongly).
- §5: the `PageIsNew` (`pd_upper == 0`) boundary of the full-page hole, and that the reader fix came after `69b0783bcd3`.
- §5.3 and §7: check `pg_control` in the basebackup compute receives; Q2 uses a PG 19 reference with `neon_rmgr` loaded.

---
title: "Autoscaling"
category: "Compute & Scaling"
lang: en
canonical: "./autoscaling.md"
fetched_at: "2026-12-06"
sources:
  - title: "Autoscaling"
    url: "https://neon.com/docs/introduction/autoscaling"
    last_updated: "2026-06-05"
  - title: "Autoscaling architecture"
    url: "https://neon.com/docs/introduction/autoscaling-architecture"
    last_updated: "2026-11-29"
  - title: "Understanding Neon's autoscaling algorithm"
    url: "https://neon.com/docs/guides/autoscaling-algorithm"
    last_updated: "2026-11-10"
  - title: "Enable Autoscaling in Neon"
    url: "https://neon.com/docs/guides/autoscaling-guide"
    last_updated: "2026-11-10"
---

# Autoscaling

> Languages: **English** | [简体中文](./autoscaling.zh-CN.md)

Neon Autoscaling dynamically adjusts the compute resources (CPU and RAM, measured in Compute Units / CUs) allocated to any primary compute or read replica in response to live workload demand, with no manual intervention or restarts.

## Overview & Core Benefits

> Source: [Autoscaling](https://neon.com/docs/introduction/autoscaling) (updated 2026-06-05)

- **On-demand scaling**: Automatically handles workloads with time-based demand variations or occasional traffic spikes.
- **Cost-effectiveness**: Avoids over-provisioning for peak load by scaling down during off-peak periods.
- **Bounded resource & cost control**: Operates strictly within a user-defined min/max CU range so resources never drop below the minimum or exceed the maximum.
- **Zero-restart operation**: Once min/max bounds are configured, scaling up and down occurs seamlessly without restarting Postgres or dropping connections.

## Architecture

> Source: [Autoscaling architecture](https://neon.com/docs/introduction/autoscaling-architecture) (updated 2026-11-29)

Because Neon decouples storage from compute, each Postgres instance runs inside its own virtual machine (VM) on a Kubernetes cluster node, with multiple VMs hosted per node. Autoscaling dynamically allocates and deallocates CPU and RAM to each VM through a coordinated control plane:

| Component | Role |
| --- | --- |
| **`autoscaler-agent`** | Runs one instance per Kubernetes node. Collects metrics from VMs on the node, computes scaling decisions, and requests resource changes. |
| **Modified Kubernetes scheduler** | Acts as the single source of truth for cluster resource allocation. Approves all upscaling requests from `autoscaler-agent` (as well as normal pod scheduling) to prevent memory overcommit. If a node is exhausted, new pods are not scheduled and upscaling requests on that node are denied. |
| **`NeonVM`** | A custom Kubernetes CRD and VM controller built on QEMU and KVM (where available) for near-native performance. When `autoscaler-agent` updates a `NeonVM` resource, the controller adds or removes vCPUs and RAM. |
| **`vm-monitor`** | Runs inside each VM alongside Postgres. Uses Linux cgroups notifications to detect rapid memory spikes and request upscaling from `autoscaler-agent`, verifies downscaling requests leave sufficient headroom, and resizes the compute cache during scaling. |

### Live Migration

When a Kubernetes node approaches saturation, `NeonVM` proactively live-migrates VMs to another node to reduce load:
- Copies internal VM state while the original VM continues running, then switches over with minimal interruption (typically ~100ms).
- Preserves the VM's IP address so client connections stay open and active queries remain uninterrupted (only a brief performance dip may be observable).
- Because storage is decoupled from compute, VMs carry minimal local disk state, making migrations fast.

### Event-Driven Memory Scaling

Postgres memory usage can spike faster than polling intervals alone can safely catch. Neon runs Postgres inside Linux **cgroups**, which emit threshold-crossing notifications to the in-VM `vm-monitor`. The `vm-monitor` immediately requests additional resources from `autoscaler-agent` on spikes and validates that downscaling operations leave sufficient free memory.

### Compute Cache (LFC)

Neon places a disk-backed **compute cache** (Local File Cache / LFC) in front of the storage layer, sized to fit inside the Linux kernel page cache.
- Accelerates queries that benefit from extra memory, especially repeated scans and index builds.
- Because of Neon's decoupled storage model, dirty writebacks are not required, enabling near-instant cache evictions.
- When the VM scales up or down, `vm-monitor` dynamically adjusts the compute cache size in coordination with `autoscaler-agent`.

Neon's autoscaling implementation is open source at [neondatabase/autoscaling](https://github.com/neondatabase/autoscaling).

## Autoscaling Algorithm

> Source: [Understanding Neon's autoscaling algorithm](https://neon.com/docs/guides/autoscaling-algorithm) (updated 2026-11-10)

The autoscaling algorithm balances **performance** (scaling up) and **efficiency** (scaling down) by evaluating three independent goal compute sizes and taking the maximum, clamped to the user's configured min/max CU range:

```text
goalCU := max(cpuGoalCU, memGoalCU, lfcGoalCU)
```

### Decision Metrics & Thresholds

| Goal | Metric | Target Threshold | Behavior |
| --- | --- | --- | --- |
| `cpuGoalCU` | 1-minute average CPU load | ≤ 90% of available CPU capacity | Scales up when the 1-minute load average exceeds 90% of allocated CPU capacity. |
| `memGoalCU` | Total VM & Postgres RAM usage | ≤ 75% of total allocated RAM | Scales up when RAM utilization exceeds 75% so Postgres has headroom without over-provisioning. |
| `lfcGoalCU` | Compute cache working set size | Fits within compute cache (up to 75% of compute RAM) | Estimates frequently accessed data across 1–60 minute windows; scales up to expand the cache when the working set exceeds 75% of RAM. |

### Metric Polling Cadence

| Interval | Component | Metrics Collected |
| --- | --- | --- |
| **Every 5 seconds** | `autoscaler-agent` | VM CPU load average (1-minute) and overall VM memory usage. |
| **Every 20 seconds** | `autoscaler-agent` | Compute cache metrics, including working set size across time windows from 1 minute, 2 minutes, up to 60 minutes. |
| **Every 100 milliseconds** | `vm-monitor` | Postgres-specific memory usage inside the VM. |

### Working Set Sizing Example

Because up to **75% of compute RAM** is available for the compute cache:
- A **2 CU** compute has **8 GB RAM** -> **6 GB** available for caching (not enough to hold a 6.4 GB database entirely in memory).
- A **3 CU** compute has **12 GB RAM** -> **9 GB** available for caching (holds the entire 6.4 GB database in memory).

## Configuration, Limits & Plan Defaults

> Source: [Enable Autoscaling in Neon](https://neon.com/docs/guides/autoscaling-guide) (updated 2026-11-10) · [Autoscaling](https://neon.com/docs/introduction/autoscaling) (updated 2026-06-05)

### Compute Sizing & Range Limits

- **Supported CU range**: **0.25 CU (1/4 CU) to 16 CU**.
- **RAM per CU**: Approximately **4 GB of RAM per CU** (e.g., 1 CU = 4 GB RAM, 2 CU = 8 GB RAM, 8 CU = 32 GB RAM).
- **Maximum autoscaling span**: **8 CU** (`max_CU - min_CU ≤ 8`). For example, if minimum is set to `1 CU`, the maximum can be at most `9 CU`.
- **Scope**: Autoscaling can be configured per compute (primary compute or read replica) or as **project-level Compute defaults** (under **Settings > Postgres > Compute defaults**). Project defaults apply only to **newly created computes** (new branches and read replicas) and do not modify existing computes.
- Scale-to-zero settings can be configured alongside autoscaling on the same compute.

### Default Autoscaling Settings by Plan

Initial default autoscaling settings for newly created projects:

| Neon Plan | Minimum Compute Size | Maximum Compute Size |
| --- | --- | --- |
| Free | 0.25 CU | 2 CU |
| Launch | 0.25 CU | 8 CU |
| Scale | 0.25 CU | 8 CU |

## Monitoring & Sizing Best Practices

> Source: [Enable Autoscaling in Neon](https://neon.com/docs/guides/autoscaling-guide) (updated 2026-11-10)

### Monitoring Dashboard

The **Monitoring > Metrics** dashboard displays the last 24 hours of autoscaling activity:
- **Allocated**: Step-wise provisioned compute and memory capacity within your min/max limits.
- **CU Usage** (blue line) and **RAM Usage** (green line): Actual resource consumption over time.
- **Reactivation behavior**: When a suspended compute reactivates, it scales immediately to your configured **minimum allocation**.

### Tuning Min & Max Bounds

- **Choose an appropriate minimum**: For smaller datasets, set your minimum CU high enough so the full dataset fits in the compute cache (≤ 75% of RAM), minimizing storage I/O.
- **Avoid clipping at the maximum**: If usage graphs regularly plateau against your configured maximum, true peak demand is hidden. You can temporarily set a higher maximum to observe actual peak demand and then tighten the limit closer to historical peaks—because autoscaling only consumes resources when there is demand, raising the maximum does not increase usage on its own.

### Inspecting Live CPU Allocation via SQL

The `neon_utils` extension exposes `num_cpus()` to inspect the current CPU allocation from within SQL while observing autoscaling behavior:

```sql
CREATE EXTENSION IF NOT EXISTS neon_utils;
SELECT num_cpus();
```

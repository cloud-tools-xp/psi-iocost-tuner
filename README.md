# psi-iocost-tuner

[![Build & Verify eBPF](https://github.com/cloud-tools-xs/psi-iocost-tuner/actions/workflows/ci.yml/badge.svg)](https://github.com/cloud-tools-xs/psi-iocost-tuner/actions/workflows/ci.yml)

**Dynamic Linux Block I/O QoS Controller powered by eBPF (`blk-mq`) and Pressure Stall Information (PSI).**

`psi-iocost-tuner` protects latency-sensitive workloads (e.g., databases, search engines, distributed storage OSDs) from "noisy neighbors" on shared NVMe/SSD storage. Instead of relying on static IOPS caps that waste disk bandwidth during idle periods, it continuously monitors microsecond-level block layer latency via CO-RE eBPF probes alongside kernel PSI stall deltas, dynamically tuning `cgroup v2` `io.cost.qos` parameters in real time.

---

## Why `psi-iocost-tuner`?

In multi-tenant cloud environments and bare-metal Kubernetes/VM clusters, standard `cgroup v2` `iocost` relies on static calibration (`io.cost.model` and `io.cost.qos`). However, NVMe performance fluctuates under sustained mixed workloads, wear-leveling, and internal garbage collection.

* **Work-Conserving Bandwidth:** Best-effort workloads (`noisy.slice`) utilize 100% of spare disk bandwidth when critical workloads (`db.slice`) are idle.
* **Sub-Second Reaction:** Uses lock-free per-CPU eBPF log2 histograms attached to `tp_btf/block_rq_issue` and `tp_btf/block_rq_complete` combined with sub-second PSI `total=` microsecond deltas to detect tail-latency spikes (`p99`) within 200 ms.
* **Out-of-the-Box Safety:** Built with pure CO-RE eBPF + Go (`cilium/ebpf`). No out-of-tree kernel modules required; gracefully restores relaxed QoS parameters on `SIGINT`/`SIGTERM`.

---

## Architecture

```text
+-------------------------------------------------------------------------+

|                            User Space (Go)                              |
|                                                                         |
|  +-----------------------+    +--------------------------------------+  |
|  |   eBPF Map Reader     |    |         AIMD Control Loop            |  |
|  | (Per-CPU Log2 Hist)   |--->|  Pressure = max(p99/target, PSI/max) |  |
|  +-----------------------+    +--------------------------------------+  |
|             ^                         |                       |         |
|             |                         v                       v         |
|  +-----------------------+    +---------------+    +-----------------+  |
|  |   PSI Delta Reader    |    | cgroup2 Writer|    |   Prometheus    |  |
|  | (io.pressure total=)  |    | (io.cost.qos) |    | (/metrics:9102) |  |
|  +-----------------------+    +---------------+    +-----------------+  |
+-------------|-------------------------|---------------------------------+

              |                         |
==============|=========================|==================================

              |        Linux Kernel     |
              |                         v
              |             +-----------------------+

              |             |   cgroup v2 blk-iocost|
              |             |  (Throttles low-weight|
              |             |   noisy cgroups)      |
              |             +-----------------------+

              |                         |
              |                         v
+-------------|-----------------------------------------------------------+

|             |              Block Layer (blk-mq)                         |
|             |                                                           |
|   [tp_btf/block_rq_issue] -------------------> [tp_btf/block_rq_complete]

|    Stores (start_ns, cgroup_id)                 Computes delta_us &     |
|    in BPF_MAP_TYPE_HASH                         updates PERCPU_HASH     |
+-------------------------------------------------------------------------+
                                        |
                                        v
                               [ NVMe / SSD / Loop ]
```

---

## Control Loop Algorithm (AIMD)

Every $\Delta t = 200\text{ ms}$, the controller evaluates the congestion signal for the protected cgroup:

$$\text{Pressure} = \max\left(\frac{L_{p99}}{L_{\text{target}}}, \ \frac{\text{PSI}_{\text{instant}}}{\text{PSI}_{\text{threshold}}}\right)$$

Where:
* $L_{p99}$ is the 99th percentile block I/O latency extracted from the eBPF histogram ($\mu\text{s}$).
* $L_{\text{target}}$ is the desired SLA latency ceiling (e.g., $2000\ \mu\text{s}$).
* $\text{PSI}_{\text{instant}}$ is the exact percentage of time at least one task in the protected cgroup was stalled on I/O during the last $\Delta t$ interval (derived from the `total=` microsecond counter in `io.pressure`).

The target latency $L_{\text{qos}}$ written to `rlat` and `wlat` in `/sys/fs/cgroup/io.cost.qos` is adjusted via **Additive Increase, Multiplicative Decrease (AIMD)**:

1. **Congestion ($\text{Pressure} > 1.0$):** Multiplicative decrease immediately tightens the controller's latency budget, forcing the kernel to throttle lower-weight cgroups (`io.weight`):
   $$L_{\text{qos}}(t+1) = \max\left(L_{\min}, \ L_{\text{qos}}(t) \times \beta\right) \quad (\beta = 0.75)$$
2. **Idle / Healthy ($\text{Pressure} \le 0.8$):** Additive increase gradually releases disk bandwidth back to background tasks:
   $$L_{\text{qos}}(t+1) = \min\left(L_{\max}, \ L_{\text{qos}}(t) + \alpha\right) \quad (\alpha = 100\ \mu\text{s})$$
3. **Deadband ($0.8 < \text{Pressure} \le 1.0$):** Holds current state to prevent control-loop oscillation.

---

## Prerequisites

* **Linux Kernel:** `5.15+` with BTF enabled (`/sys/kernel/btf/vmlinux`) and `CONFIG_BLK_CGROUP_IOCOST=y`.
* **Cgroup Hierarchy:** Unified `cgroup v2` mounted at `/sys/fs/cgroup`.
* **Build Tools:** `go 1.26+`, `clang`, `llvm`, and `bpftool`.

---

## Build & Installation

```bash
# 1. Clone the repository
git clone git@github.com:<your-username>/psi-iocost-tuner.git
cd psi-iocost-tuner

# 2. Download dependencies, generate vmlinux.h, compile eBPF bytecode, and build binary
make build
```

---

## Usage

### Production (with pre-calibrated `io.cost.model`)
```bash
sudo ./bin/psi-iocost-tuner \
  --dev 259:0 \
  --protect db.slice \
  --target-lat 2000 \
  --psi-thresh 5.0 \
  --metrics-addr :9102
```

### CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `--dev` | `7:0` | Target block device `MAJOR:MINOR` (e.g., `259:0` for `nvme0n1`). |
| `--protect` | `db.slice` | Relative path under `/sys/fs/cgroup` to protect. |
| `--target-lat` | `2000` | Target `p99` I/O latency SLA in microseconds ($\mu\text{s}$). |
| `--psi-thresh` | `5.0` | Maximum tolerated instant `some` PSI stall percentage. |
| `--min-lat` | `500` | Lower bound for `rlat`/`wlat` in `io.cost.qos` ($\mu\text{s}$). |
| `--max-lat` | `10000` | Upper bound for `rlat`/`wlat` in `io.cost.qos` ($\mu\text{s}$). |
| `--interval` | `200` | Control loop evaluation interval in milliseconds. |
| `--init-model` | `false` | Initialize a fallback linear `io.cost.model` (for loop/test devices only). |
| `--metrics-addr` | `:9102` | Bind address for the Prometheus `/metrics` endpoint. |

---

## Local Simulation & Benchmarks

You can safely reproduce a noisy-neighbor scenario locally without touching physical disks using the included simulation script (`loop` device + `fio` + `cgroup v2`):

```bash
# Terminal 1: Start the simulation harness
sudo ./scripts/sim_noisy_neighbor.sh

# Terminal 2: Start the tuner using the MAJOR:MINOR printed by the script
sudo ./bin/psi-iocost-tuner --dev 7:0 --protect db.slice --target-lat 2000 --init-model
```

```
Example output during a noisy-neighbor burst (`--target-lat 200 --psi-thresh 5.0`):

10:11:28 [TUNE] ops=11735 | p99=48us | PSI=0.00%  | pressure=0.24 -> new rlat/wlat=2361us
10:11:28 [TUNE] ops=8569  | p99=48us | PSI=20.42% | pressure=4.08 -> new rlat/wlat=1771us
10:11:28 [TUNE] ops=8487  | p99=48us | PSI=18.99% | pressure=3.80 -> new rlat/wlat=1328us
10:11:29 [TUNE] ops=8894  | p99=48us | PSI=18.95% | pressure=3.79 -> new rlat/wlat=996us
10:11:29 [TUNE] ops=12642 | p99=48us | PSI=0.00%  | pressure=0.24 -> new rlat/wlat=1096us
```


### Grafana Dashboard
Import `deploy/grafana-dashboard.json` into Grafana (with a `1s` Prometheus scrape interval) to visualize `p99` latency stabilization and dynamic `io.cost.qos` adjustments during I/O contention.

---

## Known Limitations & Production Considerations

* **Cgroup Weight Differentiation (`io.weight`):** `io.cost.qos` controls the device-wide latency target (`vrate` scaling). For the kernel to selectively throttle noisy neighbors while preserving SLA for the protected workload, cgroups must have differentiated `io.weight` values configured (e.g., `1000` for `db.slice` vs. `50` for best-effort workloads).
* **Calibrated `io.cost.model` on NVMe:** On physical NVMe drives, `--init-model` should remain `false` and `io.cost.model` should be calibrated per drive model using `iocost_coef_gen.py` from the Linux kernel tools (`tools/cgroup/`).
* **Buffered Writeback & Async I/O Attribution:** `bpf_get_current_cgroup_id()` in `block_rq_issue` accurately attributes synchronous and direct I/O (`O_DIRECT`). For asynchronous page-cache writebacks flushed by `kworker` threads, full cgroup attribution requires reading the blkg association directly from `struct bio` (`bio->bi_blkg->blkcg->css.id`).
* **Histogram Map Reset Overhead:** Resetting `BPF_MAP_TYPE_PERCPU_HASH` via user-space iteration and key deletion is simple and sufficient for moderate IOPS, though it introduces minor allocation churn under extreme I/O rates (`>500k IOPS`). A production evolution would filter target cgroup/device in kernel space and flip between two pre-allocated `BPF_MAP_TYPE_PERCPU_ARRAY` maps (double buffering).

---

## License

* User-space Go code: **Apache 2.0** (see `LICENSE`)
* eBPF kernel probes (`bpf/`): **Dual BSD/GPL** (see `bpf/LICENSE`)

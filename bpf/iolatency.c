//go:build ignore

#include "vmlinux.h"
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include <bpf/bpf_core_read.h>

char LICENSE[] SEC("license") = "Dual BSD/GPL";

#define MAX_SLOTS 32
#define MAX_INFLIGHT 65536

struct req_key_t {
    __u32 dev;
    __u32 _pad;
    __u64 sector;
};

struct req_val_t {
    __u64 start_ns;
    __u64 cgroup_id;
};

struct hist_key_t {
    __u64 cgroup_id;
    __u32 dev;
    __u32 slot;
};

struct {
    __uint(type, BPF_MAP_TYPE_HASH);
    __uint(max_entries, MAX_INFLIGHT);
    __type(key, struct req_key_t);
    __type(value, struct req_val_t);
} inflight_reqs SEC(".maps");

struct {
    __uint(type, BPF_MAP_TYPE_PERCPU_HASH);
    __uint(max_entries, 16384);
    __type(key, struct hist_key_t);
    __type(value, __u64);
} latency_hist SEC(".maps");

static __always_inline __u32 log2l(__u64 v) {
    __u32 r = 0;
    while (v >>= 1) {
        r++;
    }
    return r >= MAX_SLOTS ? (MAX_SLOTS - 1) : r;
}

SEC("tp_btf/block_rq_issue")
int BPF_PROG(handle_block_rq_issue, struct request *rq) {
    if (!rq) {
        return 0;
    }

    struct gendisk *disk = BPF_CORE_READ(rq, q, disk);
    if (!disk) {
        return 0;
    }

    __u32 major = BPF_CORE_READ(disk, major);
    __u32 first_minor = BPF_CORE_READ(disk, first_minor);
    __u32 dev = (major << 20) | first_minor;

    struct req_key_t key = {
        .dev = dev,
        .sector = BPF_CORE_READ(rq, __sector),
    };

    struct req_val_t val = {
        .start_ns = bpf_ktime_get_ns(),
        .cgroup_id = bpf_get_current_cgroup_id(),
    };

    bpf_map_update_elem(&inflight_reqs, &key, &val, BPF_ANY);
    return 0;
}

SEC("tp_btf/block_rq_complete")
int BPF_PROG(handle_block_rq_complete, struct request *rq, blk_status_t error, unsigned int nr_bytes) {
    if (!rq) {
        return 0;
    }

    struct gendisk *disk = BPF_CORE_READ(rq, q, disk);
    if (!disk) {
        return 0;
    }

    __u32 major = BPF_CORE_READ(disk, major);
    __u32 first_minor = BPF_CORE_READ(disk, first_minor);
    __u32 dev = (major << 20) | first_minor;

    struct req_key_t key = {
        .dev = dev,
        .sector = BPF_CORE_READ(rq, __sector),
    };

    struct req_val_t *val = bpf_map_lookup_elem(&inflight_reqs, &key);
    if (!val) {
        return 0;
    }

    __u64 now = bpf_ktime_get_ns();
    if (now > val->start_ns) {
        __u64 delta_us = (now - val->start_ns) / 1000;
        __u32 slot = log2l(delta_us);

        struct hist_key_t hkey = {
            .cgroup_id = val->cgroup_id,
            .dev = dev,
            .slot = slot,
        };

        __u64 *count = bpf_map_lookup_elem(&latency_hist, &hkey);
        if (count) {
            __sync_fetch_and_add(count, 1);
        } else {
            __u64 init_val = 1;
            bpf_map_update_elem(&latency_hist, &hkey, &init_val, BPF_NOEXIST);
        }
    }

    bpf_map_delete_elem(&inflight_reqs, &key);
    return 0;
}

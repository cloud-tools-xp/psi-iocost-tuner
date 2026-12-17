package bpf

import (
	"fmt"
	"math"

	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
)

//go:generate bpf2go -cc clang -cflags "-O2 -g -Wall -D__TARGET_ARCH_x86" iolatency ../../bpf/iolatency.c -- -I../../bpf

const maxSlots = 32

type HistKey struct {
	CgroupID uint64
	Dev      uint32
	Slot     uint32
}

type Loader struct {
	objs  iolatencyObjects
	links []link.Link
}

func NewLoader() (*Loader, error) {
	if err := rlimit.RemoveMemlock(); err != nil {
		return nil, fmt.Errorf("failed to remove memlock rlimit: %w", err)
	}

	var objs iolatencyObjects
	if err := loadIolatencyObjects(&objs, nil); err != nil {
		return nil, fmt.Errorf("loading eBPF objects: %w", err)
	}

	l := &Loader{objs: objs}

	lIssue, err := link.AttachTracing(link.TracingOptions{
		Program: objs.HandleBlockRqIssue,
	})
	if err != nil {
		l.Close()
		return nil, fmt.Errorf("attaching block_rq_issue: %w", err)
	}
	l.links = append(l.links, lIssue)

	lComplete, err := link.AttachTracing(link.TracingOptions{
		Program: objs.HandleBlockRqComplete,
	})
	if err != nil {
		l.Close()
		return nil, fmt.Errorf("attaching block_rq_complete: %w", err)
	}
	l.links = append(l.links, lComplete)

	return l, nil
}

func (l *Loader) ReadAndResetP99(targetCgroupID uint64, targetDev uint32) (float64, uint64, error) {
	var buckets [maxSlots]uint64
	var totalOps uint64
	var keysToDelete []HistKey

	iter := l.objs.LatencyHist.Iterate()
	var key HistKey
	var perCPUValues []uint64

	for iter.Next(&key, &perCPUValues) {
		if key.CgroupID != targetCgroupID || key.Dev != targetDev {
			continue
		}

		var sum uint64
		for _, v := range perCPUValues {
			sum += v
		}

		if key.Slot < maxSlots {
			buckets[key.Slot] += sum
			totalOps += sum
		}
		keysToDelete = append(keysToDelete, key)
	}

	if err := iter.Err(); err != nil {
		return 0, 0, fmt.Errorf("iterating latency_hist: %w", err)
	}

	for _, k := range keysToDelete {
		_ = l.objs.LatencyHist.Delete(&k)
	}

	if totalOps == 0 {
		return 0, 0, nil
	}

	p99 := calculatePercentile(buckets, totalOps, 0.99)
	return p99, totalOps, nil
}

func calculatePercentile(buckets [maxSlots]uint64, total uint64, pct float64) float64 {
	targetCount := uint64(math.Ceil(float64(total) * pct))
	var cumulative uint64

	for slot := 0; slot < maxSlots; slot++ {
		cumulative += buckets[slot]
		if cumulative >= targetCount {
			if slot == 0 {
				return 1.0
			}
			lower := float64(uint64(1) << slot)
			upper := float64(uint64(1) << (slot + 1))
			return (lower + upper) / 2.0
		}
	}
	return float64(uint64(1) << (maxSlots - 1))
}

func (l *Loader) Close() {
	for _, lk := range l.links {
		_ = lk.Close()
	}
	_ = l.objs.Close()
}


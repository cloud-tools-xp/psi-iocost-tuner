package metrics

import (
	"log"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Exporter struct {
	P99LatencyUs  prometheus.Gauge
	ObservedIOPS  prometheus.Gauge
	PSISomeAvg10  prometheus.Gauge
	QosTargetLat  prometheus.Gauge
	PressureRatio prometheus.Gauge
}

func NewExporter(cgroupName, dev string) *Exporter {
	labels := prometheus.Labels{
		"cgroup": cgroupName,
		"device": dev,
	}

	return &Exporter{
		P99LatencyUs: promauto.NewGauge(prometheus.GaugeOpts{
			Name:        "iocost_tuner_ebpf_p99_latency_microseconds",
			Help:        "Current p99 I/O latency of protected cgroup via eBPF blk-mq probe (us)",
			ConstLabels: labels,
		}),
		ObservedIOPS: promauto.NewGauge(prometheus.GaugeOpts{
			Name:        "iocost_tuner_ebpf_iops",
			Help:        "Completed I/O operations per second for protected cgroup",
			ConstLabels: labels,
		}),
		PSISomeAvg10: promauto.NewGauge(prometheus.GaugeOpts{
			Name:        "iocost_tuner_psi_some_avg10_percent",
			Help:        "Linux Pressure Stall Information (some avg10) for protected cgroup (%)",
			ConstLabels: labels,
		}),
		QosTargetLat: promauto.NewGauge(prometheus.GaugeOpts{
			Name:        "iocost_tuner_qos_target_latency_microseconds",
			Help:        "Current target latency rlat/wlat set in /sys/fs/cgroup/io.cost.qos (us)",
			ConstLabels: labels,
		}),
		PressureRatio: promauto.NewGauge(prometheus.GaugeOpts{
			Name:        "iocost_tuner_congestion_pressure_ratio",
			Help:        "Calculated congestion ratio (> 1.0 triggers AIMD throttling)",
			ConstLabels: labels,
		}),
	}
}

func StartServer(addr string) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())

	go func() {
		log.Printf("[METRICS] Prometheus exporter listening on http://0.0.0%s/metrics", addr)
		if err := http.ListenAndServe(addr, mux); err != nil {
			log.Printf("[ERR] Metrics HTTP server failed: %v", err)
		}
	}()
}

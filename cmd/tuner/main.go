package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"psi-iocost-tuner/internal/bpf"
	"psi-iocost-tuner/internal/controller"
	"psi-iocost-tuner/internal/metrics"
)

func main() {
	var (
		cgroupRoot   = flag.String("cgroup-root", "/sys/fs/cgroup", "Path to cgroup v2 mountpoint")
		protectedCg  = flag.String("protect", "db.slice", "Relative path to protected cgroup (e.g. db.slice)")
		devMajMin    = flag.String("dev", "7:0", "Target block device MAJOR:MINOR (e.g. 7:0 for loop0, 259:0 for nvme0n1)")
		targetLatUs  = flag.Float64("target-lat", 2000, "Target p99 latency SLA in microseconds")
		psiThreshold = flag.Float64("psi-thresh", 5.0, "Maximum tolerated PSI 'some avg10' percentage")
		minLatUs     = flag.Float64("min-lat", 500, "Minimum rlat/wlat bound in io.cost.qos (us)")
		maxLatUs     = flag.Float64("max-lat", 10000, "Maximum rlat/wlat bound in io.cost.qos (us)")
		intervalMs   = flag.Int("interval", 200, "Control loop interval in milliseconds")
		metricsAddr  = flag.String("metrics-addr", ":9102", "Bind address for Prometheus /metrics endpoint")
		initModel    = flag.Bool("init-model", false, "Initialize default linear io.cost.model (for loop/test devices only)")
	)
	flag.Parse()

	if os.Geteuid() != 0 {
		log.Fatal("Error: Daemon requires root privileges (CAP_BPF, CAP_SYS_ADMIN) to load eBPF and write to cgroups.")
	}

	devID, err := parseMkdev(*devMajMin)
	if err != nil {
		log.Fatalf("Invalid device format '%s': %v", *devMajMin, err)
	}

	log.Println("Loading eBPF probe (blk-mq latency tracer)...")
	loader, err := bpf.NewLoader()
	if err != nil {
		log.Fatalf("Failed to load eBPF: %v", err)
	}
	defer loader.Close()

	exp := metrics.NewExporter(*protectedCg, *devMajMin)
	metrics.StartServer(*metricsAddr)

	cfg := controller.Config{
		CgroupRoot:      *cgroupRoot,
		ProtectedCgroup: *protectedCg,
		DeviceMajorMin:  *devMajMin,
		DeviceID:        devID,
		TargetLatUs:     *targetLatUs,
		PSIThreshold:    *psiThreshold,
		MinQosLatUs:     *minLatUs,
		MaxQosLatUs:     *maxLatUs,
		AlphaIncreaseUs: 100.0,
		BetaDecrease:    0.75,
		Interval:        time.Duration(*intervalMs) * time.Millisecond,
		Metrics:         exp,
		InitModel:	 *initModel,
	}

	ctrl, err := controller.NewController(cfg, loader)
	if err != nil {
		log.Fatalf("Failed to initialize controller: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := ctrl.Run(ctx); err != nil {
		log.Fatalf("Runtime error: %v", err)
	}

	log.Println("Daemon gracefully stopped.")
}

func parseMkdev(majMin string) (uint32, error) {
	parts := strings.Split(majMin, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("expected MAJOR:MINOR format (e.g. 259:0)")
	}
	maj, err := strconv.ParseUint(parts[0], 10, 12)
	if err != nil {
		return 0, fmt.Errorf("invalid major number: %w", err)
	}
	min, err := strconv.ParseUint(parts[1], 10, 20)
	if err != nil {
		return 0, fmt.Errorf("invalid minor number: %w", err)
	}
	return uint32((maj << 20) | min), nil
}

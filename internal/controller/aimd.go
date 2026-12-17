package controller

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"psi-iocost-tuner/internal/bpf"
	"psi-iocost-tuner/internal/metrics"
)

type Config struct {
	CgroupRoot      string
	ProtectedCgroup string
	DeviceMajorMin  string
	DeviceID        uint32
	TargetLatUs     float64
	PSIThreshold    float64
	MinQosLatUs     float64
	MaxQosLatUs     float64
	AlphaIncreaseUs float64
	BetaDecrease    float64
	Interval        time.Duration
	InitModel       bool
	Metrics         *metrics.Exporter
}

type Controller struct {
	cfg            Config
	bpfLoader      *bpf.Loader
	protectedID    uint64
	currentQosLat  float64
	lastPSITotalUs uint64
	hasLastPSI     bool
	lastStepTime   time.Time
}

func NewController(cfg Config, loader *bpf.Loader) (*Controller, error) {
	cgPath := filepath.Join(cfg.CgroupRoot, cfg.ProtectedCgroup)
	cgID, err := getCgroupID(cgPath)
	if err != nil {
		return nil, fmt.Errorf("getting cgroup ID for %s: %w", cgPath, err)
	}

	if cfg.InitModel {
		modelPath := filepath.Join(cfg.CgroupRoot, "io.cost.model")
		modelPayload := fmt.Sprintf("%s ctrl=user model=linear rbps=1000000000 rseqiops=100000 rrandiops=50000 wbps=500000000 wseqiops=50000 wrandiops=25000\n",
			cfg.DeviceMajorMin)
		if err := os.WriteFile(modelPath, []byte(modelPayload), 0644); err != nil {
			return nil, fmt.Errorf("initializing io.cost.model for %s (is CONFIG_BLK_CGROUP_IOCOST enabled?): %w", cfg.DeviceMajorMin, err)
		}
	}

	return &Controller{
		cfg:           cfg,
		bpfLoader:     loader,
		protectedID:   cgID,
		currentQosLat: cfg.MaxQosLatUs,
	}, nil
}

func (c *Controller) Run(ctx context.Context) error {
	ticker := time.NewTicker(c.cfg.Interval)
	defer ticker.Stop()

	defer func() {
		log.Printf("[SHUTDOWN] Restoring relaxed QoS parameters (%.0f us)...", c.cfg.MaxQosLatUs)
		_ = c.applyIoCostQoS(c.cfg.MaxQosLatUs)
	}()

	log.Printf("[START] Monitoring cgroup '%s' (ID: %d) on device %s",
		c.cfg.ProtectedCgroup, c.protectedID, c.cfg.DeviceMajorMin)

	c.lastStepTime = time.Now()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := c.step(); err != nil {
				log.Printf("[WARN] Control loop error: %v", err)
			}
		}
	}
}

func (c *Controller) step() error {
	now := time.Now()
	elapsedUs := float64(now.Sub(c.lastStepTime).Microseconds())
	c.lastStepTime = now

	p99Lat, ops, err := c.bpfLoader.ReadAndResetP99(c.protectedID, c.cfg.DeviceID)
	if err != nil {
		return err
	}

	psiPath := filepath.Join(c.cfg.CgroupRoot, c.cfg.ProtectedCgroup, "io.pressure")
	psiInstantPct, err := c.readInstantPSIPercent(psiPath, elapsedUs)
	if err != nil {
		return err
	}

	latRatio := 0.0
	if ops > 0 {
		latRatio = p99Lat / c.cfg.TargetLatUs
	}
	psiRatio := psiInstantPct / c.cfg.PSIThreshold
	pressure := math.Max(latRatio, psiRatio)

	prevLat := c.currentQosLat

	if pressure > 1.0 {
		c.currentQosLat = math.Max(c.cfg.MinQosLatUs, c.currentQosLat*c.cfg.BetaDecrease)
	} else if pressure <= 0.8 {
		c.currentQosLat = math.Min(c.cfg.MaxQosLatUs, c.currentQosLat+c.cfg.AlphaIncreaseUs)
	}

	if math.Abs(c.currentQosLat-prevLat) >= 1.0 {
		if err := c.applyIoCostQoS(c.currentQosLat); err != nil {
			return err
		}
		log.Printf("[TUNE] ops=%d | p99=%.0fus | PSI=%.2f%% | pressure=%.2f -> new rlat/wlat=%.0fus",
			ops, p99Lat, psiInstantPct, pressure, c.currentQosLat)
	}

	if c.cfg.Metrics != nil && elapsedUs > 0 {
		iops := float64(ops) / (elapsedUs / 1e6)
		c.cfg.Metrics.P99LatencyUs.Set(p99Lat)
		c.cfg.Metrics.ObservedIOPS.Set(iops)
		c.cfg.Metrics.PSISomeAvg10.Set(psiInstantPct)
		c.cfg.Metrics.QosTargetLat.Set(c.currentQosLat)
		c.cfg.Metrics.PressureRatio.Set(pressure)
	}

	return nil
}

func (c *Controller) applyIoCostQoS(targetLatUs float64) error {
	qosPath := filepath.Join(c.cfg.CgroupRoot, "io.cost.qos")
	lat := int(math.Round(targetLatUs))

	payload := fmt.Sprintf("%s enable=1 ctrl=user rpct=95.00 rlat=%d wpct=95.00 wlat=%d min=15.00 max=100.00\n",
		c.cfg.DeviceMajorMin, lat, lat)

	return os.WriteFile(qosPath, []byte(payload), 0644)
}

func (c *Controller) readInstantPSIPercent(path string, elapsedUs float64) (float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}

	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "some ") {
			for _, field := range strings.Fields(line) {
				if strings.HasPrefix(field, "total=") {
					totalUs, err := strconv.ParseUint(strings.TrimPrefix(field, "total="), 10, 64)
					if err != nil {
						return 0, err
					}
					if !c.hasLastPSI || elapsedUs <= 0 {
						c.lastPSITotalUs = totalUs
						c.hasLastPSI = true
						return 0, nil
					}
					deltaUs := float64(totalUs - c.lastPSITotalUs)
					c.lastPSITotalUs = totalUs
					pct := (deltaUs / elapsedUs) * 100.0
					if pct > 100.0 {
						pct = 100.0
					}
					return pct, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("total= counter not found in %s", path)
}

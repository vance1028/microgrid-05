// Package config loads and validates microgrid duty-officer configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Config is the raw, file-facing configuration.
type Config struct {
	Port              string  `json:"port"`
	BlackStartTimeout string  `json:"black_start_timeout"`
	TempThresholdC    float64 `json:"temp_threshold_c"`
	WorkOrderDeadline string  `json:"work_order_deadline"`
	SOCThreshold      float64 `json:"soc_threshold"`
	MonitorInterval   string  `json:"monitor_interval"`
	RecoveryInterval  string  `json:"recovery_interval"`
}

// Default returns production-safe defaults for the Ejina Banner microgrid.
func Default() Config {
	return Config{
		Port:              "59537",
		BlackStartTimeout: "15m",
		TempThresholdC:    45.0,
		WorkOrderDeadline: "10m",
		SOCThreshold:      0.20,
		MonitorInterval:   "5s",
		RecoveryInterval:  "5s",
	}
}

// Load reads configuration from path, overlaying non-zero values on the
// defaults. A missing file yields the defaults so the service is self-contained.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read config %s: %w", path, err)
	}
	var file Config
	if err := json.Unmarshal(data, &file); err != nil {
		return cfg, fmt.Errorf("parse config %s: %w", path, err)
	}
	if file.Port != "" {
		cfg.Port = file.Port
	}
	if file.BlackStartTimeout != "" {
		cfg.BlackStartTimeout = file.BlackStartTimeout
	}
	if file.TempThresholdC != 0 {
		cfg.TempThresholdC = file.TempThresholdC
	}
	if file.WorkOrderDeadline != "" {
		cfg.WorkOrderDeadline = file.WorkOrderDeadline
	}
	if file.SOCThreshold != 0 {
		cfg.SOCThreshold = file.SOCThreshold
	}
	if file.MonitorInterval != "" {
		cfg.MonitorInterval = file.MonitorInterval
	}
	if file.RecoveryInterval != "" {
		cfg.RecoveryInterval = file.RecoveryInterval
	}
	return cfg, nil
}

// Resolved is the configuration with parsed durations, ready for use.
type Resolved struct {
	Port              string
	BlackStartTimeout time.Duration
	TempThresholdC    float64
	WorkOrderDeadline time.Duration
	SOCThreshold      float64
	MonitorInterval   time.Duration
	RecoveryInterval  time.Duration
}

// Resolve validates Config and produces a Resolved value.
func (c Config) Resolve() (Resolved, error) {
	r := Resolved{
		Port:           c.Port,
		TempThresholdC: c.TempThresholdC,
		SOCThreshold:   c.SOCThreshold,
	}
	parse := func(name, s string) (time.Duration, error) {
		if s == "" {
			return 0, fmt.Errorf("%s is empty", name)
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", name, err)
		}
		return d, nil
	}
	var err error
	if r.BlackStartTimeout, err = parse("black_start_timeout", c.BlackStartTimeout); err != nil {
		return r, err
	}
	if r.WorkOrderDeadline, err = parse("work_order_deadline", c.WorkOrderDeadline); err != nil {
		return r, err
	}
	if r.MonitorInterval, err = parse("monitor_interval", c.MonitorInterval); err != nil {
		return r, err
	}
	if r.RecoveryInterval, err = parse("recovery_interval", c.RecoveryInterval); err != nil {
		return r, err
	}
	if r.Port == "" {
		r.Port = "59537"
	}
	if r.TempThresholdC <= 0 {
		return r, errors.New("temp_threshold_c must be positive")
	}
	if r.SOCThreshold <= 0 || r.SOCThreshold >= 1 {
		return r, errors.New("soc_threshold must be in (0,1)")
	}
	return r, nil
}

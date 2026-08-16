// Command microgrid-duty starts the Ejina Banner source-grid-load-storage
// microgrid duty-officer HTTP service.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/api"
	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
	"microgrid-duty/internal/worker"
)

func main() {
	cfgPath := os.Getenv("MICROGRID_CONFIG")
	if cfgPath == "" {
		cfgPath = "config/config.json"
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	resolved, err := cfg.Resolve()
	if err != nil {
		log.Fatalf("config resolve: %v", err)
	}

	st := store.NewMemory()
	duty := app.New(resolved, st)
	if err := seed(duty); err != nil {
		log.Fatalf("seed: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	monitor := worker.NewTemperatureMonitor(duty, resolved.MonitorInterval, defaultSampler(duty))
	go monitor.Run(ctx)
	supervisor := worker.NewRecoverySupervisor(duty, resolved.RecoveryInterval)
	go supervisor.Run(ctx)

	mux := api.NewHandler(duty).Routes()
	srv := &http.Server{
		Addr:              ":" + resolved.Port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Printf("microgrid-duty listening on :%s", resolved.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()
	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}

func seed(duty *app.DutyOfficer) error {
	batteries := []domain.BatteryCompartment{
		{ID: "batt-1", SOC: 0.82, TempC: 34, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-2", SOC: 0.76, TempC: 36, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-3", SOC: 0.70, TempC: 33, State: domain.BatteryIdle, UpdatedAt: time.Now()},
	}
	loads := []domain.CriticalLoad{
		{ID: "load-hospital", Name: "额济纳旗医院", PowerKW: 200},
		{ID: "load-water", Name: "水厂", PowerKW: 80},
	}
	assets := []domain.Asset{
		{ID: "wind-1", Kind: domain.AssetWind, Online: true, PowerKW: 1500},
		{ID: "pv-1", Kind: domain.AssetPV, Online: true, PowerKW: 800},
	}
	return duty.Bootstrap(context.Background(), batteries, loads, assets)
}

func defaultSampler(duty *app.DutyOfficer) worker.TempSampler {
	return func() map[string]float64 {
		st, _ := duty.State(context.Background())
		out := make(map[string]float64, len(st.Batteries))
		for _, b := range st.Batteries {
			out[b.ID] = b.TempC
		}
		return out
	}
}

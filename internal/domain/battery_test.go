package domain

import (
	"testing"
	"time"
)

func TestBatteryStateTransitions(t *testing.T) {
	now := time.Now()
	b := &BatteryCompartment{ID: "b1", State: BatteryIdle}

	// happy grid-forming path: idle -> black_start -> grid_support -> idle
	mustBattery(t, b.SetState(BatteryBlackStart, now))
	if b.State != BatteryBlackStart {
		t.Fatalf("want black_start, got %s", b.State)
	}
	mustBattery(t, b.SetState(BatteryGridSupport, now))
	mustBattery(t, b.SetState(BatteryIdle, now))

	// maintenance path: idle -> discharging -> maintenance -> idle
	mustBattery(t, b.SetState(BatteryDischarging, now))
	mustBattery(t, b.SetState(BatteryMaintenance, now))
	mustBattery(t, b.SetState(BatteryIdle, now))

	// inspection path
	mustBattery(t, b.SetState(BatteryInspection, now))
	mustBattery(t, b.SetState(BatteryIdle, now))
}

func TestBatteryInvalidTransitionRejected(t *testing.T) {
	now := time.Now()
	b := &BatteryCompartment{ID: "b1", State: BatteryMaintenance}
	// cannot jump from maintenance straight to grid support
	if err := b.SetState(BatteryGridSupport, now); err == nil {
		t.Fatal("expected error transitioning maintenance -> grid_support")
	}
}

func TestBatteryAvailableForBlackStart(t *testing.T) {
	cases := []struct {
		name string
		b    BatteryCompartment
		want bool
	}{
		{"idle charged", BatteryCompartment{State: BatteryIdle, SOC: 0.8}, true},
		{"low soc", BatteryCompartment{State: BatteryIdle, SOC: 0.1}, false},
		{"derated", BatteryCompartment{State: BatteryIdle, SOC: 0.9, Derated: true}, false},
		{"busy", BatteryCompartment{State: BatteryInspection, SOC: 0.9}, false},
	}
	for _, c := range cases {
		if got := c.b.AvailableForBlackStart(0.2); got != c.want {
			t.Errorf("%s: want %v got %v", c.name, c.want, got)
		}
	}
}

func TestApplyTemperatureDerate(t *testing.T) {
	now := time.Now()
	b := &BatteryCompartment{ID: "b1", State: BatteryIdle, TempC: 30}

	// below threshold: no derate, no event
	if b.ApplyTemperature(40, 45, now) {
		t.Fatal("should not derate below threshold")
	}
	if b.Derated {
		t.Fatal("should not be derated at 40C")
	}
	// rising crossing: derate + event
	if !b.ApplyTemperature(50, 45, now) {
		t.Fatal("should report derate event on rising crossing")
	}
	if !b.Derated || b.TempC != 50 {
		t.Fatalf("expected derated at 50C, got derated=%v temp=%v", b.Derated, b.TempC)
	}
	// already derated: no duplicate event
	if b.ApplyTemperature(52, 45, now) {
		t.Fatal("should not re-fire event while already derated")
	}
	// falling crossing: clear derate
	if b.ApplyTemperature(40, 45, now) {
		t.Fatal("should not fire event on falling crossing")
	}
	if b.Derated {
		t.Fatal("should clear derate below threshold")
	}
}

func mustBattery(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

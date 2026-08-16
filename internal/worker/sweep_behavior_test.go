package worker

import (
	"context"
	"testing"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
)

// sweepWait is how long a test here is willing to wait for a sweep to come back.
//
// A sweep is a handful of pure comparisons over copies held in memory; it comes back in
// microseconds or it is not coming back at all. Waiting for it with a limit is what turns
// "it never returned" into a test failure that says so, instead of letting the whole test
// run hang until Go's own ten-minute timeout.
const sweepWait = 3 * time.Second

// sweepStuck remembers that a sweep has already failed to come back once, so the rest of
// the package fails straight away instead of waiting all over again. Tests in one package
// run one after another, so a plain variable is enough.
var sweepStuck bool

// swept runs a sweep on another goroutine and hands back its verdicts.
func swept(t *testing.T, what string, sweep *CompartmentSweep) []Verdict {
	t.Helper()
	if sweepStuck {
		t.Fatalf("此前已有巡检没能返回，%s 不再等待", what)
		return nil
	}
	type answer struct {
		out []Verdict
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := sweep.Run(context.Background())
		done <- answer{out: out, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("%s: 巡检报错 %v", what, got.err)
		}
		return got.out
	case <-time.After(sweepWait):
		sweepStuck = true
		t.Fatalf("%s 等了 %v 还没返回：巡检卡住了，不是慢——"+
			"每个电池舱一个 goroutine 各报一份结论，调用方先等齐再读，"+
			"所以每一份结论都必须能在无人接收时先放下", what, sweepWait)
		return nil
	}
}

// sweepOn builds a sweep over the given compartments.
func sweepOn(t *testing.T, batteries ...domain.BatteryCompartment) *CompartmentSweep {
	t.Helper()
	cfg, err := config.Default().Resolve()
	if err != nil {
		t.Fatalf("resolve config: %v", err)
	}
	duty := app.New(cfg, store.NewMemory())
	if err := duty.Bootstrap(context.Background(), batteries, nil, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	return NewCompartmentSweep(duty, Limits{
		SOCThreshold:   cfg.SOCThreshold,
		TempThresholdC: cfg.TempThresholdC,
	})
}

// healthy builds a compartment nothing is wrong with.
func healthy(id string) domain.BatteryCompartment {
	return domain.BatteryCompartment{
		ID: id, SOC: 0.80, TempC: 30, State: domain.BatteryIdle,
	}
}

// TestSweepComesBackAtAll is the plainest thing that can be asked of the sweep: run it
// once over one compartment and get an answer.
func TestSweepComesBackAtAll(t *testing.T) {
	got := swept(t, "单舱巡检", sweepOn(t, healthy("batt-1")))
	if len(got) != 1 {
		t.Fatalf("巡检返回 %d 份结论，想要 1 份", len(got))
	}
	if got[0].CompartmentID != "batt-1" || !got[0].Healthy {
		t.Errorf("结论是 %+v", got[0])
	}
}

// TestSweepOfEveryFleetSize walks the number of compartments. Every compartment adds one
// goroutine with one result to report, so the arrangement has to hold for a fleet of one
// and for a fleet of thirty-two alike.
func TestSweepOfEveryFleetSize(t *testing.T) {
	for _, n := range []int{1, 2, 3, 5, 8, 32} {
		batteries := make([]domain.BatteryCompartment, 0, n)
		for i := 0; i < n; i++ {
			batteries = append(batteries, healthy(compartmentID(i)))
		}
		got := swept(t, "巡检 "+itoa(n)+" 个舱", sweepOn(t, batteries...))
		if len(got) != n {
			t.Errorf("%d 个舱巡检返回 %d 份结论", n, len(got))
			continue
		}
		for i := 1; i < len(got); i++ {
			if got[i-1].CompartmentID >= got[i].CompartmentID {
				t.Errorf("%d 个舱的结论没有按编号排序: %s 在 %s 前面",
					n, got[i-1].CompartmentID, got[i].CompartmentID)
				break
			}
		}
	}
}

// TestSweepOneAfterAnother runs the sweep repeatedly on one fleet. A sweep that only works
// the first time is a sweep nobody can put on a timer.
func TestSweepOneAfterAnother(t *testing.T) {
	sweep := sweepOn(t, healthy("batt-1"), healthy("batt-2"), healthy("batt-3"))
	for round := 1; round <= 8; round++ {
		got := swept(t, "第 "+itoa(round)+" 轮巡检", sweep)
		if len(got) != 3 {
			t.Fatalf("第 %d 轮返回 %d 份结论，想要 3 份", round, len(got))
		}
	}
}

// TestSweepFindsWhatIsWrong states what the verdicts are for.
func TestSweepFindsWhatIsWrong(t *testing.T) {
	cold := healthy("batt-1")
	flat := healthy("batt-2")
	flat.SOC = 0.10
	hot := healthy("batt-3")
	hot.TempC = 48.5
	hot.Derated = true
	unticketed := healthy("batt-4")
	unticketed.State = domain.BatteryGridSupport
	untagged := healthy("batt-5")
	untagged.State = domain.BatteryMaintenance

	got := swept(t, "混合巡检", sweepOn(t, cold, flat, hot, unticketed, untagged))
	if len(got) != 5 {
		t.Fatalf("返回 %d 份结论，想要 5 份", len(got))
	}
	byID := map[string]Verdict{}
	for _, v := range got {
		byID[v.CompartmentID] = v
	}
	if !byID["batt-1"].Healthy {
		t.Errorf("batt-1 本该正常，结论是 %+v", byID["batt-1"])
	}
	for _, id := range []string{"batt-2", "batt-3", "batt-4", "batt-5"} {
		if byID[id].Healthy {
			t.Errorf("%s 本该查出问题，结论却是正常", id)
		}
		if len(byID[id].Faults) == 0 {
			t.Errorf("%s 判为不正常却没给出原因", id)
		}
	}
	if got := len(byID["batt-3"].Faults); got != 2 {
		t.Errorf("batt-3 既超温又已降功率，本该两条原因，得到 %d 条", got)
	}
	if n := Unhealthy(got); n != 4 {
		t.Errorf("不正常的舱数是 %d，想要 4", n)
	}
}

// TestSweepOfAnEmptyFleet is the edge: no compartments means no goroutines and an empty
// answer, not a wait.
func TestSweepOfAnEmptyFleet(t *testing.T) {
	got := swept(t, "空巡检", sweepOn(t))
	if len(got) != 0 {
		t.Errorf("空机群巡检返回了 %d 份结论", len(got))
	}
}

// TestSweepIsAReadOnlyPass checks that a sweep leaves the aggregate exactly as it found
// it, which is why every compartment can be judged at the same time in the first place.
func TestSweepIsAReadOnlyPass(t *testing.T) {
	cfg, err := config.Default().Resolve()
	if err != nil {
		t.Fatalf("resolve config: %v", err)
	}
	duty := app.New(cfg, store.NewMemory())
	batteries := []domain.BatteryCompartment{healthy("batt-1"), healthy("batt-2")}
	if err := duty.Bootstrap(context.Background(), batteries, nil, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	sweep := NewCompartmentSweep(duty, Limits{
		SOCThreshold: cfg.SOCThreshold, TempThresholdC: cfg.TempThresholdC,
	})

	before, err := duty.State(context.Background())
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	_ = swept(t, "只读巡检", sweep)
	after, err := duty.State(context.Background())
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if len(after.Batteries) != len(before.Batteries) {
		t.Fatalf("巡检后舱数从 %d 变成 %d", len(before.Batteries), len(after.Batteries))
	}
	for i := range before.Batteries {
		if before.Batteries[i] != after.Batteries[i] {
			t.Errorf("巡检改动了 %s", before.Batteries[i].ID)
		}
	}
	if len(after.Alarms) != len(before.Alarms) || len(after.Reports) != len(before.Reports) {
		t.Error("巡检往告警或报告台账里写了东西")
	}
}

// compartmentID builds a fixed-width identifier so that sorting by identifier and sorting
// by number agree.
func compartmentID(i int) string {
	return "batt-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
}

// itoa keeps the test names readable without pulling in a formatter.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	at := len(b)
	for n > 0 {
		at--
		b[at] = byte('0' + n%10)
		n /= 10
	}
	return string(b[at:])
}

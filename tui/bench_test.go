package main

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestGrade(t *testing.T) {
	cpu, fsync := gradeRules[0], gradeRules[6]
	for _, c := range []struct {
		r    gradeRule
		v    float64
		want int
	}{
		{cpu, 2000, 0}, {cpu, 1500, 0}, {cpu, 1499, 1}, {cpu, 775, 3}, {cpu, 10, 5},
		{fsync, 0.1, 0}, {fsync, 0.73, 1}, {fsync, 8, 3}, {fsync, 100, 5},
	} {
		if g := grade(c.r, c.v); g != c.want {
			t.Errorf("%s(%v) = %s, want %s", c.r.Key, c.v, gradeNames[g], gradeNames[c.want])
		}
	}
}

func TestOverall(t *testing.T) {
	steal := 0.0
	b := &BenchReport{CPU: &CPUResult{Single: 1600, Drop: 2, Steal: &steal}, Mem: &MemResult{BW: 13}}
	list, o := b.grades()
	if len(list) != 4 || o != 0 {
		t.Fatalf("got %d grades, overall %s", len(list), gradeNames[o])
	}
	if _, o := (&BenchReport{}).grades(); o != 5 {
		t.Fatalf("empty report overall %s", gradeNames[o])
	}
	// без steal (Windows, macOS) метрика просто пропускается
	b = &BenchReport{CPU: &CPUResult{Single: 600, Drop: 30}}
	if list, _ := b.grades(); len(list) != 2 {
		t.Fatalf("want 2 grades without steal, got %d", len(list))
	}
}

// Сервер считает оценки сам: пороги в worker/src/bench.ts обязаны совпадать с нашими.
func TestRulesMatchWorker(t *testing.T) {
	src, err := os.ReadFile("../worker/src/bench.ts")
	if err != nil {
		t.Skip("нет исходников воркера рядом")
	}
	re := regexp.MustCompile(`\{ key: "(\w+)", title: "([^"]+)", unit: "([^"]+)", higher: (true|false), t: \[([^\]]+)\] \}`)
	ms := re.FindAllStringSubmatch(string(src), -1)
	if len(ms) != len(gradeRules) {
		t.Fatalf("в воркере %d правил, в клиенте %d", len(ms), len(gradeRules))
	}
	for i, m := range ms {
		r := gradeRules[i]
		if m[1] != r.Key || m[2] != r.Title || m[3] != r.Unit || (m[4] == "true") != r.Higher {
			t.Errorf("правило %d: воркер %v, клиент %+v", i, m[1:5], r)
		}
		for j, x := range strings.Split(m[5], ",") {
			v, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if v != r.T[j] {
				t.Errorf("%s: порог %d воркер %v, клиент %v", r.Key, j, v, r.T[j])
			}
		}
	}
}

func TestPercentile(t *testing.T) {
	xs := []float64{5, 1, 4, 2, 3}
	if p := percentile(xs, 50); p != 3 {
		t.Errorf("median %v", p)
	}
	if p := percentile(xs, 10); math.Abs(p-1.4) > 1e-9 {
		t.Errorf("p10 %v", p)
	}
	if xs[0] != 5 {
		t.Error("percentile отсортировал вход")
	}
	if percentile(nil, 50) != 0 {
		t.Error("nil")
	}
}

func TestStealPct(t *testing.T) {
	a, b := cpuStat{total: 1000, steal: 10}, cpuStat{total: 1200, steal: 20}
	if s := stealPct(a, b); s != 5 {
		t.Errorf("steal %v", s)
	}
	if stealPct(a, a) != 0 {
		t.Error("пустой интервал")
	}
}

func TestPlural(t *testing.T) {
	for n, want := range map[int]string{1: "1 база", 2: "2 базы", 5: "5 баз", 11: "11 баз", 21: "21 база", 112: "112 баз", 104: "104 базы"} {
		if got := plural(n, "база", "базы", "баз"); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}

func TestConsensus(t *testing.T) {
	r := &IPResult{Geo: []GeoDB{{"a", "NL"}, {"b", "DE"}, {"c", "NL"}, {"d", ""}, {"e", "DE"}, {"f", "NL"}}}
	if cc, n, total := r.consensus(); cc != "NL" || n != 3 || total != 5 {
		t.Errorf("%s %d/%d", cc, n, total)
	}
	// ничья: по алфавиту, как и на сервере
	r = &IPResult{Geo: []GeoDB{{"a", "NL"}, {"b", "DE"}}}
	if cc, _, _ := r.consensus(); cc != "DE" {
		t.Errorf("tie → %s", cc)
	}
}

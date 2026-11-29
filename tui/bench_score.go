package main

// Оценки. Те же пороги живут в worker/src/bench.ts: сервер клиенту не верит и считает сам,
// а здесь они нужны, чтобы показать карточку до публикации и без сети.

type gradeRule struct {
	Key    string
	Title  string
	Unit   string
	Higher bool
	T      [5]float64 // границы A+, A, B, C, D
}

var gradeRules = []gradeRule{
	{"cpu1", "CPU, один поток", "очк.", true, [5]float64{1500, 1100, 800, 550, 350}},
	{"steal", "Steal под нагрузкой", "%", false, [5]float64{0.5, 2, 5, 10, 20}},
	{"drop", "Стабильность CPU", "% просадки", false, [5]float64{3, 7, 15, 25, 40}},
	{"mem", "Память", "ГБ/с", true, [5]float64{12, 8, 5, 3, 1.5}},
	{"seqw", "Диск, запись", "МБ/с", true, [5]float64{1500, 800, 400, 200, 80}},
	{"iops", "Диск, 4К IOPS", "IOPS", true, [5]float64{100000, 40000, 15000, 5000, 1000}},
	{"fsync", "fsync", "мс", false, [5]float64{0.3, 1, 3, 8, 20}},
	{"down", "Сеть, загрузка", "Мбит/с", true, [5]float64{2000, 900, 400, 150, 50}},
}

var gradeNames = [6]string{"A+", "A", "B", "C", "D", "E"}
var gradePoints = [6]float64{100, 85, 70, 55, 40, 20}

func grade(r gradeRule, v float64) int {
	for i, t := range r.T {
		if (r.Higher && v >= t) || (!r.Higher && v <= t) {
			return i
		}
	}
	return 5
}

// metrics достаёт из отчёта значения для оценок; отсутствующие тесты пропускаются
func (b *BenchReport) metrics() map[string]float64 {
	m := map[string]float64{}
	if c := b.CPU; c != nil {
		m["cpu1"] = c.Single
		m["drop"] = c.Drop
		if c.Steal != nil {
			m["steal"] = *c.Steal
		}
	}
	if b.Mem != nil {
		m["mem"] = b.Mem.BW
	}
	if d := b.Disk; d != nil {
		m["seqw"] = d.SeqW
		m["iops"] = d.RandR
		m["fsync"] = d.Fsync
	}
	if n := b.Net; n != nil && n.Down > 0 {
		m["down"] = n.Down
	}
	return m
}

type scored struct {
	Rule  gradeRule
	Value float64
	Grade int
}

func (b *BenchReport) grades() (list []scored, overall int) {
	m := b.metrics()
	sum := 0.0
	for _, r := range gradeRules {
		v, ok := m[r.Key]
		if !ok {
			continue
		}
		g := grade(r, v)
		list = append(list, scored{r, v, g})
		sum += gradePoints[g]
	}
	if len(list) == 0 {
		return nil, 5
	}
	avg := sum / float64(len(list))
	for i, p := range gradePoints {
		if avg >= p-7.5 {
			return list, i
		}
	}
	return list, 5
}

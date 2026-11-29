package main

// hostpink bench: замер сервера (CPU и steal, стабильность под нагрузкой, память, диск, сеть)
// и публичный отчёт на host.pink/b/<id>. На сервер уходят только цифры замеров и железо:
// ни IP, ни hostname, ни пути. Провайдера (ASN) и страну host.pink берёт сам из запроса.

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type BenchReport struct {
	V      int         `json:"v"`
	Client string      `json:"client"`
	Quick  bool        `json:"quick"`
	Took   float64     `json:"took"`
	Sys    SysInfo     `json:"sys"`
	CPU    *CPUResult  `json:"cpu,omitempty"`
	Mem    *MemResult  `json:"mem,omitempty"`
	Disk   *DiskResult `json:"disk,omitempty"`
	Net    *NetResult  `json:"net,omitempty"`
	IP     *IPResult   `json:"ip,omitempty"`
}

type CPUResult struct {
	Single    float64   `json:"single"`     // очки на одном потоке
	Multi     float64   `json:"multi"`      // очки на всех потоках
	Threads   int       `json:"threads"`    //
	Scale     float64   `json:"scale"`      // multi / (single × threads), 1.0 — идеально
	ShaMBs    float64   `json:"sha_mbs"`    // SHA-256 на одном потоке, МБ/с
	Steal     *float64  `json:"steal"`      // steal под нагрузкой, %; nil — не Linux
	StealMax  *float64  `json:"steal_max"`  // худшая секунда
	Timeline  []float64 `json:"timeline"`   // пропускная способность всех потоков по 0.5 с, % от медианы
	StealLine []float64 `json:"steal_line"` // steal по секундам, %
	Drop      float64   `json:"drop"`       // 1 − p10/медиана, %: насколько проседают худшие моменты
	Throttle  float64   `json:"throttle"`   // конец прогона против начала, %: burst-лимиты, троттлинг
}

type MemResult struct {
	BW  float64 `json:"bw_gbs"` // копирование, ГБ/с
	Lat float64 `json:"lat_ns"` // случайный доступ, нс
}

// ---------- CPU ----------

// Единица работы: SHA-256 над 64 КБ, deflate 16 КБ текста, сортировка 4096 чисел.
// Смесь, чтобы ни SHA-NI, ни AVX в одиночку не решали исход. Одна единица ≈ 1 мс.
type cpuWorker struct {
	buf  []byte
	txt  []byte
	ints []uint32
	tmp  []uint32
	zw   *flate.Writer
	out  bytes.Buffer
}

func newCPUWorker(seed uint64) *cpuWorker {
	r := rand.New(rand.NewPCG(seed, 7))
	w := &cpuWorker{buf: make([]byte, 64<<10), ints: make([]uint32, 4096), tmp: make([]uint32, 4096)}
	for i := range w.buf {
		w.buf[i] = byte(r.Uint32())
	}
	words := []string{"сервер ", "steal ", "vps ", "диск ", "сеть ", "host.pink ", "ядро ", "латенси ", "\n"}
	for len(w.txt) < 16<<10 {
		w.txt = append(w.txt, words[r.IntN(len(words))]...)
	}
	w.txt = w.txt[:16<<10]
	for i := range w.ints {
		w.ints[i] = r.Uint32()
	}
	w.zw, _ = flate.NewWriter(&w.out, 6)
	return w
}

var sink atomic.Uint64

func (w *cpuWorker) unit() {
	s := sha256.Sum256(w.buf)
	w.out.Reset()
	w.zw.Reset(&w.out)
	w.zw.Write(w.txt)
	w.zw.Close()
	copy(w.tmp, w.ints)
	slices.Sort(w.tmp)
	sink.Add(binary.LittleEndian.Uint64(s[:]) + uint64(w.out.Len()) + uint64(w.tmp[17]))
}

// Калибровка: 1000 очков на поток ≈ одно ядро AMD EPYC Milan/Intel Ice Lake на 3 ГГц.
const cpuUnitsPerPoint = 0.45

type cpuRun struct {
	units    float64   // единиц в секунду, итог
	timeline []float64 // единиц в секунду по 0.5 с
	steal    []float64 // steal по секундам
}

// runCPU гоняет n потоков d секунд; tick вызывается раз в 0.5 с с долей прогресса и текущим темпом.
func runCPU(n int, d time.Duration, tick func(frac, rate float64)) cpuRun {
	var done atomic.Bool
	var total atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			runtime.LockOSThread()
			w := newCPUWorker(uint64(i + 1))
			for !done.Load() {
				w.unit()
				total.Add(1)
			}
		}(i)
	}
	var res cpuRun
	start := time.Now()
	last, lastT := int64(0), start
	st0, stOK := readCPUStat()
	half := 0
	for t := range time.Tick(500 * time.Millisecond) {
		cur := total.Load()
		rate := float64(cur-last) / t.Sub(lastT).Seconds()
		last, lastT = cur, t
		res.timeline = append(res.timeline, rate)
		if half++; half%2 == 0 && stOK {
			if st1, ok := readCPUStat(); ok {
				res.steal = append(res.steal, stealPct(st0, st1))
				st0 = st1
			}
		}
		el := t.Sub(start)
		if tick != nil {
			tick(min(1, el.Seconds()/d.Seconds()), rate)
		}
		if el >= d {
			break
		}
	}
	done.Store(true)
	wg.Wait()
	// первая половина секунды — разгон частоты и планировщика, в итог не берём
	tl := res.timeline
	if len(tl) > 2 {
		tl = tl[1:]
	}
	res.units = mean(tl)
	return res
}

func shaSpeed(d time.Duration) float64 {
	buf := make([]byte, 1<<20)
	start := time.Now()
	n := 0
	for time.Since(start) < d {
		s := sha256.Sum256(buf)
		buf[0] = s[0]
		n++
	}
	return float64(n) / time.Since(start).Seconds()
}

func benchCPU(quick bool, tick func(stage string, frac, live float64)) *CPUResult {
	threads := runtime.NumCPU()
	d1, dn := 5*time.Second, 20*time.Second
	if quick {
		d1, dn = 3*time.Second, 8*time.Second
	}
	r := &CPUResult{Threads: threads}
	s := runCPU(1, d1, func(f, rate float64) { tick("cpu1", f, rate/cpuUnitsPerPoint) })
	r.Single = round1(s.units / cpuUnitsPerPoint)
	r.ShaMBs = round1(shaSpeed(time.Second))
	m := runCPU(threads, dn, func(f, rate float64) { tick("cpun", f, rate/cpuUnitsPerPoint) })
	r.Multi = round1(m.units / cpuUnitsPerPoint)
	if r.Single > 0 {
		r.Scale = round3(r.Multi / (r.Single * float64(threads)))
	}
	tl := m.timeline
	if len(tl) > 2 {
		tl = tl[1:]
	}
	med := median(tl)
	for _, x := range tl {
		r.Timeline = append(r.Timeline, round1(100*x/med))
	}
	if med > 0 {
		r.Drop = round1(100 * (1 - percentile(tl, 10)/med))
		q := max(1, len(tl)/4)
		head, tail := mean(tl[:q]), mean(tl[len(tl)-q:])
		if head > 0 {
			r.Throttle = round1(100 * (1 - tail/head))
		}
	}
	if len(m.steal) > 0 {
		all := append(append([]float64{}, s.steal...), m.steal...)
		for _, x := range m.steal {
			r.StealLine = append(r.StealLine, round2(x))
		}
		st, mx := round2(mean(all)), round2(slices.Max(all))
		r.Steal, r.StealMax = &st, &mx
	}
	return r
}

// ---------- память ----------

func benchMem(ramMB int, tick func(frac float64)) *MemResult {
	sz := 32 << 20
	n := 16 << 20 // 64 МБ индексов для pointer chase
	if ramMB > 0 && ramMB < 1024 {
		sz, n = 8<<20, 4<<20
	}
	src, dst := make([]byte, sz), make([]byte, sz)
	for i := range src {
		src[i] = byte(i)
	}
	copy(dst, src) // прогрев: страницы реально выделены
	start := time.Now()
	var copied float64
	for time.Since(start) < 1500*time.Millisecond {
		copy(dst, src)
		copied += float64(sz)
		tick(time.Since(start).Seconds() / 1.5 * 0.5)
	}
	bw := copied / time.Since(start).Seconds() / 1e9
	src, dst = nil, nil

	// цикл Саттоло: одна большая петля, предсказать следующий адрес нельзя
	next := make([]uint32, n)
	for i := range next {
		next[i] = uint32(i)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for i := n - 1; i > 0; i-- {
		j := r.IntN(i)
		next[i], next[j] = next[j], next[i]
	}
	tick(0.6)
	const hops = 8_000_000
	p := uint32(0)
	start = time.Now()
	for i := 0; i < hops; i++ {
		p = next[p]
		if i&(1<<20-1) == 0 {
			tick(0.6 + 0.4*float64(i)/hops)
		}
	}
	lat := float64(time.Since(start).Nanoseconds()) / hops
	sink.Add(uint64(p))
	return &MemResult{BW: round2(bw), Lat: round1(lat)}
}

// ---------- статистика ----------

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64{}, xs...)
	sort.Float64s(s)
	k := p / 100 * float64(len(s)-1)
	lo := int(math.Floor(k))
	hi := min(lo+1, len(s)-1)
	return s[lo] + (s[hi]-s[lo])*(k-float64(lo))
}

func median(xs []float64) float64 { return percentile(xs, 50) }

func round1(x float64) float64 { return math.Round(x*10) / 10 }
func round2(x float64) float64 { return math.Round(x*100) / 100 }
func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

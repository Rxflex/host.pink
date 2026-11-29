package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const benchHelp = `hostpink bench — замер сервера и публичный отчёт на host.pink

  hostpink bench               полный прогон, ~2 минуты, в конце спросит про публикацию
  hostpink bench --quick       быстрый, ~50 секунд
  hostpink bench rm <id>       удалить свой опубликованный отчёт

  --no-disk / --no-net         пропустить диск или сеть
  --dir <путь>                 где мерить диск (по умолчанию текущая папка; tmpfs мерить бессмысленно)
  --yes                        опубликовать без вопроса
  --no-upload                  не публиковать
  --json                       вывести отчёт JSON в stdout
  --plain                      без интерфейса, построчно (так же, если вывод не в терминал)

Что уходит на host.pink: модель CPU, объём RAM и диска, ОС, тип виртуализации и цифры
замеров. IP, hostname, пути и имя пользователя не отправляются. Провайдера (ASN) и страну
host.pink видит по самому запросу, их и покажет в отчёте.
`

type benchOpts struct {
	quick, noDisk, noNet, yes, noUpload, json, plain bool
	dir                                              string
}

type benchStage struct {
	id, title, unit string
}

var benchStages = []benchStage{
	{"sys", "Система", ""},
	{"cpu1", "CPU, один поток", "очк."},
	{"cpun", "CPU, все потоки + steal", "очк."},
	{"mem", "Память", ""},
	{"seq", "Диск, последовательно", "МБ/с"},
	{"rand", "Диск, случайный 4К", "IOPS"},
	{"fsync", "Диск, fsync", "мс"},
	{"ping", "Пинг по миру", ""},
	{"down", "Сеть, загрузка", "Мбит/с"},
	{"up", "Сеть, отдача", "Мбит/с"},
	{"geo", "IP: GeoIP-базы", ""},
	{"svc", "Доступность сервисов", ""},
}

const (
	evStart = iota
	evTick
	evDone
	evSkip
	evFinish
)

type benchEv struct {
	kind       int
	id         string
	frac, live float64
	text       string
	err        error
	rep        *BenchReport
}

func benchCmd(args []string) error {
	var o benchOpts
	o.dir = "."
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--quick", "-q":
			o.quick = true
		case "--no-disk":
			o.noDisk = true
		case "--no-net":
			o.noNet = true
		case "--yes", "-y":
			o.yes = true
		case "--no-upload":
			o.noUpload = true
		case "--json":
			o.json, o.plain = true, true
		case "--plain":
			o.plain = true
		case "--dir":
			if i+1 >= len(args) {
				return errors.New("--dir без пути")
			}
			i++
			o.dir = args[i]
		case "rm", "delete":
			if i+1 >= len(args) {
				return errors.New("hostpink bench rm <id>")
			}
			return benchDelete(args[i+1])
		case "help", "-h", "--help":
			fmt.Print(benchHelp)
			return nil
		default:
			return fmt.Errorf("не знаю флаг %s\n\n%s", a, benchHelp)
		}
	}
	if st, err := os.Stat(o.dir); err != nil || !st.IsDir() {
		return fmt.Errorf("папки %s нет", o.dir)
	}
	if !o.plain && !isTTY(os.Stdout) {
		o.plain = true
	}
	if o.plain {
		return benchPlain(o)
	}
	m := &benchModel{o: o, ch: make(chan benchEv, 64), state: map[string]*stageState{}, start: time.Now()}
	for _, s := range benchStages {
		m.state[s.id] = &stageState{}
	}
	if o.noDisk {
		for _, id := range []string{"seq", "rand", "fsync"} {
			m.state[id].skip = true
		}
	}
	if o.noNet {
		for _, id := range []string{"ping", "down", "up", "geo", "svc"} {
			m.state[id].skip = true
		}
	}
	p := tea.NewProgram(m)
	_, err := p.Run()
	return err
}

func isTTY(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// ---------- прогон ----------

func runBench(o benchOpts, emit func(benchEv)) *BenchReport {
	rep := &BenchReport{V: 1, Client: userAgent(), Quick: o.quick}
	t0 := time.Now()
	cur := ""
	phase := func(id string) {
		if id == cur {
			return
		}
		if cur != "" {
			emit(benchEv{kind: evDone, id: cur})
		}
		cur = id
		emit(benchEv{kind: evStart, id: id})
	}
	var mu sync.Mutex // пинг шлёт прогресс из нескольких горутин
	tick := func(id string, f, live float64) {
		mu.Lock()
		defer mu.Unlock()
		phase(id)
		emit(benchEv{kind: evTick, id: id, frac: f, live: live})
	}
	finish := func() {
		if cur != "" {
			emit(benchEv{kind: evDone, id: cur})
		}
		cur = ""
	}
	sum := func(id, text string) { emit(benchEv{kind: evDone, id: id, text: text}) }
	fail := func(ids []string, err error) {
		for _, id := range ids {
			emit(benchEv{kind: evDone, id: id, err: err})
		}
	}

	phase("sys")
	rep.Sys = sysInfo(o.dir)
	finish()
	s := rep.Sys
	sum("sys", strings.Join(nonEmpty(shortCPU(s.CPU), plural(s.Threads, "поток", "потока", "потоков"), virtName(s.Virt), memStr(s.RAMMB)), " · "))

	rep.CPU = benchCPU(o.quick, tick)
	finish()
	sum("cpu1", fmt.Sprintf("%.0f очк.", rep.CPU.Single))
	st := "steal —"
	if rep.CPU.Steal != nil {
		st = fmt.Sprintf("steal %.1f%%", *rep.CPU.Steal)
	}
	sum("cpun", fmt.Sprintf("%.0f очк. · ×%.1f · %s", rep.CPU.Multi, rep.CPU.Multi/max(1, rep.CPU.Single), st))

	rep.Mem = benchMem(rep.Sys.RAMMB, func(f float64) { tick("mem", f, 0) })
	finish()
	sum("mem", fmt.Sprintf("%.1f ГБ/с · %.0f нс", rep.Mem.BW, rep.Mem.Lat))

	if !o.noDisk {
		d, err := benchDisk(o.dir, o.quick, tick)
		finish()
		if err != nil {
			fail([]string{"seq", "rand", "fsync"}, err)
		} else {
			rep.Disk = d
			note := ""
			if !d.Direct {
				note = " · через кэш"
			}
			sum("seq", fmt.Sprintf("запись %s · чтение %s%s", mbs(d.SeqW), mbs(d.SeqR), note))
			sum("rand", fmt.Sprintf("%s чтение · %s запись", kiops(d.RandR), kiops(d.RandW)))
			sum("fsync", fmt.Sprintf("%.2f мс · p99 %.1f мс", d.Fsync, d.FsyncP99))
		}
	}
	if !o.noNet {
		rep.Net = benchNet(o.quick, tick)
		finish()
		n := rep.Net
		best := PingResult{MS: math.Inf(1)}
		for _, p := range n.Ping {
			if p.Loss < 5 && p.ID != "cf" && p.ID != "ggl" && p.MS < best.MS {
				best = p
			}
		}
		pt := "нет ответа"
		if !math.IsInf(best.MS, 1) {
			pt = fmt.Sprintf("ближе всего %s, %.0f мс", pingName(best.ID), best.MS)
		}
		v6 := "IPv6 нет"
		if n.IPv6 {
			v6 = "IPv6 есть"
		}
		sum("ping", pt+" · "+v6)
		if n.Down > 0 {
			sum("down", fmt.Sprintf("%s · до Cloudflare %s", mbit(n.Down), n.Colo))
		} else {
			fail([]string{"down"}, errors.New("speed.cloudflare.com не отдал данные"))
		}
		if n.Up > 0 {
			sum("up", mbit(n.Up))
		} else {
			fail([]string{"up"}, errors.New("speed.cloudflare.com не принял данные"))
		}
	}
	if !o.noNet {
		rep.IP = benchIP(tick)
		finish()
		c, n, t := rep.IP.consensus()
		txt := "базы не ответили"
		if t > 0 {
			txt = fmt.Sprintf("%s по %d из %d баз", c, n, t)
		}
		if tp := ipTypeName(rep.IP.Type); tp != "" {
			txt += " · " + tp
		}
		sum("geo", txt)
		okN, all := 0, 0
		var blocked []string
		for _, s := range rep.IP.Svc {
			if s.State == "na" {
				continue
			}
			all++
			if s.State == "ok" {
				okN++
			} else if s.State == "bad" {
				blocked = append(blocked, svcName(s.ID))
			}
		}
		txt = fmt.Sprintf("открыто %d из %d", okN, all)
		if len(blocked) > 0 {
			if len(blocked) > 3 {
				blocked = append(blocked[:3], "…")
			}
			txt += " · нет: " + strings.Join(blocked, ", ")
		}
		sum("svc", txt)
	}
	rep.Took = round1(time.Since(t0).Seconds())
	emit(benchEv{kind: evFinish, rep: rep})
	return rep
}

func nonEmpty(xs ...string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func shortCPU(s string) string {
	for _, junk := range []string{"(R)", "(TM)", "(tm)", " CPU", " Processor", " 64-Core", " 32-Core", " 16-Core", " 8-Core"} {
		s = strings.ReplaceAll(s, junk, "")
	}
	if i := strings.Index(s, " @"); i > 0 {
		s = s[:i]
	}
	return strings.Join(strings.Fields(s), " ")
}

func virtName(v string) string {
	switch v {
	case "", "none":
		return "железо"
	case "kvm", "qemu":
		return "KVM"
	case "microsoft":
		return "Hyper-V"
	case "openvz", "lxc", "docker":
		return v + " (контейнер)"
	}
	return v
}

func memStr(mb int) string {
	if mb == 0 {
		return ""
	}
	return fmt.Sprintf("%.1f ГБ RAM", float64(mb)/1024)
}

func mbs(x float64) string {
	if x >= 1000 {
		return fmt.Sprintf("%.2f ГБ/с", x/1000)
	}
	return fmt.Sprintf("%.0f МБ/с", x)
}

func kiops(x float64) string {
	if x >= 1000 {
		return fmt.Sprintf("%.1fk", x/1000)
	}
	return fmt.Sprintf("%.0f", x)
}

func mbit(x float64) string {
	if x >= 1000 {
		return fmt.Sprintf("%.2f Гбит/с", x/1000)
	}
	return fmt.Sprintf("%.0f Мбит/с", x)
}

// ---------- публикация ----------

type benchPub struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Token string `json:"token"`
	Error string `json:"error"`
}

func benchUpload(rep *BenchReport) (benchPub, error) {
	var out benchPub
	body, _ := json.Marshal(rep)
	req, _ := http.NewRequest("POST", site+"/bench", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("host.pink ответил %s", resp.Status)
	}
	if resp.StatusCode != 200 || out.ID == "" {
		if out.Error == "" {
			out.Error = resp.Status
		}
		return out, errors.New(out.Error)
	}
	saveBenchToken(out)
	return out, nil
}

func benchTokensPath() string { return filepath.Join(configDir(), "bench.json") }

func saveBenchToken(p benchPub) {
	m := map[string]string{}
	if b, err := os.ReadFile(benchTokensPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	m[p.ID] = p.Token
	b, _ := json.MarshalIndent(m, "", " ")
	os.MkdirAll(configDir(), 0o700)
	os.WriteFile(benchTokensPath(), b, 0o600)
}

func benchDelete(id string) error {
	id = strings.TrimSuffix(id[strings.LastIndex(id, "/")+1:], "/")
	m := map[string]string{}
	if b, err := os.ReadFile(benchTokensPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	tok := m[id]
	if tok == "" {
		return fmt.Errorf("токена для %s нет в %s: удалить можно только с машины, откуда публиковал", id, benchTokensPath())
	}
	req, _ := http.NewRequest("POST", site+"/b/"+id+"/delete", nil)
	req.Header.Set("X-Bench-Token", tok)
	req.Header.Set("User-Agent", userAgent())
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("host.pink: %s %s", resp.Status, strings.TrimSpace(string(b)))
	}
	delete(m, id)
	b, _ := json.MarshalIndent(m, "", " ")
	os.WriteFile(benchTokensPath(), b, 0o600)
	fmt.Println("✓ отчёт", id, "удалён")
	return nil
}

// ---------- построчный режим ----------

func benchPlain(o benchOpts) error {
	log := os.Stderr
	if !o.json {
		log = os.Stdout
	}
	title := map[string]string{}
	for _, s := range benchStages {
		title[s.id] = s.title
	}
	fmt.Fprintln(log, "hostpink bench: замер сервера, не трогай его пару минут")
	rep := runBench(o, func(e benchEv) {
		switch {
		case e.kind == evDone && e.err != nil:
			fmt.Fprintf(log, "  ✗ %-26s %v\n", title[e.id], e.err)
		case e.kind == evDone && e.text != "":
			fmt.Fprintf(log, "  ✓ %-26s %s\n", title[e.id], e.text)
		}
	})
	list, overall := rep.grades()
	fmt.Fprintln(log)
	for _, g := range list {
		fmt.Fprintf(log, "  %-3s %-22s %s %s\n", gradeNames[g.Grade], g.Rule.Title, fmtVal(g.Value), g.Rule.Unit)
	}
	fmt.Fprintf(log, "\n  Итог: %s\n", gradeNames[overall])
	for _, v := range rep.verdicts() {
		fmt.Fprintln(log, "  ·", v)
	}
	fmt.Fprintln(log)
	if o.json {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
	}
	if o.noUpload {
		return nil
	}
	if !o.yes {
		if !isTTY(os.Stdin) {
			fmt.Fprintln(log, "Опубликовать: запусти с --yes")
			return nil
		}
		fmt.Fprint(log, "Опубликовать отчёт на host.pink? IP и hostname не уходят. [y/N] ")
		ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "д" && a != "yes" && a != "да" {
			return nil
		}
	}
	p, err := benchUpload(rep)
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "\n  %s\n\n  удалить: hostpink bench rm %s\n", p.URL, p.ID)
	return nil
}

func fmtVal(v float64) string {
	switch {
	case v >= 10000:
		return fmt.Sprintf("%.0f", v)
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 10:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// verdicts: короткие выводы человеческим языком. Сервер пишет свои по тем же правилам.
func (b *BenchReport) verdicts() []string {
	var v []string
	if c := b.CPU; c != nil {
		if c.Steal != nil {
			switch s := *c.Steal; {
			case s >= 5:
				v = append(v, fmt.Sprintf("Соседи шумят: steal %.1f%%. Ядро продали не тебе одному.", s))
			case s <= 0.5:
				v = append(v, "Steal почти ноль: процессор честно твой.")
			}
		}
		if c.Throttle >= 15 {
			v = append(v, fmt.Sprintf("К концу нагрузки CPU просел на %.0f%%: похоже на burst-лимит или троттлинг.", c.Throttle))
		}
		if c.Threads > 1 && c.Scale > 0 && c.Scale < 0.6 && b.Sys.Virt != "none" && b.Sys.Virt != "" {
			v = append(v, fmt.Sprintf("Потоки складываются только на %.0f%%: vCPU, похоже, гипертреды одного ядра.", c.Scale*100))
		}
	}
	if d := b.Disk; d != nil {
		if !d.Direct {
			v = append(v, "Диск мерили через кэш: ФС не умеет O_DIRECT, цифры завышены.")
		}
		if d.Fsync >= 8 {
			v = append(v, fmt.Sprintf("fsync %.0f мс: базе данных тут будет грустно.", d.Fsync))
		}
	}
	if ip := b.IP; ip != nil {
		if c, n, t := ip.consensus(); t >= 3 && n*10 < t*7 {
			v = append(v, fmt.Sprintf("GeoIP-базы спорят о стране: %s только у %d из %d.", c, n, t))
		}
		if ip.Type == "hosting" {
			v = append(v, "Базы видят IP как хостинговый: часть сервисов будет капризничать.")
		}
		if !ip.Port25 {
			v = append(v, "Исходящий 25-й порт закрыт: свою почту отсюда не отправить.")
		}
	}
	if n := b.Net; n != nil && !n.IPv6 {
		v = append(v, "IPv6 нет.")
	}
	return v
}

// ---------- TUI ----------

type stageState struct {
	run, done, skip bool
	err             error
	frac, live      float64
	hist            []float64
	text            string
	started         time.Time
	took            time.Duration
}

type benchModel struct {
	o       benchOpts
	ch      chan benchEv
	state   map[string]*stageState
	cur     string
	rep     *BenchReport
	start   time.Time
	end     time.Time
	w, h    int
	frame   int
	pub     *benchPub
	pubErr  error
	busy    bool
	saved   string
	confirm bool
}

type benchFrame struct{}
type benchPubMsg struct {
	p   benchPub
	err error
}

func (m *benchModel) wait() tea.Cmd {
	return func() tea.Msg { return <-m.ch }
}

func (m *benchModel) Init() tea.Cmd {
	go runBench(m.o, func(e benchEv) { m.ch <- e })
	return tea.Batch(m.wait(), tea.Tick(time.Second/12, func(time.Time) tea.Msg { return benchFrame{} }))
}

func (m *benchModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case benchFrame:
		m.frame++
		return m, tea.Tick(time.Second/12, func(time.Time) tea.Msg { return benchFrame{} })
	case benchEv:
		m.apply(msg)
		if msg.kind == evFinish {
			m.rep, m.end = msg.rep, time.Now()
			if m.o.yes && !m.o.noUpload {
				return m, m.publish()
			}
			return m, nil
		}
		return m, m.wait()
	case benchPubMsg:
		m.busy = false
		if msg.err != nil {
			m.pubErr = msg.err
			return m, nil
		}
		m.pub = &msg.p
		return m, tea.SetClipboard(msg.p.URL)
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "q", "esc":
			if m.rep != nil || m.confirm {
				return m, tea.Quit
			}
			m.confirm = true // прервать замер — по второму нажатию
		case "enter", "p":
			if m.rep != nil && m.pub == nil && !m.busy && !m.o.noUpload {
				return m, m.publish()
			}
		case "s":
			if m.rep != nil {
				p := fmt.Sprintf("hostpink-bench-%s.json", m.end.Format("20060102-150405"))
				b, _ := json.MarshalIndent(m.rep, "", "  ")
				if err := os.WriteFile(p, b, 0o644); err == nil {
					m.saved = p
				}
			}
		}
	}
	return m, nil
}

func (m *benchModel) publish() tea.Cmd {
	m.busy, m.pubErr = true, nil
	rep := m.rep
	return func() tea.Msg {
		p, err := benchUpload(rep)
		return benchPubMsg{p, err}
	}
}

func (m *benchModel) apply(e benchEv) {
	s := m.state[e.id]
	if s == nil {
		return
	}
	switch e.kind {
	case evStart:
		s.run, s.started, m.cur = true, time.Now(), e.id
	case evTick:
		s.frac, s.live = e.frac, e.live
		if e.live > 0 {
			s.hist = append(s.hist, e.live)
		}
	case evDone:
		if s.run && !s.done {
			s.took = time.Since(s.started)
		}
		s.run, s.done, s.frac = false, true, 1
		if e.err != nil {
			s.err = e.err
		}
		if e.text != "" {
			s.text = e.text
		}
	}
}

func gradeColor(g int) color.Color {
	switch {
	case g <= 1:
		return cOK
	case g == 2:
		return cPink
	case g == 3:
		return cWarn
	}
	return cBad
}

// spark рисует столбики высотой h строк по последним w значениям
func spark(vals []float64, w, h int, c color.Color) string {
	if w < 4 || h < 1 {
		return ""
	}
	if len(vals) > w {
		vals = vals[len(vals)-w:]
	}
	top := 0.0
	for _, v := range vals {
		top = max(top, v)
	}
	if top <= 0 {
		top = 1
	}
	bars := []rune(" ▁▂▃▄▅▆▇█")
	rows := make([]strings.Builder, h)
	for _, v := range vals {
		level := v / top * float64(h*8)
		for r := 0; r < h; r++ {
			fill := level - float64((h-1-r)*8)
			i := int(math.Round(math.Max(0, math.Min(8, fill))))
			rows[r].WriteRune(bars[i])
		}
	}
	st := lipgloss.NewStyle().Foreground(c)
	out := make([]string, h)
	for r := range rows {
		out[r] = st.Render(rows[r].String())
	}
	return strings.Join(out, "\n")
}

func bar(frac float64, w int, phase int) string {
	if w < 3 {
		return ""
	}
	n := int(frac * float64(w))
	var b strings.Builder
	for i := 0; i < w; i++ {
		if i < n {
			b.WriteString(lipgloss.NewStyle().Foreground(waveColor(phase + i*2)).Render("━"))
		} else {
			b.WriteString(sDim.Render("─"))
		}
	}
	return b.String()
}

func (m *benchModel) View() tea.View {
	w := max(60, min(m.w, 118))
	if m.w == 0 {
		w = 100
	}
	el := time.Since(m.start)
	if !m.end.IsZero() {
		el = m.end.Sub(m.start)
	}
	head := lipgloss.JoinHorizontal(lipgloss.Top, logo(m.frame, -1), "   ",
		sBold.Render("bench")+"\n"+sDim.Render("сервер под микроскопом")+"\n"+sDim.Render(fmt.Sprintf("%s · %s", fmtDur(el), version)))

	leftW := w * 52 / 100
	rightW := w - leftW - 1
	var lines []string
	for _, st := range benchStages {
		s := m.state[st.id]
		icon, txt := sDim.Render("·"), sDim.Render("ждёт")
		switch {
		case s.skip:
			icon, txt = sDim.Render("–"), sDim.Render("пропущен")
		case s.err != nil:
			icon, txt = sBad.Render("✗"), sBad.Render(s.err.Error())
		case s.done:
			icon, txt = sOK.Render("✓"), s.text
		case s.run:
			icon = sPink.Render(spinFrames[m.frame%len(spinFrames)])
			txt = bar(s.frac, max(6, leftW-34), m.frame)
		}
		lines = append(lines, fmt.Sprintf("%s %-24s %s", icon, st.title, txt))
	}
	left := box("Тесты", strings.Join(lines, "\n"), leftW, len(benchStages)+2, m.rep == nil)

	var right string
	if m.rep == nil {
		right = m.liveView(rightW)
	} else {
		right = m.resultView(rightW)
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)

	foot := ""
	switch {
	case m.pub != nil:
		foot = m.pubView(w)
	case m.busy:
		foot = sPink.Render(spinFrames[m.frame%len(spinFrames)]) + " публикую на host.pink…"
	case m.rep != nil:
		var parts []string
		if m.pubErr != nil {
			parts = append(parts, sBad.Render("✗ "+m.pubErr.Error()))
		}
		if m.saved != "" {
			parts = append(parts, sOK.Render("✓ сохранено в "+m.saved))
		}
		k := []string{"s", "сохранить JSON", "q", "выйти"}
		if !m.o.noUpload {
			k = append([]string{"enter", "опубликовать на host.pink"}, k...)
			parts = append(parts, sDim.Render("Уйдут железо и цифры. IP, hostname и пути не уходят; провайдера и страну host.pink определит сам."))
		}
		parts = append(parts, keys(k...))
		foot = strings.Join(parts, "\n")
	case m.confirm:
		foot = sWarn.Render("Прервать замер? q ещё раз — выйти")
	default:
		foot = sDim.Render("Не нагружай сервер, пока идёт замер: всё, что ты запустишь, попадёт в цифры.") + "\n" + keys("q", "прервать")
	}
	v := tea.NewView(head + "\n\n" + body + "\n" + foot)
	v.AltScreen = true
	return v
}

func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func (m *benchModel) liveView(w int) string {
	h := len(benchStages) + 2
	s := m.state[m.cur]
	if s == nil || m.cur == "" {
		return box("Сейчас", sDim.Render("разогреваемся…"), w, h, true)
	}
	var st benchStage
	for _, x := range benchStages {
		if x.id == m.cur {
			st = x
		}
	}
	big := ""
	if s.live > 0 {
		big = sTitle.Render(fmtVal(s.live)) + " " + sDim.Render(st.unit)
	}
	hint := map[string]string{
		"cpu1":  "SHA-256 + deflate + сортировка на одном ядре",
		"cpun":  "все ядра на 100%, следим за steal и просадками",
		"mem":   "копирование 32 МБ и случайные прыжки по памяти",
		"seq":   "блоки по 1 МБ мимо page cache",
		"rand":  "4К вразнобой: очередь 1, потом 16 потоков",
		"fsync": "запись 4К + fdatasync, как у базы данных",
		"ping":  "TCP-рукопожатие до 12 точек мира",
		"down":  "6 потоков с speed.cloudflare.com",
		"up":    "6 потоков на speed.cloudflare.com",
		"sys":   "читаем /proc",
		"geo":   "10 GeoIP-баз: где, по их мнению, стоит сервер",
		"svc":   "YouTube, Netflix, ChatGPT, Claude, Gemini, Steam, сайты РФ…",
		"":      "",
	}[m.cur]
	graph := spark(s.hist, w-4, h-6, cPink)
	body := sBold.Render(st.title) + "\n" + sDim.Render(hint) + "\n" + big + "\n\n" + graph
	return box("Сейчас", body, w, h, true)
}

func (m *benchModel) resultView(w int) string {
	list, overall := m.rep.grades()
	var lines []string
	for _, g := range list {
		c := lipgloss.NewStyle().Foreground(gradeColor(g.Grade)).Bold(true)
		lines = append(lines, fmt.Sprintf("%s %-20s %s %s", c.Render(fmt.Sprintf("%-2s", gradeNames[g.Grade])), g.Rule.Title, fmtVal(g.Value), sDim.Render(g.Rule.Unit)))
	}
	oc := lipgloss.NewStyle().Foreground(gradeColor(overall)).Bold(true)
	lines = append(lines, "", "Итог "+oc.Render(gradeNames[overall]))
	for _, v := range m.rep.verdicts() {
		lines = append(lines, sDim.Render("· "+v))
	}
	return box("Оценка", strings.Join(lines, "\n"), w, 0, true)
}

func (m *benchModel) pubView(w int) string {
	url := gradient(m.pub.URL, m.frame, 2)
	inner := sBold.Render("Отчёт опубликован") + "  " + sDim.Render("(ссылка в буфере обмена, если терминал умеет OSC 52)") + "\n\n  " + url + "\n\n" +
		sDim.Render("Удалить: hostpink bench rm "+m.pub.ID) + "\n" + keys("q", "выйти")
	return box("host.pink", inner, min(w, 100), 0, true)
}

func plural(n int, one, few, many string) string {
	w := many
	switch m10, m100 := n%10, n%100; {
	case m10 == 1 && m100 != 11:
		w = one
	case m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14):
		w = few
	}
	return fmt.Sprintf("%d %s", n, w)
}

func ipTypeName(t string) string {
	return map[string]string{"hosting": "хостинговый IP", "isp": "домашний IP", "mobile": "мобильный IP"}[t]
}

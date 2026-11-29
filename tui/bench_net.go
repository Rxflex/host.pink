package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type NetResult struct {
	Colo string       `json:"colo,omitempty"` // ближайшая площадка Cloudflare, до неё меряется скорость
	Down float64      `json:"down"`           // Мбит/с
	Up   float64      `json:"up"`             // Мбит/с
	Ping []PingResult `json:"ping"`
	IPv6 bool         `json:"ipv6"`
	DNS  float64      `json:"dns_ms"` // системный резолвер, медиана
}

type PingResult struct {
	ID   string  `json:"id"`
	MS   float64 `json:"ms"`   // медиана TCP-рукопожатия
	Min  float64 `json:"min"`  //
	Loss int     `json:"loss"` // неудачных из 5
}

// Цели пинга. Имена на сервере берутся из его собственного списка по id, поэтому тут только для TUI.
// Регионы AWS отвечают из своего региона, а не anycast: честная география.
var pingTargets = []struct{ ID, Name, Addr string }{
	{"msk", "Москва", "ya.ru:443"},
	{"fra", "Франкфурт", "ec2.eu-central-1.amazonaws.com:443"},
	{"lon", "Лондон", "ec2.eu-west-2.amazonaws.com:443"},
	{"sto", "Стокгольм", "ec2.eu-north-1.amazonaws.com:443"},
	{"iad", "Вирджиния", "ec2.us-east-1.amazonaws.com:443"},
	{"sfo", "Калифорния", "ec2.us-west-1.amazonaws.com:443"},
	{"dxb", "ОАЭ", "ec2.me-central-1.amazonaws.com:443"},
	{"sin", "Сингапур", "ec2.ap-southeast-1.amazonaws.com:443"},
	{"tyo", "Токио", "ec2.ap-northeast-1.amazonaws.com:443"},
	{"gru", "Сан-Паулу", "ec2.sa-east-1.amazonaws.com:443"},
	{"cf", "Cloudflare", "1.1.1.1:443"},
	{"ggl", "Google", "8.8.8.8:443"},
}

func pingName(id string) string {
	for _, t := range pingTargets {
		if t.ID == id {
			return t.Name
		}
	}
	return id
}

var speedHTTP = &http.Client{
	Timeout: 60 * time.Second,
	Transport: &http.Transport{
		Proxy:               nil, // прокси пользователя испортит замер
		DisableCompression:  true,
		MaxIdleConnsPerHost: 16,
		ForceAttemptHTTP2:   false,
		TLSHandshakeTimeout: 10 * time.Second,
	},
}

const speedHost = "https://speed.cloudflare.com"

func benchNet(quick bool, tick func(stage string, frac, live float64)) *NetResult {
	r := &NetResult{}
	tick("ping", 0, 0)
	r.Ping = pingAll(func(f float64) { tick("ping", f*0.9, 0) })
	r.IPv6 = func() bool {
		c, err := net.DialTimeout("tcp6", "[2606:4700:4700::1111]:443", 3*time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	}()
	r.DNS = dnsTime()
	tick("ping", 1, 0)

	if b, err := getTrace(); err == nil {
		for _, l := range strings.Split(b, "\n") {
			if v, ok := strings.CutPrefix(l, "colo="); ok {
				r.Colo = v
			}
		}
	}
	d := 10 * time.Second
	if quick {
		d = 5 * time.Second
	}
	r.Down = round1(speed(false, d, func(f, mbps float64) { tick("down", f, mbps) }))
	r.Up = round1(speed(true, d*7/10, func(f, mbps float64) { tick("up", f, mbps) }))
	return r
}

func getTrace() (string, error) {
	req, _ := http.NewRequest("GET", speedHost+"/cdn-cgi/trace", nil)
	req.Header.Set("User-Agent", userAgent())
	resp, err := speedHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return string(b), err
}

func pingAll(tick func(float64)) []PingResult {
	out := make([]PingResult, len(pingTargets))
	var wg sync.WaitGroup
	var done atomic.Int32
	for i, t := range pingTargets {
		wg.Add(1)
		go func(i int, id, addr string) {
			defer wg.Done()
			defer func() { tick(float64(done.Add(1)) / float64(len(pingTargets))) }()
			out[i] = PingResult{ID: id, Loss: 5}
			host, port, _ := net.SplitHostPort(addr)
			ips, err := net.DefaultResolver.LookupIPAddr(context.Background(), host)
			if err != nil || len(ips) == 0 {
				return
			}
			ip := ips[0].IP.String()
			for _, a := range ips { // IPv4 предпочтительнее: v6-маршруты у VPS часто кривее и это другой вопрос
				if a.IP.To4() != nil {
					ip = a.IP.String()
					break
				}
			}
			var ms []float64
			for k := 0; k < 5; k++ {
				t0 := time.Now()
				c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), 3*time.Second)
				if err != nil {
					continue
				}
				ms = append(ms, float64(time.Since(t0).Microseconds())/1000)
				c.Close()
				time.Sleep(100 * time.Millisecond)
			}
			if len(ms) == 0 {
				return
			}
			sort.Float64s(ms)
			out[i] = PingResult{ID: id, MS: round1(median(ms)), Min: round1(ms[0]), Loss: 5 - len(ms)}
		}(i, t.ID, t.Addr)
	}
	wg.Wait()
	return out
}

func dnsTime() float64 {
	var ms []float64
	for _, h := range []string{"github.com", "telegram.org", "wikipedia.org", "debian.org", "yandex.ru"} {
		t := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := net.DefaultResolver.LookupHost(ctx, h)
		cancel()
		if err == nil {
			ms = append(ms, float64(time.Since(t).Microseconds())/1000)
		}
	}
	return round1(median(ms))
}

// speed качает (или льёт) в 6 потоков d секунд и считает Мбит/с без первой секунды разгона TCP.
func speed(up bool, d time.Duration, tick func(frac, mbps float64)) float64 {
	const streams = 6
	ctx, cancel := context.WithTimeout(context.Background(), d+2*time.Second)
	defer cancel()
	var bytes atomic.Int64
	var wg sync.WaitGroup
	payload := make([]byte, 8<<20)
	rand.Read(payload)
	for i := 0; i < streams; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			size := int64(50 << 20)
			for ctx.Err() == nil {
				var req *http.Request
				if up {
					req, _ = http.NewRequestWithContext(ctx, "POST", speedHost+"/__up", &countReader{b: payload, n: &bytes})
					req.ContentLength = int64(len(payload))
				} else {
					req, _ = http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/__down?bytes=%d", speedHost, size), nil)
				}
				req.Header.Set("User-Agent", userAgent())
				resp, err := speedHTTP.Do(req)
				if err != nil {
					if ctx.Err() == nil {
						time.Sleep(300 * time.Millisecond)
					}
					continue
				}
				// Cloudflare после нескольких прогонов с одного IP отвечает 429 на большие куски,
				// а мелкие ещё отдаёт: дробим запрос, пока не пустят
				if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
					resp.Body.Close()
					if !up && size > 1<<20 {
						size /= 4
					} else if ctx.Err() == nil {
						time.Sleep(time.Second)
					}
					continue
				}
				if up {
					io.Copy(io.Discard, resp.Body)
				} else {
					io.Copy(io.Discard, &countReader{r: resp.Body, n: &bytes})
				}
				resp.Body.Close()
			}
		}()
	}
	start := time.Now()
	var base int64
	var baseT time.Time
	last, lastT := int64(0), start
	var result float64
	for t := range time.Tick(250 * time.Millisecond) {
		cur := bytes.Load()
		inst := float64(cur-last) * 8 / 1e6 / t.Sub(lastT).Seconds()
		last, lastT = cur, t
		el := t.Sub(start)
		if baseT.IsZero() && el >= time.Second {
			base, baseT = cur, t
		}
		if !baseT.IsZero() && t.After(baseT) {
			result = float64(cur-base) * 8 / 1e6 / t.Sub(baseT).Seconds()
		}
		tick(min(1, el.Seconds()/d.Seconds()), inst)
		if el >= d {
			break
		}
	}
	cancel()
	wg.Wait()
	return result
}

// countReader считает байты: и при чтении ответа, и при отдаче тела запроса
type countReader struct {
	r   io.Reader
	b   []byte
	off int
	n   *atomic.Int64
}

func (c *countReader) Read(p []byte) (int, error) {
	var k int
	var err error
	if c.r != nil {
		k, err = c.r.Read(p)
	} else {
		if c.off >= len(c.b) {
			return 0, io.EOF
		}
		k = copy(p, c.b[c.off:])
		c.off += k
	}
	c.n.Add(int64(k))
	return k, err
}

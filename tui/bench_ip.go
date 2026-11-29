package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Что видят про этот IP чужие сервисы. На host.pink уходят только коды стран и статусы,
// сам адрес остаётся на сервере: ASN, RPKI, geofeed и DNSBL host.pink считает сам по IP запроса.

type IPResult struct {
	Geo    []GeoDB `json:"geo"`
	Type   string  `json:"type,omitempty"` // hosting | isp | mobile — по мнению баз
	Proxy  bool    `json:"proxy,omitempty"`
	Svc    []Svc   `json:"svc"`
	Port25 bool    `json:"port25"` // исходящий 25 открыт
}

type GeoDB struct {
	ID string `json:"id"`
	CC string `json:"cc"`
}

type Svc struct {
	ID    string `json:"id"`
	State string `json:"st"`          // ok | warn | bad | na
	Val   string `json:"v,omitempty"` // регион, валюта или пояснение
}

var browserHTTP = &http.Client{
	Timeout: 8 * time.Second,
	Transport: &http.Transport{
		Proxy:                 nil,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 7 * time.Second,
		ForceAttemptHTTP2:     true,
	},
}

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

type fetched struct {
	code  int
	final string // URL после редиректов
	body  string
	err   error
}

func fetchPage(ctx context.Context, url string, hdr map[string]string, follow bool) fetched {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fetched{err: err}
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Accept", "text/html,application/json;q=0.9,*/*;q=0.8")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := browserHTTP
	if !follow {
		cc := *browserHTTP
		cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		c = &cc
	}
	resp, err := c.Do(req)
	if err != nil {
		return fetched{err: err}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	f := fetched{code: resp.StatusCode, final: resp.Request.URL.String(), body: string(b)}
	if !follow {
		f.final = resp.Header.Get("Location")
	}
	return f
}

var ccRe = regexp.MustCompile(`^[A-Z]{2}$`)

func cc(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if ccRe.MatchString(s) {
		return s
	}
	return ""
}

func find(re, s string) string {
	m := regexp.MustCompile(re).FindStringSubmatch(s)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}

// ---------- GeoIP-базы ----------

type geoSrc struct {
	ID, URL string
	parse   func(f fetched, r *IPResult, mu *sync.Mutex) string
}

func jsonField(body string, path ...string) any {
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return nil
	}
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func jstr(body string, path ...string) string {
	s, _ := jsonField(body, path...).(string)
	return s
}

func jbool(body string, path ...string) bool {
	b, _ := jsonField(body, path...).(bool)
	return b
}

var geoSources = []geoSrc{
	{"ipinfo", "https://ipinfo.io/json", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return jstr(f.body, "country") }},
	{"ipquery", "https://api.ipquery.io/?format=json", func(f fetched, r *IPResult, mu *sync.Mutex) string {
		mu.Lock()
		if jbool(f.body, "risk", "is_datacenter") && r.Type == "" {
			r.Type = "hosting"
		}
		if jbool(f.body, "risk", "is_vpn") || jbool(f.body, "risk", "is_proxy") || jbool(f.body, "risk", "is_tor") {
			r.Proxy = true
		}
		mu.Unlock()
		return jstr(f.body, "location", "country_code")
	}},
	{"ip-api", "http://ip-api.com/json/?fields=status,countryCode,proxy,hosting,mobile", func(f fetched, r *IPResult, mu *sync.Mutex) string {
		mu.Lock()
		switch {
		case jbool(f.body, "mobile"):
			r.Type = "mobile"
		case jbool(f.body, "hosting"):
			r.Type = "hosting"
		case r.Type == "" && jstr(f.body, "status") == "success":
			r.Type = "isp"
		}
		if jbool(f.body, "proxy") {
			r.Proxy = true
		}
		mu.Unlock()
		return jstr(f.body, "countryCode")
	}},
	{"ipwho.is", "https://ipwho.is/", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return jstr(f.body, "country_code") }},
	{"ipapi.co", "https://ipapi.co/country/", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return f.body }},
	{"ip.sb", "https://api.ip.sb/geoip", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return jstr(f.body, "country_code") }},
	{"geojs", "https://get.geojs.io/v1/ip/country.json", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return jstr(f.body, "country") }},
	{"country.is", "https://api.country.is/", func(f fetched, _ *IPResult, _ *sync.Mutex) string { return jstr(f.body, "country") }},
	{"ip2location", "https://api.ip2location.io/", func(f fetched, r *IPResult, mu *sync.Mutex) string {
		if jbool(f.body, "is_proxy") {
			mu.Lock()
			r.Proxy = true
			mu.Unlock()
		}
		return jstr(f.body, "country_code")
	}},
	{"cloudflare", "https://www.cloudflare.com/cdn-cgi/trace", func(f fetched, _ *IPResult, _ *sync.Mutex) string {
		return find(`(?m)^loc=([A-Z]{2})`, f.body)
	}},
}

// ---------- сервисы ----------

type svcCheck struct {
	ID, Name string
	run      func(ctx context.Context) Svc
}

func svOK(v string) Svc   { return Svc{State: "ok", Val: v} }
func svBad(v string) Svc  { return Svc{State: "bad", Val: v} }
func svWarn(v string) Svc { return Svc{State: "warn", Val: v} }
func svNA(v string) Svc   { return Svc{State: "na", Val: v} }

func netErr(f fetched) (Svc, bool) {
	if f.err != nil {
		if strings.Contains(f.err.Error(), "timeout") || strings.Contains(f.err.Error(), "deadline") {
			return svBad("таймаут"), true
		}
		if strings.Contains(f.err.Error(), "reset") {
			return svBad("сброс"), true
		}
		return svNA("ошибка"), true
	}
	return Svc{}, false
}

// reachable: сайт открылся и не отдал geoblock (403/451)
func reachable(url string) func(ctx context.Context) Svc {
	return func(ctx context.Context) Svc {
		f := fetchPage(ctx, url, nil, true)
		if s, e := netErr(f); e {
			return s
		}
		switch {
		case f.code == 451:
			return svBad("451")
		case f.code == 403 || f.code == 401:
			return svBad("403")
		case f.code >= 500:
			return svWarn(http.StatusText(f.code))
		}
		return svOK("")
	}
}

var svcChecks = []svcCheck{
	{"youtube", "YouTube Premium", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://www.youtube.com/premium", map[string]string{"Cookie": "CONSENT=YES+1"}, true)
		if s, e := netErr(f); e {
			return s
		}
		reg := cc(find(`"INNERTUBE_CONTEXT_GL":"([A-Z]{2})"`, f.body))
		if strings.Contains(f.body, "Premium is not available in your country") {
			return svWarn("без Premium " + reg)
		}
		if reg == "" {
			return svNA("?")
		}
		return svOK(reg)
	}},
	{"netflix", "Netflix", func(ctx context.Context) Svc {
		// 81280792 — не свой фильм Netflix (есть не везде), 70143836 — Breaking Bad
		a := fetchPage(ctx, "https://www.netflix.com/title/81280792", nil, true)
		if s, e := netErr(a); e {
			return s
		}
		if a.code == 403 {
			return svBad("блок")
		}
		reg := cc(find(`netflix\.com/([a-z]{2})(?:-[a-z]{2})?/title`, a.final))
		if reg == "" {
			reg = cc(find(`"requestCountry":\{"id":"([A-Z]{2})"`, a.body))
		}
		if a.code == 404 {
			b := fetchPage(ctx, "https://www.netflix.com/title/70143836", nil, true)
			if b.code == 404 {
				return svWarn("только свои")
			}
		}
		if a.code == 200 {
			return svOK(reg)
		}
		return svNA(reg)
	}},
	{"chatgpt", "ChatGPT", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://api.openai.com/compliance/cookie_requirements", map[string]string{"Authorization": "Bearer null"}, true)
		if s, e := netErr(f); e {
			return s
		}
		if strings.Contains(f.body, "unsupported_country") {
			return svBad("регион")
		}
		t := fetchPage(ctx, "https://chatgpt.com/cdn-cgi/trace", nil, true)
		return svOK(find(`(?m)^loc=([A-Z]{2})`, t.body))
	}},
	{"claude", "Claude", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://claude.ai/", nil, false)
		if s, e := netErr(f); e {
			return s
		}
		if strings.Contains(f.final, "unavailable") {
			return svBad("регион")
		}
		if f.code == 403 {
			return svWarn("капча")
		}
		return svOK("")
	}},
	{"gemini", "Gemini", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://gemini.google.com/", nil, true)
		if s, e := netErr(f); e {
			return s
		}
		low := strings.ToLower(f.body)
		if strings.Contains(f.final, "/faq") || strings.Contains(low, "not available in your country") || strings.Contains(low, "isn't supported in your country") {
			return svBad("регион")
		}
		return svOK("")
	}},
	{"google", "Google без капчи", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://www.google.com/search?q=host.pink", nil, true)
		if s, e := netErr(f); e {
			return s
		}
		if strings.Contains(f.final, "/sorry/") || f.code == 429 {
			return svBad("капча")
		}
		return svOK("")
	}},
	{"steam", "Steam", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://store.steampowered.com/app/761830", nil, true)
		if s, e := netErr(f); e {
			return s
		}
		cur := find(`"priceCurrency" content="([A-Z]{3})"`, f.body)
		if cur == "" {
			return svNA("?")
		}
		return svOK(cur)
	}},
	{"tiktok", "TikTok", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://www.tiktok.com/explore", nil, true)
		if s, e := netErr(f); e {
			return s
		}
		reg := cc(find(`"region":"([A-Z]{2})"`, f.body))
		if f.code == 403 || f.code == 451 {
			return svBad("блок")
		}
		return svOK(reg)
	}},
	{"spotify", "Spotify", func(ctx context.Context) Svc {
		f := fetchPage(ctx, "https://www.spotify.com/signup", nil, true)
		if s, e := netErr(f); e {
			return s
		}
		if strings.Contains(f.final, "/select-your-country") || f.code == 403 {
			return svBad("регион")
		}
		return svOK(cc(find(`spotify\.com/([a-z]{2})(?:-[a-z]{2})?/`, f.final)))
	}},
	{"docker", "Docker Hub", reachable("https://hub.docker.com/v2/repositories/library/alpine/")},
	{"gosuslugi", "Госуслуги", reachable("https://www.gosuslugi.ru/")},
	{"sber", "Сбербанк", reachable("https://online.sberbank.ru/")},
	{"kinopoisk", "Кинопоиск", reachable("https://www.kinopoisk.ru/")},
	{"wb", "Wildberries", reachable("https://www.wildberries.ru/")},
}

func benchIP(tick func(stage string, frac, live float64)) *IPResult {
	r := &IPResult{}
	var mu sync.Mutex
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var done atomic.Int32
	r.Geo = make([]GeoDB, len(geoSources))
	tick("geo", 0, 0)
	for i, g := range geoSources {
		wg.Add(1)
		go func(i int, g geoSrc) {
			defer wg.Done()
			f := fetchPage(ctx, g.URL, map[string]string{"User-Agent": "curl/8.5.0", "Accept": "*/*"}, true) // API, а не страница: браузерный UA ловит капчу
			r.Geo[i] = GeoDB{ID: g.ID}
			if f.err == nil && f.code == 200 {
				r.Geo[i].CC = cc(g.parse(f, r, &mu))
			}
			tick("geo", float64(done.Add(1))/float64(len(geoSources)), 0)
		}(i, g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		c, err := net.DialTimeout("tcp4", "gmail-smtp-in.l.google.com:25", 4*time.Second)
		if err == nil {
			r.Port25 = true
			c.Close()
		}
	}()
	wg.Wait()

	done.Store(0)
	r.Svc = make([]Svc, len(svcChecks))
	tick("svc", 0, 0)
	for i, s := range svcChecks {
		wg.Add(1)
		go func(i int, s svcCheck) {
			defer wg.Done()
			res := s.run(ctx)
			res.ID = s.ID
			if len(res.Val) > 24 {
				res.Val = res.Val[:24]
			}
			r.Svc[i] = res
			tick("svc", float64(done.Add(1))/float64(len(svcChecks)), 0)
		}(i, s)
	}
	wg.Wait()
	return r
}

func svcName(id string) string {
	for _, s := range svcChecks {
		if s.ID == id {
			return s.Name
		}
	}
	return id
}

// consensus: страна, которую называет большинство баз, и сколько с ней согласны
func (r *IPResult) consensus() (string, int, int) {
	n := map[string]int{}
	total := 0
	for _, g := range r.Geo {
		if g.CC != "" {
			n[g.CC]++
			total++
		}
	}
	best, bn := "", 0
	for k, v := range n {
		if v > bn || (v == bn && k < best) {
			best, bn = k, v
		}
	}
	return best, bn, total
}

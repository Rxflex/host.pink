// hostpink bench: приём отчёта (POST /bench), публичная страница /b/<id>, список /bench.
// Клиенту не верим: поля режем по белому списку, оценки считаем здесь.
// IP запроса нужен только чтобы спросить про него RIPE, DNSBL и пробы из РФ, в базу он не пишется.
import { answers, doh, isSpecial, v4 } from "./net";
import { runAndWait, WHERE_RU } from "./probes";
import { json, page, text, wrap } from "./shell";
import { colorOk, paint } from "./ansi";
import { errText, h, type Mode, num, ripe, withTimeout } from "./util";

// ---------- оценки: те же пороги, что в tui/bench_score.go ----------

type Rule = { key: string; title: string; unit: string; higher: boolean; t: number[] };
const RULES: Rule[] = [
  { key: "cpu1", title: "CPU, один поток", unit: "очк.", higher: true, t: [1500, 1100, 800, 550, 350] },
  { key: "steal", title: "Steal под нагрузкой", unit: "%", higher: false, t: [0.5, 2, 5, 10, 20] },
  { key: "drop", title: "Стабильность CPU", unit: "% просадки", higher: false, t: [3, 7, 15, 25, 40] },
  { key: "mem", title: "Память", unit: "ГБ/с", higher: true, t: [12, 8, 5, 3, 1.5] },
  { key: "seqw", title: "Диск, запись", unit: "МБ/с", higher: true, t: [1500, 800, 400, 200, 80] },
  { key: "iops", title: "Диск, 4К IOPS", unit: "IOPS", higher: true, t: [100000, 40000, 15000, 5000, 1000] },
  { key: "fsync", title: "fsync", unit: "мс", higher: false, t: [0.3, 1, 3, 8, 20] },
  { key: "down", title: "Сеть, загрузка", unit: "Мбит/с", higher: true, t: [2000, 900, 400, 150, 50] },
];
const GRADES = ["A+", "A", "B", "C", "D", "E"];
const POINTS = [100, 85, 70, 55, 40, 20];

const gradeOf = (r: Rule, v: number) => {
  const i = r.t.findIndex((t) => (r.higher ? v >= t : v <= t));
  return i < 0 ? 5 : i;
};

type Scored = { rule: Rule; value: number; grade: number };

function grades(m: Record<string, number | undefined>): { list: Scored[]; overall: number } {
  const list = RULES.filter((r) => m[r.key] != null).map((r) => ({ rule: r, value: m[r.key]!, grade: gradeOf(r, m[r.key]!) }));
  if (!list.length) return { list, overall: 5 };
  const avg = list.reduce((s, x) => s + POINTS[x.grade], 0) / list.length;
  const overall = POINTS.findIndex((p) => avg >= p - 7.5);
  return { list, overall: overall < 0 ? 5 : overall };
}

// ---------- справочники ----------

const PING: Record<string, string> = {
  msk: "Москва", fra: "Франкфурт", lon: "Лондон", sto: "Стокгольм", iad: "Вирджиния", sfo: "Калифорния",
  dxb: "ОАЭ", sin: "Сингапур", tyo: "Токио", gru: "Сан-Паулу", cf: "Cloudflare", ggl: "Google",
};
const GEO: Record<string, string> = {
  ipinfo: "ipinfo.io", ipquery: "ipquery.io", "ip-api": "ip-api.com", "ipwho.is": "ipwho.is", "ipapi.co": "ipapi.co",
  "ip.sb": "ip.sb", geojs: "geojs.io", "country.is": "country.is", ip2location: "ip2location.io", cloudflare: "Cloudflare",
};
const SVC: Record<string, string> = {
  youtube: "YouTube Premium", netflix: "Netflix", chatgpt: "ChatGPT", claude: "Claude", gemini: "Gemini", google: "Google без капчи",
  steam: "Steam", tiktok: "TikTok", spotify: "Spotify", docker: "Docker Hub",
  gosuslugi: "Госуслуги", sber: "Сбербанк", kinopoisk: "Кинопоиск", wb: "Wildberries",
};
const RU_SVC = new Set(["gosuslugi", "sber", "kinopoisk", "wb"]);
const VIRT: Record<string, string> = { none: "железо", kvm: "KVM", qemu: "KVM", microsoft: "Hyper-V", vmware: "VMware", xen: "Xen", openvz: "OpenVZ", lxc: "LXC", docker: "Docker", vm: "VM" };

// ---------- очистка ----------

const n = (x: unknown, lo = 0, hi = 1e9): number | undefined => (typeof x === "number" && isFinite(x) ? Math.min(hi, Math.max(lo, Math.round(x * 100) / 100)) : undefined);
const s = (x: unknown, max = 80): string | undefined => (typeof x === "string" && x.trim() ? x.replace(/[\u0000-\u001f<>]/g, "").trim().slice(0, max) : undefined);
const b = (x: unknown) => x === true;
const arr = (x: unknown, max: number, lo: number, hi: number) => (Array.isArray(x) ? x.slice(0, max).map((v) => n(v, lo, hi) ?? 0) : undefined);
const cc = (x: unknown) => (typeof x === "string" && /^[A-Z]{2}$/.test(x) ? x : "");
const o = (x: unknown): Record<string, any> => (x && typeof x === "object" && !Array.isArray(x) ? (x as any) : {});

function clean(raw: any) {
  const sys = o(raw?.sys), cpu = o(raw?.cpu), mem = o(raw?.mem), disk = o(raw?.disk), net = o(raw?.net), ip = o(raw?.ip);
  const out: any = {
    v: 1,
    client: s(raw?.client, 60),
    quick: b(raw?.quick),
    took: n(raw?.took, 0, 3600),
    sys: {
      os: s(sys.os), kernel: s(sys.kernel, 60), arch: s(sys.arch, 16), cpu: s(sys.cpu, 100), threads: n(sys.threads, 1, 1024), mhz: n(sys.mhz, 0, 10000),
      flags: Array.isArray(sys.flags) ? sys.flags.filter((f: unknown) => typeof f === "string" && /^[a-z0-9_]{2,12}$/.test(f)).slice(0, 10) : [],
      virt: s(sys.virt, 20), model: s(sys.model, 80), ram_mb: n(sys.ram_mb, 0, 1 << 24), swap_mb: n(sys.swap_mb, 0, 1 << 24),
      disk_gb: n(sys.disk_gb, 0, 1 << 24), fs: s(sys.fs, 20), uptime_h: n(sys.uptime_h, 0, 1e6),
    },
  };
  if (raw?.cpu) {
    out.cpu = {
      single: n(cpu.single, 0, 1e5), multi: n(cpu.multi, 0, 1e7), threads: n(cpu.threads, 1, 1024), scale: n(cpu.scale, 0, 2), sha_mbs: n(cpu.sha_mbs, 0, 1e5),
      steal: n(cpu.steal, 0, 100), steal_max: n(cpu.steal_max, 0, 100), drop: n(cpu.drop, 0, 100), throttle: n(cpu.throttle, -100, 100),
      timeline: arr(cpu.timeline, 120, 0, 300), steal_line: arr(cpu.steal_line, 60, 0, 100),
    };
  }
  if (raw?.mem) out.mem = { bw_gbs: n(mem.bw_gbs, 0, 1000), lat_ns: n(mem.lat_ns, 0, 1e5) };
  if (raw?.disk) {
    out.disk = {
      direct: b(disk.direct), fs: s(disk.fs, 20), size_mb: n(disk.size_mb, 0, 1e5), seq_w: n(disk.seq_w, 0, 1e5), seq_r: n(disk.seq_r, 0, 1e5),
      rand_r1: n(disk.rand_r1, 0, 1e7), rand_r1_us: n(disk.rand_r1_us, 0, 1e7), rand_r: n(disk.rand_r, 0, 1e7), rand_w: n(disk.rand_w, 0, 1e7),
      fsync_ms: n(disk.fsync_ms, 0, 1e4), fsync_p99: n(disk.fsync_p99, 0, 1e5),
    };
  }
  if (raw?.net) {
    out.net = {
      colo: /^[A-Z]{3}$/.test(net.colo) ? net.colo : undefined, down: n(net.down, 0, 1e6), up: n(net.up, 0, 1e6), ipv6: b(net.ipv6), dns_ms: n(net.dns_ms, 0, 1e4),
      ping: (Array.isArray(net.ping) ? net.ping : []).filter((p: any) => PING[p?.id]).slice(0, 20).map((p: any) => ({ id: p.id, ms: n(p.ms, 0, 1e4), min: n(p.min, 0, 1e4), loss: n(p.loss, 0, 5) })),
    };
  }
  if (raw?.ip) {
    out.ip = {
      geo: (Array.isArray(ip.geo) ? ip.geo : []).filter((g: any) => GEO[g?.id]).slice(0, 20).map((g: any) => ({ id: g.id, cc: cc(g.cc) })),
      type: ["hosting", "isp", "mobile"].includes(ip.type) ? ip.type : undefined,
      proxy: b(ip.proxy),
      port25: b(ip.port25),
      svc: (Array.isArray(ip.svc) ? ip.svc : []).filter((x: any) => SVC[x?.id]).slice(0, 30).map((x: any) => ({
        id: x.id, st: ["ok", "warn", "bad", "na"].includes(x.st) ? x.st : "na", v: s(x.v, 24)?.replace(/[^\p{L}\p{N} .+\-]/gu, ""),
      })),
    };
  }
  return out;
}

function metrics(d: any): Record<string, number | undefined> {
  return { cpu1: d.cpu?.single, steal: d.cpu?.steal, drop: d.cpu?.drop, mem: d.mem?.bw_gbs, seqw: d.disk?.seq_w, iops: d.disk?.rand_r, fsync: d.disk?.fsync_ms, down: d.net?.down || undefined };
}

// ---------- проверки по IP: результат без самого адреса ----------

type Srv = { asn?: number; org?: string; cc?: string; prefix_len?: number; rpki?: string; maxmind?: string; geofeed?: string; dnsbl?: string[]; dnsbl_n?: number; ru?: { cc: string; net: string; home: boolean; st: string; ms?: number }[]; ru_err?: string };

const DNSBL = ["bl.spamcop.net", "psbl.surriel.com", "dnsbl-1.uceprotect.net", "all.s5h.net", "b.barracudacentral.org", "dnsbl.dronebl.org"];

async function geofeedOf(ip: string): Promise<string | undefined> {
  const r = await fetch(`https://rest.db.ripe.net/search.json?query-string=${encodeURIComponent(ip)}&type-filter=inetnum&flags=no-referenced&flags=no-irt`, {
    headers: { accept: "application/json", "user-agent": "host.pink" }, signal: AbortSignal.timeout(4000), cf: { cacheTtl: 86400, cacheEverything: true },
  });
  if (!r.ok) return;
  const j: any = await r.json();
  const attrs: any[] = j?.objects?.object?.[0]?.attributes?.attribute ?? [];
  const url = attrs.find((a) => a.name === "geofeed")?.value ?? attrs.map((a) => String(a.value)).join(" ").match(/Geofeed\s+(https:\/\/\S+)/i)?.[1];
  if (!url || !/^https:\/\//.test(url)) return;
  const f = await fetch(url, { signal: AbortSignal.timeout(4000), cf: { cacheTtl: 86400, cacheEverything: true } });
  if (!f.ok) return;
  const body = (await f.text()).slice(0, 2_000_000);
  const me = v4(ip);
  if (me == null) return;
  let best: { len: number; loc: string } | undefined;
  for (const line of body.split("\n")) {
    const [pfx, c, reg, city] = line.split(",").map((x) => x?.trim());
    const [net, l] = (pfx ?? "").split("/");
    const base = v4(net ?? ""), len = Number(l);
    if (base == null || !(len >= 0 && len <= 32)) continue;
    const mask = len === 0 ? 0 : (~0 << (32 - len)) >>> 0;
    if (((me & mask) >>> 0) === ((base & mask) >>> 0) && (!best || len > best.len)) best = { len, loc: [c, reg, city].filter(Boolean).join(", ") };
  }
  return best?.loc?.slice(0, 80);
}

async function inspect(ip: string, cf: Record<string, any>): Promise<Srv> {
  const srv: Srv = { asn: typeof cf.asn === "number" ? cf.asn : undefined, org: s(cf.asOrganization, 80), cc: cc(cf.country) || undefined };
  const isV4 = v4(ip) != null;
  const t = <T>(p: Promise<T>) => withTimeout(p, 6000).catch(() => undefined);
  const [ov, mm, gf, bl] = await Promise.all([
    t(ripe("prefix-overview", { resource: ip }, 3600)),
    t(ripe("maxmind-geo-lite", { resource: ip }, 86400)),
    isV4 ? t(geofeedOf(ip)) : undefined,
    isV4 ? t(Promise.all(DNSBL.map((z) => doh(`${ip.split(".").reverse().join(".")}.${z}`, "A", 900).then((r) => answers(r, "A")).catch(() => null)))) : undefined,
  ]);
  const prefix: string | undefined = ov?.resource;
  if (prefix) {
    srv.prefix_len = Number(prefix.split("/")[1]) || undefined;
    const origin = ov?.asns?.[0]?.asn;
    if (origin) {
      srv.asn ??= origin;
      const rp = await t(ripe("rpki-validation", { resource: `AS${origin}`, prefix }, 3600));
      srv.rpki = s(rp?.status, 20);
    }
  }
  const loc = mm?.located_resources?.[0]?.locations?.[0];
  srv.maxmind = cc(loc?.country) || undefined;
  srv.geofeed = gf;
  if (bl) {
    srv.dnsbl = DNSBL.filter((_, i) => bl[i]?.length && !bl[i]!.some((a) => a.startsWith("127.255.")));
    srv.dnsbl_n = DNSBL.length;
  }
  return srv;
}

async function pingFromRU(env: Env, ip: string): Promise<Pick<Srv, "ru" | "ru_err">> {
  try {
    const r = await runAndWait(env, "ping", ip, undefined, WHERE_RU, 15000);
    return {
      ru: r.rows.map((x) => ({ cc: x.cc, net: x.network.slice(0, 60), home: x.home, st: x.state, ms: Number(x.text.match(/^(\d+) мс/)?.[1]) || undefined })),
    };
  } catch (e) {
    return { ru_err: errText(e).slice(0, 120) };
  }
}

// ---------- хранилище ----------

let ready = false;
async function ensure(env: Env) {
  if (ready) return;
  await env.DB.exec(
    "CREATE TABLE IF NOT EXISTS bench (id TEXT PRIMARY KEY, created INTEGER NOT NULL, del TEXT NOT NULL, data TEXT NOT NULL, srv TEXT, overall INTEGER, " +
      "m_cpu1 REAL, m_steal REAL, m_drop REAL, m_mem REAL, m_seqw REAL, m_iops REAL, m_fsync REAL, m_down REAL)",
  );
  await env.DB.exec("CREATE INDEX IF NOT EXISTS bench_created ON bench(created)");
  ready = true;
}

const rnd = (len: number, abc = "abcdefghijkmnpqrstuvwxyz23456789") => {
  const b = crypto.getRandomValues(new Uint8Array(len));
  return Array.from(b, (x) => abc[x % abc.length]).join("");
};
const sha = async (x: string) => [...new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(x)))].map((v) => v.toString(16).padStart(2, "0")).join("");

export async function benchPost(env: Env, req: Request, ctx: ExecutionContext): Promise<Response> {
  const from = req.headers.get("cf-connecting-ip") ?? "";
  const ip = from && !isSpecial(from) ? from : ""; // локальная разработка: проверять нечего
  const { success } = await env.RL_BENCH.limit({ key: from || "anon" });
  if (!success) return json({ error: "больше 5 отчётов в минуту не принимаем" }, 429);
  const body = await req.text();
  if (body.length > 64 << 10) return json({ error: "отчёт больше 64 КБ" }, 413);
  let raw: any;
  try {
    raw = JSON.parse(body);
  } catch {
    return json({ error: "это не JSON" }, 400);
  }
  if (raw?.v !== 1 || !raw?.cpu) return json({ error: "не похоже на отчёт hostpink bench, обнови клиент" }, 400);
  const data = clean(raw);
  if (!(data.cpu?.single > 0)) return json({ error: "в отчёте нет замера CPU" }, 400);
  const m = metrics(data);
  const g = grades(m);
  await ensure(env);
  const id = rnd(8), token = rnd(24, "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789");
  const srv = ip ? await inspect(ip, (req.cf ?? {}) as any) : {};
  await env.DB.prepare(
    "INSERT INTO bench (id, created, del, data, srv, overall, m_cpu1, m_steal, m_drop, m_mem, m_seqw, m_iops, m_fsync, m_down) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
  )
    .bind(id, Date.now(), await sha(token), JSON.stringify(data), JSON.stringify(srv), g.overall, m.cpu1 ?? null, m.steal ?? null, m.drop ?? null, m.mem ?? null, m.seqw ?? null, m.iops ?? null, m.fsync ?? null, m.down ?? null)
    .run();
  // пинг из РФ идёт 5–15 секунд: клиент ждать не будет, страница допишется сама
  if (ip) {
    ctx.waitUntil(
      pingFromRU(env, ip).then((ru) => env.DB.prepare("UPDATE bench SET srv = ? WHERE id = ?").bind(JSON.stringify({ ...srv, ...ru }), id).run()),
    );
  }
  const url = `${new URL(req.url).origin}/b/${id}`;
  return json({ id, url, token, grade: GRADES[g.overall] });
}

export async function benchDelete(env: Env, req: Request, id: string): Promise<Response> {
  const tok = req.headers.get("x-bench-token") ?? "";
  if (!/^[a-z0-9]{8}$/.test(id) || tok.length < 20) return text("нет такого отчёта", 404);
  await ensure(env);
  const r = await env.DB.prepare("DELETE FROM bench WHERE id = ? AND del = ?").bind(id, await sha(tok)).run();
  return r.meta.changes ? text("удалён") : text("нет такого отчёта или токен не тот", 404);
}

type Row = { id: string; created: number; data: string; srv: string | null; overall: number };

async function load(env: Env, id: string) {
  if (!/^[a-z0-9]{8}$/.test(id)) return null;
  await ensure(env);
  const r = await env.DB.prepare("SELECT id, created, data, srv, overall FROM bench WHERE id = ?").bind(id).first<Row>();
  if (!r) return null;
  return { id: r.id, created: r.created, data: JSON.parse(r.data), srv: JSON.parse(r.srv ?? "{}") as Srv };
}

// «лучше N% прогонов»: одна выборка на все метрики
async function ranks(env: Env, m: Record<string, number | undefined>) {
  const parts: string[] = [];
  const binds: number[] = [];
  for (const r of RULES) {
    const v = m[r.key];
    if (v == null) continue;
    parts.push(`SUM(CASE WHEN m_${r.key} ${r.higher ? "<" : ">"} ? THEN 1 ELSE 0 END) AS w_${r.key}, COUNT(m_${r.key}) AS c_${r.key}`);
    binds.push(v);
  }
  if (!parts.length) return {};
  const row = await env.DB.prepare(`SELECT ${parts.join(", ")} FROM bench`).bind(...binds).first<Record<string, number>>();
  const out: Record<string, { pct: number; of: number }> = {};
  for (const r of RULES) {
    const c = row?.[`c_${r.key}`] ?? 0;
    if (c >= 5) out[r.key] = { pct: Math.round((100 * (row![`w_${r.key}`] ?? 0)) / (c - 1 || 1)), of: c };
  }
  return out;
}

// ---------- выводы ----------

function consensus(geo: { cc: string }[]) {
  const cnt: Record<string, number> = {};
  for (const g of geo) if (g.cc) cnt[g.cc] = (cnt[g.cc] ?? 0) + 1;
  const [best, bn] = Object.entries(cnt).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))[0] ?? ["", 0];
  return { cc: best, n: bn, total: Object.values(cnt).reduce((a, b) => a + b, 0) };
}

function verdicts(d: any, srv: Srv): { tone: "good" | "bad" | "meh"; text: string }[] {
  const v: { tone: "good" | "bad" | "meh"; text: string }[] = [];
  const c = d.cpu ?? {};
  if (c.steal != null) {
    if (c.steal >= 5) v.push({ tone: "bad", text: `Соседи шумят: steal ${c.steal}%. Ядро продали не одному тебе.` });
    else if (c.steal <= 0.5) v.push({ tone: "good", text: "Steal почти ноль: процессор честно твой." });
  }
  if (c.throttle >= 15) v.push({ tone: "bad", text: `К концу нагрузки CPU просел на ${Math.round(c.throttle)}%. Похоже на burst-лимит или троттлинг.` });
  if (c.threads > 1 && c.scale > 0 && c.scale < 0.6 && d.sys?.virt && d.sys.virt !== "none")
    v.push({ tone: "meh", text: `Потоки складываются только на ${Math.round(c.scale * 100)}%: vCPU, похоже, гипертреды одного ядра.` });
  if (d.disk && !d.disk.direct) v.push({ tone: "meh", text: "Диск мерили через кэш (ФС не умеет O_DIRECT), цифры завышены." });
  if (d.disk?.fsync_ms >= 8) v.push({ tone: "bad", text: `fsync ${d.disk.fsync_ms} мс: базе данных тут будет грустно.` });
  else if (d.disk?.fsync_ms != null && d.disk.fsync_ms <= 0.5) v.push({ tone: "good", text: "fsync быстрый: под базу данных годится." });
  if (d.ip) {
    const k = consensus(d.ip.geo);
    if (k.total >= 3 && k.n * 10 < k.total * 7) v.push({ tone: "bad", text: `GeoIP-базы спорят о стране: ${k.cc} только у ${k.n} из ${k.total}.` });
    if (d.ip.type === "hosting") v.push({ tone: "meh", text: "Базы считают IP хостинговым: стримы и банки могут капризничать." });
    if (!d.ip.port25) v.push({ tone: "meh", text: "Исходящий 25-й порт закрыт: свою почту напрямую не отправить." });
    const blocked = d.ip.svc.filter((x: any) => x.st === "bad" && !RU_SVC.has(x.id)).map((x: any) => SVC[x.id]);
    if (blocked.length) v.push({ tone: "bad", text: `Не пускают: ${blocked.join(", ")}.` });
    const ru = d.ip.svc.filter((x: any) => RU_SVC.has(x.id) && x.st === "bad").length;
    if (ru) v.push({ tone: "meh", text: `Российские сайты режут зарубежные IP: не открылись ${ru} из ${RU_SVC.size}.` });
  }
  if (srv.dnsbl?.length) v.push({ tone: "bad", text: `IP в спам-листах: ${srv.dnsbl.join(", ")}.` });
  if (srv.rpki?.startsWith("invalid")) v.push({ tone: "bad", text: "Анонс префикса RPKI-invalid: часть сетей его отбросит." });
  if (srv.ru?.length && srv.ru.every((x) => x.st === "down")) v.push({ tone: "bad", text: "Из России сервер не пингуется: либо ICMP закрыт, либо ТСПУ режет подсеть." });
  if (d.net && !d.net.ipv6) v.push({ tone: "meh", text: "IPv6 нет." });
  return v;
}

// ---------- страница ----------

const flag = (c?: string) => (c && /^[A-Z]{2}$/.test(c) ? String.fromCodePoint(...[...c].map((x) => 0x1f1a5 + x.charCodeAt(0))) : "");
const fmt = (v: number) => (v >= 10000 ? num(Math.round(v)) : v >= 100 ? String(Math.round(v)) : v >= 10 ? v.toFixed(1) : v.toFixed(2));
const shortCPU = (x = "") => x.replace(/\((R|TM|tm)\)| CPU| Processor| \d+-Core/g, "").replace(/ @.*$/, "").replace(/\s+/g, " ").trim();
const mbs = (x?: number) => (x == null ? "—" : x >= 1000 ? `${(x / 1000).toFixed(2)} ГБ/с` : `${Math.round(x)} МБ/с`);
const mbit = (x?: number) => (x == null || !x ? "—" : x >= 1000 ? `${(x / 1000).toFixed(2)} Гбит/с` : `${Math.round(x)} Мбит/с`);
const kio = (x?: number) => (x == null ? "—" : x >= 1000 ? `${(x / 1000).toFixed(1)}k` : String(Math.round(x)));

function title(d: any) {
  const sy = d.sys ?? {};
  return [shortCPU(sy.cpu) || sy.arch, sy.threads ? `${sy.threads} vCPU` : "", sy.ram_mb ? `${(sy.ram_mb / 1024).toFixed(1)} ГБ` : ""].filter(Boolean).join(" · ");
}

const CSS = `<style>
.bn{--g0:var(--up);--g1:var(--up);--g2:var(--dye);--g3:var(--slow);--g4:var(--down);--g5:var(--down)}
.bn-hero{display:grid;grid-template-columns:auto 1fr;gap:1.5rem;align-items:center;margin-bottom:1.5rem}
.bn-big{width:7.5rem;height:7.5rem;border-radius:50%;display:grid;place-items:center;font:800 3.4rem/1 var(--sans);color:var(--paper);background:var(--gc);box-shadow:0 0 0 6px color-mix(in srgb,var(--gc) 22%,transparent),0 0 0 14px color-mix(in srgb,var(--gc) 9%,transparent)}
.bn-hero h1{font-size:var(--t-xl);margin:0 0 .35rem}
.bn-sub{color:var(--ink-2);font-size:.9375rem}
.bn-sub code{font-size:.8125rem}
.bn-v{list-style:none;padding:0;margin:0 0 2rem;display:grid;gap:.35rem}
.bn-v li{padding:.45rem .8rem;border-radius:var(--r);background:var(--paper-2);border-left:3px solid var(--rule)}
.bn-v .good{border-color:var(--up)}.bn-v .bad{border-color:var(--down)}.bn-v .meh{border-color:var(--slow)}
.bn-tiles{display:grid;grid-template-columns:repeat(auto-fill,minmax(11.5rem,1fr));gap:.75rem;margin-bottom:2rem}
.bn-t{border:1px solid var(--rule);border-radius:var(--r);padding:.8rem .9rem;background:var(--paper);position:relative;overflow:hidden}
.bn-t::before{content:"";position:absolute;inset:0 auto 0 0;width:4px;background:var(--gc)}
.bn-t b{font:800 1.75rem/1 var(--sans);color:var(--gc);float:right}
.bn-t span{display:block;color:var(--ink-2);font-size:.8125rem}
.bn-t strong{display:block;font:600 1.25rem/1.3 var(--mono);margin:.35rem 0 .15rem}
.bn-t small{color:var(--ink-2);font-size:.75rem}
.bn-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,26rem),1fr));gap:1rem;margin-bottom:1rem}
.bn .card table{width:100%;font-size:.875rem;border-collapse:collapse}
.bn .card td{padding:.22rem 0;border-bottom:1px dashed var(--rule);vertical-align:top}
.bn .card td:last-child{text-align:right;font-family:var(--mono);font-size:.8125rem}
.bn svg{width:100%;height:auto;display:block}
.bn-ax{fill:var(--ink-2);font:10px var(--mono)}
.bn-ping{display:grid;grid-template-columns:7.5rem 1fr 4.2rem;gap:.25rem .6rem;font-size:.8125rem;align-items:center}
.bn-ping i{display:block;height:.6rem;border-radius:2px;background:linear-gradient(90deg,var(--dye),var(--c4))}
.bn-ping em{font-style:normal;text-align:right;font-family:var(--mono)}
.bn-chips{display:flex;flex-wrap:wrap;gap:.4rem}
.bn-chip{display:inline-flex;gap:.4rem;align-items:center;border:1px solid var(--rule);border-radius:99px;padding:.2rem .65rem;font-size:.8125rem;background:var(--paper)}
.bn-chip::before{content:"";width:.55rem;height:.55rem;border-radius:50%;background:var(--ink-2)}
.bn-chip.ok::before{background:var(--up)}.bn-chip.bad::before{background:var(--down)}.bn-chip.warn::before{background:var(--slow)}
.bn-chip small{color:var(--ink-2);font-family:var(--mono)}
.bn-h{font-size:var(--t-md);margin:2rem 0 .75rem}
.bn-cta{margin-top:2.5rem;padding:1.25rem;border-radius:var(--r);background:var(--paper-2);border:1px solid var(--rule)}
.bn-list{width:100%;border-collapse:collapse;font-size:.9rem}.bn-list td{padding:.4rem .3rem;border-bottom:1px solid var(--rule)}
.bn-list b{color:var(--gc)}
@media (max-width:40rem){.bn-hero{grid-template-columns:1fr}.bn-big{width:5.5rem;height:5.5rem;font-size:2.5rem}}
</style>`;

const gc = (g: number) => `style="--gc:var(--g${g})"`;
const trs = (rows: [string, string | undefined][]) => `<table>${rows.filter((r) => r[1] != null && r[1] !== "").map(([k, v]) => `<tr><td>${h(k)}</td><td>${h(v)}</td></tr>`).join("")}</table>`;
const card = (t: string, body: string, small = "") => `<section class="card"><h2>${h(t)}${small ? `<small>${h(small)}</small>` : ""}</h2>${body}</section>`;

function cpuChart(c: any) {
  const tl: number[] = c.timeline ?? [];
  if (tl.length < 4) return "";
  const W = 600, H = 150, L = 34, R = 8, T = 10, B = 20;
  const lo = Math.min(70, ...tl) - 5, hi = Math.max(110, ...tl) + 5;
  const x = (i: number, len: number) => L + ((W - L - R) * i) / Math.max(1, len - 1);
  const y = (v: number) => T + ((H - T - B) * (hi - v)) / (hi - lo);
  const pts = tl.map((v, i) => `${x(i, tl.length).toFixed(1)},${y(v).toFixed(1)}`).join(" ");
  const sl: number[] = c.steal_line ?? [];
  const smax = Math.max(10, ...sl);
  const sy = (v: number) => H - B - ((H - T - B) * 0.45 * v) / smax;
  const steal = sl.length > 1 ? `<polygon points="${L},${H - B} ${sl.map((v, i) => `${x(i, sl.length).toFixed(1)},${sy(v).toFixed(1)}`).join(" ")} ${W - R},${H - B}" fill="var(--c4)" opacity=".28"/>` : "";
  const secs = tl.length / 2;
  return `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="Скорость CPU под нагрузкой по времени">
<line x1="${L}" x2="${W - R}" y1="${y(100)}" y2="${y(100)}" stroke="var(--ink-2)" stroke-dasharray="3 4" opacity=".6"/>
<text class="bn-ax" x="2" y="${y(100) + 3}">100%</text><text class="bn-ax" x="2" y="${y(lo + 5) + 3}">${Math.round(lo + 5)}%</text>
${steal}<polyline points="${pts}" fill="none" stroke="var(--dye)" stroke-width="2.2" stroke-linejoin="round"/>
<text class="bn-ax" x="${L}" y="${H - 4}">0 с</text><text class="bn-ax" x="${W - R}" y="${H - 4}" text-anchor="end">${secs} с</text>
${sl.length > 1 ? `<text class="bn-ax" x="${W - R}" y="${T + 8}" text-anchor="end" fill="var(--c4)">steal, макс ${Math.max(...sl).toFixed(1)}%</text>` : ""}
</svg>`;
}

function pingBars(p: any[]) {
  const ok = p.filter((x) => x.ms > 0).sort((a, b) => a.ms - b.ms);
  if (!ok.length) return "<p>нет ответа</p>";
  const top = Math.max(...ok.map((x) => x.ms));
  return `<div class="bn-ping">${ok.map((x) => `<span>${h(PING[x.id])}</span><i style="width:${Math.max(2, (100 * x.ms) / top).toFixed(1)}%"></i><em>${Math.round(x.ms)} мс</em>`).join("")}</div>`;
}

function ruBlock(srv: Srv) {
  if (srv.ru_err) return `<p class="bn-sub">Пробы из РФ не ответили: ${h(srv.ru_err)}</p>`;
  if (!srv.asn) return `<p class="bn-sub">Не проверяли.</p>`;
  if (!srv.ru) return `<p class="bn-sub">Пинг из России ещё идёт, обнови страницу через полминуты.</p>`;
  return `<div class="bn-chips">${srv.ru.map((r) => `<span class="bn-chip ${r.st === "up" ? "ok" : r.st === "down" ? "bad" : "warn"}">${h(r.net || r.cc)}${r.home ? "" : " (ДЦ)"} <small>${r.ms ? `${r.ms} мс` : r.st === "down" ? "нет" : "?"}</small></span>`).join("")}</div>`;
}

function htmlReport(r: { id: string; created: number; data: any; srv: Srv }, g: ReturnType<typeof grades>, rk: Record<string, { pct: number; of: number }>) {
  const d = r.data, srv = r.srv, sy = d.sys ?? {};
  const when = new Date(r.created).toLocaleString("ru-RU", { timeZone: "Europe/Moscow", day: "numeric", month: "long", year: "numeric", hour: "2-digit", minute: "2-digit" });
  const sub = [srv.org ? `${srv.org}` : "", srv.asn ? `<a href="/AS${srv.asn}">AS${srv.asn}</a>` : "", srv.cc ? `${flag(srv.cc)} ${srv.cc}` : "", VIRT[sy.virt] ?? sy.virt, `${when} МСК`, d.quick ? "быстрый прогон" : ""]
    .filter(Boolean)
    .map((x) => (x.startsWith("<a") ? x : h(x)))
    .join(" · ");
  const v = verdicts(d, srv);
  let out = `<div class="bn">
<div class="bn-hero"><div class="bn-big" ${gc(g.overall)}>${GRADES[g.overall]}</div><div><h1>${h(title(d))}</h1><div class="bn-sub">${sub}</div></div></div>
${v.length ? `<ul class="bn-v">${v.map((x) => `<li class="${x.tone}">${h(x.text)}</li>`).join("")}</ul>` : ""}
<div class="bn-tiles">${g.list
    .map((x) => `<div class="bn-t" ${gc(x.grade)}><b>${GRADES[x.grade]}</b><span>${h(x.rule.title)}</span><strong>${fmt(x.value)} <small>${h(x.rule.unit)}</small></strong><small>${rk[x.rule.key] ? `лучше ${rk[x.rule.key].pct}% из ${num(rk[x.rule.key].of)} прогонов` : "&nbsp;"}</small></div>`)
    .join("")}</div>`;

  const c = d.cpu ?? {};
  out += `<div class="bn-grid">`;
  out += card(
    "Процессор под нагрузкой",
    cpuChart(c) +
      trs([
        ["один поток", c.single != null ? `${fmt(c.single)} очк.` : undefined],
        ["все потоки", c.multi != null ? `${fmt(c.multi)} очк. (×${(c.multi / Math.max(1, c.single)).toFixed(1)})` : undefined],
        ["steal средний / макс", c.steal != null ? `${c.steal}% / ${c.steal_max ?? "?"}%` : "не измерить на этой ОС"],
        ["провалы скорости (p10)", c.drop != null ? `−${c.drop}%` : undefined],
        ["конец против начала", c.throttle != null ? `${c.throttle > 0 ? "−" : "+"}${Math.abs(c.throttle)}%` : undefined],
        ["SHA-256", c.sha_mbs ? `${fmt(c.sha_mbs)} МБ/с` : undefined],
      ]),
    "линия: скорость к медиане, фон: steal",
  );
  const dk = d.disk;
  out += card(
    "Диск и память",
    trs([
      ["память, копирование", d.mem?.bw_gbs != null ? `${d.mem.bw_gbs} ГБ/с` : undefined],
      ["память, задержка", d.mem?.lat_ns != null ? `${d.mem.lat_ns} нс` : undefined],
      ...(dk
        ? ([
            ["последовательная запись", mbs(dk.seq_w)],
            ["последовательное чтение", mbs(dk.seq_r)],
            ["4К чтение, очередь 1", `${kio(dk.rand_r1)} IOPS · ${dk.rand_r1_us} мкс`],
            ["4К чтение, 16 потоков", `${kio(dk.rand_r)} IOPS`],
            ["4К запись, 16 потоков", `${kio(dk.rand_w)} IOPS`],
            ["fsync среднее / p99", `${dk.fsync_ms} / ${dk.fsync_p99} мс`],
            ["режим", `${dk.direct ? "O_DIRECT, мимо кэша" : "через page cache"}${dk.fs ? `, ${dk.fs}` : ""}, файл ${dk.size_mb} МБ`],
          ] as [string, string][])
        : ([["диск", "не мерили"]] as [string, string][])),
    ]),
  );
  out += `</div>`;

  if (d.net) {
    out += `<div class="bn-grid">`;
    out += card("Пинг по миру", pingBars(d.net.ping), "TCP-рукопожатие, медиана");
    out += card(
      "Канал",
      trs([
        ["загрузка", mbit(d.net.down)],
        ["отдача", mbit(d.net.up)],
        ["до какой площадки Cloudflare", d.net.colo],
        ["IPv6", d.net.ipv6 ? "есть" : "нет"],
        ["DNS-резолвер", d.net.dns_ms ? `${d.net.dns_ms} мс` : undefined],
      ]) + `<h3 class="bn-sub" style="margin:.9rem 0 .4rem">Пинг из России (Globalping)</h3>${ruBlock(srv)}`,
    );
    out += `</div>`;
  }

  if (d.ip) {
    const k = consensus(d.ip.geo);
    const geoChips = d.ip.geo.map((x: any) => `<span class="bn-chip ${!x.cc ? "" : x.cc === k.cc ? "ok" : "warn"}">${h(GEO[x.id])} <small>${x.cc ? `${flag(x.cc)} ${x.cc}` : "—"}</small></span>`).join("");
    out += `<h2 class="bn-h">IP глазами интернета</h2><div class="bn-grid">`;
    out += card(
      "Где этот сервер",
      `<div class="bn-chips" style="margin-bottom:.8rem">${geoChips}</div>` +
        trs([
          ["консенсус", k.total ? `${flag(k.cc)} ${k.cc}: ${k.n} из ${k.total}` : "базы не ответили"],
          ["MaxMind GeoLite", srv.maxmind ? `${flag(srv.maxmind)} ${srv.maxmind}` : undefined],
          ["geofeed (RFC 8805)", srv.geofeed ?? "не опубликован"],
          ["тип IP", { hosting: "хостинг", isp: "домашний провайдер", mobile: "мобильный" }[d.ip.type as string] ?? "?"],
          ["VPN/прокси по базам", d.ip.proxy ? "помечен" : "чисто"],
          ["префикс", srv.prefix_len ? `/${srv.prefix_len}` : undefined],
          ["RPKI", srv.rpki],
          ["спам-листы", srv.dnsbl ? (srv.dnsbl.length ? srv.dnsbl.join(", ") : `чисто в ${srv.dnsbl_n}`) : undefined],
          ["исходящий 25-й порт", d.ip.port25 ? "открыт" : "закрыт"],
        ]),
    );
    const chips = (f: (x: any) => boolean) =>
      `<div class="bn-chips">${d.ip.svc.filter(f).map((x: any) => `<span class="bn-chip ${x.st}">${h(SVC[x.id])}${x.v ? ` <small>${h(x.v)}</small>` : ""}</span>`).join("")}</div>`;
    out += card("Кто пускает", chips((x) => !RU_SVC.has(x.id)) + `<h3 class="bn-sub" style="margin:.9rem 0 .4rem">Российские сайты</h3>` + chips((x) => RU_SVC.has(x.id)));
    out += `</div>`;
  }

  out += `<div class="bn-grid">${card(
    "Система",
    trs([
      ["процессор", sy.cpu],
      ["частота", sy.mhz ? `${sy.mhz} МГц` : undefined],
      ["флаги", sy.flags?.join(" ")],
      ["виртуализация", VIRT[sy.virt] ?? sy.virt],
      ["платформа", sy.model],
      ["ОС", sy.os],
      ["ядро", sy.kernel],
      ["RAM / swap", sy.ram_mb ? `${(sy.ram_mb / 1024).toFixed(1)} ГБ / ${((sy.swap_mb ?? 0) / 1024).toFixed(1)} ГБ` : undefined],
      ["диск", sy.disk_gb ? `${sy.disk_gb} ГБ${sy.fs ? `, ${sy.fs}` : ""}` : undefined],
      ["аптайм", sy.uptime_h != null ? `${sy.uptime_h} ч` : undefined],
      ["клиент", d.client],
      ["прогон занял", d.took ? `${Math.round(d.took)} с` : undefined],
    ]),
  )}</div>`;
  out += `<div class="bn-cta"><b>Прогони свой сервер.</b> Две минуты, ничего не ставит в систему, IP и hostname в отчёт не попадают.<pre><code>curl -fsSL host.pink/tui | sh -s bench</code></pre>
<span class="bn-sub">Сырые цифры: <a href="/b/${r.id}?json">JSON</a> · <a href="/bench">все прогоны</a> · <a href="/tui/">про hostpink</a></span></div></div>`;
  return out;
}

function textReport(req: Request, url: URL, r: { id: string; data: any; srv: Srv }, g: ReturnType<typeof grades>) {
  const p = paint(colorOk(req, url));
  const col = (gr: number) => (gr <= 1 ? p.green : gr === 2 ? p.pink : gr === 3 ? p.yellow : p.red);
  const d = r.data, srv = r.srv;
  const lines = [
    "",
    `  ${p.bold(title(d))}`,
    `  ${p.dim([srv.org, srv.asn ? `AS${srv.asn}` : "", srv.cc, VIRT[d.sys?.virt] ?? d.sys?.virt].filter(Boolean).join(" · "))}`,
    "",
    `  Итог ${col(g.overall)(p.bold(GRADES[g.overall]))}`,
    "",
    ...g.list.map((x) => `  ${col(x.grade)(GRADES[x.grade].padEnd(3))} ${x.rule.title.padEnd(22)} ${fmt(x.value)} ${p.dim(x.rule.unit)}`),
    "",
    ...verdicts(d, srv).map((v) => `  ${v.tone === "good" ? p.green("+") : v.tone === "bad" ? p.red("!") : p.yellow("·")} ${v.text}`),
    "",
    `  ${p.dim("в браузере:")} ${p.pink(`${url.origin}/b/${r.id}`)}`,
    "",
  ];
  return text(lines.join("\n"));
}

export async function benchPage(env: Env, req: Request, url: URL, mode: Mode, id: string) {
  const r = await load(env, id);
  if (!r) {
    if (mode === "json") return json({ error: "нет такого отчёта" }, 404);
    if (mode === "text") return text("нет такого отчёта: удалён или не было", 404);
    return page(env, req, { title: "Отчёт не найден", status: 404 }, wrap(`<h1>Отчёта нет</h1><p>Его удалил автор или ссылка с опечаткой. <a href="/bench">Все прогоны</a>.</p>`));
  }
  const m = metrics(r.data);
  const g = grades(m);
  if (mode === "json") return json({ id: r.id, created: new Date(r.created).toISOString(), grade: GRADES[g.overall], grades: Object.fromEntries(g.list.map((x) => [x.rule.key, GRADES[x.grade]])), ...r.data, server: r.srv });
  if (mode === "text") return textReport(req, url, r, g);
  const rk = await ranks(env, m).catch(() => ({}));
  const desc = `${GRADES[g.overall]} · ${g.list.map((x) => `${x.rule.title} ${fmt(x.value)} ${x.rule.unit}`).slice(0, 4).join(", ")}${r.srv.org ? ` · ${r.srv.org}` : ""}`;
  return page(
    env,
    req,
    { title: `${GRADES[g.overall]}: ${title(r.data)}`, desc, headExtra: CSS, headers: { "cache-control": "public, max-age=60" } },
    wrap(htmlReport(r, g, rk), "72rem"),
  );
}

export async function benchList(env: Env, req: Request, mode: Mode) {
  await ensure(env);
  const { results } = await env.DB.prepare("SELECT id, created, data, srv, overall FROM bench ORDER BY created DESC LIMIT 40").all<Row>();
  const rows = results.map((r) => {
    const d = JSON.parse(r.data), srv = JSON.parse(r.srv ?? "{}") as Srv;
    return { id: r.id, created: r.created, grade: GRADES[r.overall ?? 5], overall: r.overall ?? 5, title: title(d), org: srv.org, cc: srv.cc, steal: d.cpu?.steal };
  });
  if (mode === "json") return json(rows.map(({ overall, ...x }) => ({ ...x, created: new Date(x.created).toISOString() })));
  if (mode === "text") return text(rows.map((x) => `${x.grade.padEnd(3)} ${x.title.padEnd(44)} ${(x.org ?? "").slice(0, 30).padEnd(30)} ${x.cc ?? ""}  /b/${x.id}`).join("\n") || "пока пусто");
  const body = `<div class="bn"><h1>hostpink bench</h1>
<p>Замер сервера за две минуты: CPU и steal, стабильность под нагрузкой, память, диск мимо кэша, fsync, канал, пинг по миру, GeoIP-базы, доступ к сервисам и пинг из России. В конце публичная ссылка вроде этих.</p>
<pre><code>curl -fsSL host.pink/tui | sh -s bench</code></pre>
<h2 class="bn-h">Последние прогоны</h2>
${rows.length ? `<table class="bn-list">${rows.map((x) => `<tr><td><b ${gc(x.overall)}>${x.grade}</b></td><td><a href="/b/${x.id}">${h(x.title)}</a></td><td>${h(x.org ?? "")}</td><td>${flag(x.cc)} ${h(x.cc ?? "")}</td><td class="bn-sub">${x.steal != null ? `steal ${x.steal}%` : ""}</td></tr>`).join("")}</table>` : "<p>Пока никого. Будь первым.</p>"}</div>`;
  return page(env, req, { title: "Бенчмарк серверов", desc: "Публичные отчёты hostpink bench: CPU, steal, диск, сеть, GeoIP и доступность сервисов.", headExtra: CSS }, wrap(body, "72rem"));
}

// BedolagaBD (vendor/bedolagabd) → Hugo-контент в .generated/content/baza
// Спека разделов берётся из _tools/kb_lib.py самого репо, чтобы не дублировать.
import { execFileSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, posix, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const KB = join(ROOT, "vendor", "bedolagabd");
const OUT = join(ROOT, ".generated", "content", "baza");
const ASSETS_OUT = join(ROOT, ".generated", "static", "baza-assets");
const GH = "https://github.com/Rxflex/BedolagaBD/blob/main/";

if (!existsSync(join(KB, "_tools", "kb_lib.py"))) {
  console.error("Нет vendor/bedolagabd. Выполни: git submodule update --init");
  process.exit(1);
}

const py = process.platform === "win32" ? "python" : "python3";
const spec = JSON.parse(
  execFileSync(py, ["-c", "import sys,json; sys.path.insert(0,'_tools'); import kb_lib as k; print(json.dumps({'sections': k.SECTIONS, 'months': k.month_files()}, ensure_ascii=False))"], { cwd: KB, encoding: "utf8", env: { ...process.env, PYTHONIOENCODING: "utf-8" } }),
);

const TR = { а: "a", б: "b", в: "v", г: "g", д: "d", е: "e", ё: "e", ж: "zh", з: "z", и: "i", й: "y", к: "k", л: "l", м: "m", н: "n", о: "o", п: "p", р: "r", с: "s", т: "t", у: "u", ф: "f", х: "h", ц: "c", ч: "ch", ш: "sh", щ: "sch", ъ: "", ы: "y", ь: "", э: "e", ю: "yu", я: "ya" };
const translit = (s) =>
  s.toLowerCase().replace(/[а-яё]/g, (c) => TR[c] ?? c).replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");

const SECTION_SLUG = { "01": "paneli", "02": "transporty", "03": "tspu", "04": "set", "05": "hosting", "06": "platezhki", "07": "skripty", "08": "hronologiya", "09": "indeksy" };

// календарь.md из BedolagaBD не берём: на сайте свой, с цветом и подсказками (writeCalendar ниже)
const CAL_SRC = "календарь.md";
const CAL_URL = "/baza/hronologiya/kalendar/";
const EVENT = /^- \*\*(\d{4})-(\d{2})(?:-(\d{2}))?\*\*/;

// repo-путь .md → URL на сайте
const urlOf = new Map();
const docs = [];

for (const s of spec.sections) {
  const secSlug = SECTION_SLUG[s.key];
  const files = s.key === "08" ? spec.months.filter(([f]) => f !== CAL_SRC) : s.files;
  urlOf.set(`${s.dir}/README.md`, `/baza/${secSlug}/`);
  files.forEach(([file, name, desc], i) => {
    const repoPath = `${s.dir}/${file}`;
    const slug = translit(file.replace(/\.md$/, ""));
    urlOf.set(repoPath, `/baza/${secSlug}/${slug}/`);
    // в хронологии вес 1 занят календарём
    docs.push({ section: s, secSlug, repoPath, slug, name, desc, weight: i + (s.key === "08" ? 2 : 1) });
  });
}

const INDEXES = [
  ["ошибки.md", "Ошибки → фиксы", "257 симптомов и куда смотреть за лечением"],
  ["релизы.md", "Релизы", "все версии Bedolaga, Cabinet и Remnawave по продуктам"],
  ["env.md", "Env-переменные", "какая переменная что делает и где описана"],
  ["термины.md", "Термины", "глоссарий: ТСПУ, БС, selfsteal и остальной сленг"],
  ["ссылки.md", "Ссылки", "все внешние ссылки базы в одном месте"],
];
const idxSection = { key: "09", name: "Индексы", blurb: "Сквозные указатели: ошибки, релизы, env, термины, ссылки", dir: "indexes" };
INDEXES.forEach(([file, name, desc], i) => {
  const repoPath = `indexes/${file}`;
  const slug = translit(file.replace(/\.md$/, ""));
  urlOf.set(repoPath, `/baza/indeksy/${slug}/`);
  docs.push({ section: idxSection, secSlug: "indeksy", repoPath, slug, name, desc, weight: i + 1 });
});
urlOf.set("docs/08-хронология/" + CAL_SRC, CAL_URL);
urlOf.set("README.md", "/baza/");
urlOf.set("MAP.md", "/baza/");
urlOf.set("docs/README.md", "/baza/");

const yamlStr = (v) => JSON.stringify(String(v));

function rewriteLink(target, fromRepoPath) {
  if (/^(https?:|mailto:|#)/.test(target)) return target;
  const [path, hash] = target.split("#");
  const abs = posix.normalize(posix.join(posix.dirname(fromRepoPath), decodeURI(path)));
  const tail = hash ? `#${hash}` : "";
  if (urlOf.has(abs)) return urlOf.get(abs) + tail;
  if (abs.startsWith("assets/")) return `/baza-assets/${abs.slice(7)}`;
  return GH + encodeURI(abs) + tail;
}

function convert(md, repoPath) {
  let proofs = 0;
  md = md
    .replace(/<!-- KB:(\w+) -->[\s\S]*?<!-- \/KB:\1 -->\n?/g, "")
    .replace(/<!-- Сгенерировано[^>]*-->\n?/g, "")
    .replace(/^# .*\n/, "")
    .replace(/^(\[⌂|◀ \[).*\n/gm, "");

  // пруфы без ссылки: [note_055:190-195|30.03.2026] → ссылка на первоисточник
  md = md.replace(/\[(note_(\d{3})(?::(\d+)(?:-\d+)?)?[^\]]*)\](?!\()/g, (_, text, n, line) =>
    `[${text}](${GH}source/notes/note_${n}.md${line ? `#L${line}` : ""})`);

  // относительные ссылки и картинки
  md = md.replace(/(\]\()([^)\s]+)((?:\s+"[^"]*")?\))/g, (_, a, url, b) => a + rewriteLink(url, repoPath) + b);
  md = md.replace(/(<img[^>]*\ssrc=")([^"]+)(")/g, (_, a, url, b) => a + rewriteLink(url, repoPath) + b);

  proofs = (md.match(/\[id=/g) || []).length;
  return { md: md.trim() + "\n", proofs };
}

rmSync(OUT, { recursive: true, force: true });
mkdirSync(OUT, { recursive: true });

writeFileSync(join(OUT, "_index.md"), `---
title: "База знаний"
lede: "Год жизни сообщества Bedolaga Social Club в одном справочнике: 788 000 сообщений, 108 документов, у каждого факта пруф на сообщение в чате. Конфиги и команды дословные."
weight: 1
---
Источник — [BedolagaBD](https://github.com/Rxflex/BedolagaBD), лицензия CC BY-SA 4.0. Период 23.08.2025 — 23.08.2026. Рецепты обхода блокировок живут 1–3 месяца, поэтому смотри на дату пруфа, прежде чем копировать конфиг в прод.

> [!TIP]
> Пилюля с датой рядом с фактом — ссылка на исходное сообщение в Telegram-чате. Откроется, только если ты в чате.
`);

const sectionsSeen = new Set();
for (const d of docs) {
  const secDir = join(OUT, d.secSlug);
  if (!sectionsSeen.has(d.secSlug)) {
    sectionsSeen.add(d.secSlug);
    mkdirSync(secDir, { recursive: true });
    writeFileSync(join(secDir, "_index.md"), `---
title: ${yamlStr(d.section.name)}
key: ${yamlStr(d.section.key)}
lede: ${yamlStr(d.section.blurb)}
weight: ${Number(d.section.key)}
---
`);
  }
  let src = readFileSync(join(KB, d.repoPath), "utf8").replace(/\r\n/g, "\n");
  if (d.section.key === "08") src = dayAnchors(src);
  const { md, proofs } = convert(src, d.repoPath);
  const lastmod = gitDate(d.repoPath);
  writeFileSync(join(secDir, `${d.slug}.md`), `---
title: ${yamlStr(d.name)}
lede: ${yamlStr(d.desc ? d.desc[0].toUpperCase() + d.desc.slice(1) + "." : "")}
weight: ${d.weight}
proofs: ${proofs || '""'}
source: ${yamlStr(GH + d.repoPath)}
${lastmod ? `lastmod: ${lastmod}\n` : ""}---
${md}`);
}

function gitDate(p) {
  try {
    return execFileSync("git", ["log", "-1", "--format=%cs", "--", p], { cwd: KB, encoding: "utf8" }).trim();
  } catch {
    return "";
  }
}

rmSync(ASSETS_OUT, { recursive: true, force: true });
cpSync(join(KB, "assets"), ASSETS_OUT, { recursive: true });

console.log(`import: ${docs.length} документов, ${sectionsSeen.size} разделов → ${relative(ROOT, OUT)}`);

// Якоря для календаря: у каждой вехи #e-<id первого пруфа>, у первой вехи дня ещё #d-ГГГГ-ММ-ДД.
function dayAnchors(md) {
  const seen = new Set();
  return md.replace(/^- \*\*(\d{4}-\d{2}-\d{2})\*\*(.*)$/gm, (m, day, rest) => {
    const id = rest.match(/\[id=(\d+)/)?.[1];
    let pre = id ? `<span id="e-${id}"></span>` : "";
    if (!seen.has(day)) { seen.add(day); pre = `<span id="d-${day}"></span>` + pre; }
    return `- ${pre}**${day}**${rest}`;
  });
}

// Текст вехи без даты, пруфов и разметки — для плашек календаря.
const plainEvent = (line) =>
  line.replace(EVENT, "").replace(/^\s*[—–-]\s*/, "")
    .replace(/\[(?:id=|note_)[^\]]*\](?:\([^)]*\))?/g, "")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[*`_]/g, "").replace(/[\s,;.]+$/, "").replace(/\s{2,}/g, " ").trim();

// Цвет плашки по теме: грубая эвристика по словам, порядок важен (первое совпадение)
const CATS = [
  ["att", "Атаки и взломы", /ddos|взлом|уязвим|утечк|эксплоит|бэкдор|rce\b|скам|фишинг/i],
  ["blk", "Блокировки", /тспу|бан|блок|ркн|белы[ехй] спис|\bбс\b|шейп|режет|замедл/i],
  ["rel", "Релизы", /релиз|\bv\d+\.\d+|верси[яи] \d|вышл[аио]? |обновлени/i],
  ["pay", "Платёжки", /плат[её]ж|касс|мерчант|эквайр|комисси|lava|platega|cispay|anore|auropay|юkassa|ю[кk]асс/i],
  ["hst", "Хостеры", /хостер|хостинг|\bдц\b|дата-?центр|vps|дедик|timeweb|selectel|hetzner|ovh|aeza|beget/i],
];
const catOf = (t) => (CATS.find(([, , re]) => re.test(t)) ?? ["etc"])[0];

const MONTHS_RU = ["Январь", "Февраль", "Март", "Апрель", "Май", "Июнь", "Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь"];
const MONTHS_GEN = ["января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"];
const plural = (n, a, b, c) => (n % 10 === 1 && n % 100 !== 11 ? a : n % 10 >= 2 && n % 10 <= 4 && (n % 100 < 10 || n % 100 >= 20) ? b : c);
const pad2 = (n) => String(n).padStart(2, "0");

// Календарь: месяц во весь экран (как Google Calendar) + обзор года. Всё считаем тут,
// layouts/kalendar-month.html и kalendar-god.html только рисуют. Без JS: каждый месяц — своя страница.
function writeCalendar() {
  const months = [];
  for (const [file] of spec.months) {
    const m = file.match(/^(\d{4})-(\d{2})\.md$/);
    if (!m) continue;
    const y = +m[1], mo = +m[2];
    const days = new Map();
    let undated = 0, total = 0;
    for (const line of readFileSync(join(KB, "docs/08-хронология", file), "utf8").split(/\r?\n/)) {
      const e = line.match(EVENT);
      if (!e) continue;
      total++;
      if (!e[3]) { undated++; continue; }
      const t = plainEvent(line);
      const id = line.match(/\[id=(\d+)/)?.[1];
      (days.get(+e[3]) ?? days.set(+e[3], []).get(+e[3])).push({ t, id, c: catOf(t) });
    }
    months.push({ y, mo, key: `${y}-${pad2(mo)}`, file, url: urlOf.get(`docs/08-хронология/${file}`), days, undated, total });
  }
  if (!months.length) return;
  const dir = join(OUT, "hronologiya");
  const last = months.length - 1;
  const calUrl = (i) => (i === last ? CAL_URL : `${CAL_URL}${months[i].key}/`);
  const GOD_URL = `${CAL_URL}god/`;
  const today = new Date(Date.now() + 3 * 3600e3).toISOString().slice(0, 10); // МСК на момент сборки
  const total = months.reduce((a, x) => a + x.total, 0);

  // выбор месяца: годы свежими сверху
  const picker = [...new Set(months.map((x) => x.y))].reverse()
    .map((y) => ({ y, months: months.map((x, i) => ({ ...x, i })).filter((x) => x.y === y)
      .map((x) => ({ name: MONTHS_RU[x.mo - 1].slice(0, 3), url: calUrl(x.i), n: x.total, key: x.key })) }));

  // лента «что случилось» на главной: последние датированные вехи по дням, свежие сверху
  const dated = months.flatMap((x) => [...x.days].flatMap(([d, ev]) => ev.map((e) => ({ iso: `${x.key}-${pad2(d)}`, d, mo: x.mo, url: x.url, ...e }))))
    .filter((e) => e.iso <= today)
    .sort((a, b) => b.iso.localeCompare(a.iso));
  const weekAgo = new Date(Date.parse(today) - 7 * 864e5).toISOString().slice(0, 10);
  const groups = [];
  for (const e of dated.slice(0, 6)) {
    let g = groups.at(-1);
    if (g?.iso !== e.iso) groups.push(g = { iso: e.iso, date: `${e.d} ${MONTHS_GEN[e.mo - 1]}`, items: [] });
    g.items.push({ c: e.c, t: e.t.length > 120 ? e.t.slice(0, 119).trimEnd() + "…" : e.t, href: e.id ? `${e.url}#e-${e.id}` : `${e.url}#d-${e.iso}` });
  }
  const shown = new Set(groups.flatMap((g) => g.items.map((i) => i.c)));
  const latest = { groups, week: dated.filter((e) => e.iso > weekAgo).length,
    key: [...CATS.map(([k, name]) => ({ k, name })), { k: "etc", name: "Прочее" }].filter((c) => shown.has(c.k)) };

  const SHOW = 4;
  months.forEach((x, i) => {
    const first = new Date(Date.UTC(x.y, x.mo - 1, 1));
    const ndays = new Date(Date.UTC(x.y, x.mo, 0)).getUTCDate();
    const offset = (first.getUTCDay() + 6) % 7; // Пн = 0
    const weeks = [];
    let week = [];
    // хвост прошлого месяца серым
    for (let k = offset; k > 0; k--) week.push({ d: new Date(Date.UTC(x.y, x.mo - 1, 1 - k)).getUTCDate(), out: true });
    for (let d = 1; d <= ndays; d++) {
      const iso = `${x.key}-${pad2(d)}`;
      const ev = x.days.get(d) ?? [];
      const day = { d, iso, n: ev.length };
      if (iso === today) day.today = true;
      if (ev.length) {
        day.href = `${x.url}#d-${iso}`;
        day.label = `${d} ${MONTHS_GEN[x.mo - 1]}`;
        day.ev = ev.slice(0, SHOW).map((e) => ({
          t: e.t.length > 90 ? e.t.slice(0, 89).trimEnd() + "…" : e.t, full: e.t, c: e.c,
          href: e.id ? `${x.url}#e-${e.id}` : day.href }));
        day.all = ev.map((e) => ({ t: e.t, c: e.c, href: e.id ? `${x.url}#e-${e.id}` : day.href }));
        if (ev.length > SHOW) day.more = ev.length - SHOW;
      }
      week.push(day);
      if (week.length === 7) { weeks.push(week); week = []; }
    }
    for (let d = 1; week.length && week.length < 7; d++) week.push({ d, out: true });
    if (week.length) weeks.push(week);

    const fm = {
      title: i === last ? "Календарь" : `Календарь: ${MONTHS_RU[x.mo - 1]} ${x.y}`,
      layout: "kalendar-month", css: "kalendar", weight: 1,
      month: { name: MONTHS_RU[x.mo - 1], y: x.y, key: x.key, total: x.total, undated: x.undated, url: x.url,
        prev: i > 0 ? { url: calUrl(i - 1), name: `${MONTHS_RU[months[i - 1].mo - 1]} ${months[i - 1].y}` } : null,
        next: i < last ? { url: calUrl(i + 1), name: `${MONTHS_RU[months[i + 1].mo - 1]} ${months[i + 1].y}` } : null,
        last: calUrl(last), weeks },
      cats: [...CATS.map(([k, name]) => ({ k, name })), { k: "etc", name: "Прочее" }],
      picker, god: GOD_URL, total,
      lede: `Все ${total} ${plural(total, "веха", "вехи", "вех")} хронологии сообщества на календаре. Клик по вехе откроет её с пруфами.`,
    };
    if (i === last) writeFileSync(join(dir, "kalendar.md"), JSON.stringify({ ...fm, latest }) + "\n");
    else writeFileSync(join(dir, `kalendar-${x.key}.md`),
      JSON.stringify({ ...fm, url: calUrl(i), build: { list: "never" } }) + "\n");
  });

  // обзор года: мини-сетки, яркость по квантилям, топ-10 дней
  const counts = months.flatMap((x) => [...x.days.values()].map((d) => d.length)).sort((a, b) => a - b);
  const q = (f) => counts[Math.min(counts.length - 1, Math.floor(f * counts.length))] ?? 1;
  const [q1, q2, q3] = [q(0.5), q(0.75), q(0.92)];
  const level = (n) => (!n ? 0 : n < q1 ? 1 : n < q2 ? 2 : n < q3 ? 3 : 4);
  const all = [];
  const out = months.map((x, i) => {
    const ndays = new Date(Date.UTC(x.y, x.mo, 0)).getUTCDate();
    const offset = (new Date(Date.UTC(x.y, x.mo - 1, 1)).getUTCDay() + 6) % 7;
    const cells = [];
    for (let d = 1; d <= ndays; d++) {
      const ev = x.days.get(d);
      const iso = `${x.key}-${pad2(d)}`;
      if (!ev) { cells.push({ d }); continue; }
      const f = ev[0].t.length > 140 ? ev[0].t.slice(0, 139).trimEnd() + "…" : ev[0].t;
      const href = `${x.url}#d-${iso}`;
      const label = `${d} ${MONTHS_GEN[x.mo - 1]} ${x.y}`;
      cells.push({ d, n: ev.length, l: level(ev.length), href, tip: `${label}: ${ev.length} ${plural(ev.length, "веха", "вехи", "вех")}. ${f}` });
      all.push({ iso, n: ev.length, href, label, first: f });
    }
    return { y: x.y, name: MONTHS_RU[x.mo - 1], url: calUrl(i), total: x.total, undated: x.undated, offset, cells };
  });
  const top = all.sort((a, b) => b.n - a.n || a.iso.localeCompare(b.iso)).slice(0, 10);
  const years = [...new Set(out.map((x) => x.y))].reverse().map((y) => ({ y, months: out.filter((x) => x.y === y).reverse() }));
  writeFileSync(join(dir, "kalendar-god.md"), JSON.stringify({
    title: "Календарь: все годы", layout: "kalendar-god", css: "kalendar", url: GOD_URL, build: { list: "never" }, total, month: CAL_URL,
    lede: `Все ${total} ${plural(total, "веха", "вехи", "вех")} на сетке по дням. Чем ярче клетка, тем больше в тот день случилось.`,
    years, top }) + "\n");
}

writeCalendar();

// Чёрный список: data/blacklist.json из BedolagaBD (собирает tic, tools/blacklist.py).
// Отдаём как есть по /blacklist.json и рисуем страницу /baza/chs/ без JS.
function writeBlacklist() {
  const src = join(KB, "data", "blacklist.json");
  const dst = join(ROOT, ".generated", "static", "blacklist.json");
  rmSync(dst, { force: true }); // без исходника не отдаём старую копию
  if (!existsSync(src)) return;
  const bl = JSON.parse(readFileSync(src, "utf8"));
  mkdirSync(join(ROOT, ".generated", "static"), { recursive: true });
  writeFileSync(dst, readFileSync(src));
  const CAT = bl.categories ?? {};
  const short = { scam: "скам", fake_guarantor: "фейк-гарант", sharing: "шеринг", chargeback: "чарджбек",
    resale_leaks: "сливы", spam: "спам", threats: "угрозы", bad_service: "плохой сервис", other: "иное", unspecified: "без причины" };
  const rows = bl.entries.map((e) => ({
    who: [...e.usernames.map((u) => "@" + u), ...e.ids.map(String)],
    cats: e.categories.map((k) => ({ k, name: short[k] ?? k, full: CAT[k] ?? k })),
    n: e.reports.length, first: e.first, last: e.last,
    reports: e.reports.map((r) => ({ date: r.date, reason: r.reason || (short[r.category] ?? r.category), proof: r.proof })),
  }));
  const stat = Object.entries(short).map(([k, name]) => ({ k, name, n: bl.entries.filter((e) => e.categories.includes(k)).length })).filter((x) => x.n);
  writeFileSync(join(OUT, "chs.md"), JSON.stringify({
    title: "Чёрный список", layout: "chs", css: "chs", weight: 90, url: "/baza/chs/",
    lede: `${bl.count} ${plural(bl.count, "запись", "записи", "записей")} из топика «Чёрный список» чата Bedolaga, с ${bl.covers_from}. Обновлено ${bl.updated}.`,
    notice: bl.notice, source: bl.source, json: "/blacklist.json", stat, rows,
  }) + "\n");
  console.log(`import: чёрный список, ${bl.count} записей`);
}
writeBlacklist();
